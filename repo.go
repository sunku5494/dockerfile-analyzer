package main

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// CloneOCPBuildData clones the ocp-build-data repository
func CloneOCPBuildData(workDir string) (string, error) {
	repoPath := filepath.Join(workDir, "ocp-build-data")

	// Check if already cloned
	if _, err := os.Stat(filepath.Join(repoPath, ".git")); err == nil {
		fmt.Fprintf(os.Stderr, "ocp-build-data already cloned at %s\n", repoPath)
		return repoPath, nil
	}

	fmt.Fprintf(os.Stderr, "Cloning ocp-build-data...\n")
	cmd := exec.Command("git", "clone", "--depth", "1", "https://github.com/openshift/ocp-build-data.git", repoPath)
	cmd.Stderr = os.Stderr

	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("failed to clone ocp-build-data: %w", err)
	}

	return repoPath, nil
}

// CheckoutBranch checks out a specific branch in the repository
func CheckoutBranch(repoPath, branch string) error {
	// Fetch the branch if not available
	fetchCmd := exec.Command("git", "fetch", "origin", branch+":"+branch, "--depth", "1")
	fetchCmd.Dir = repoPath
	fetchCmd.Run() // Ignore error, branch might already exist

	cmd := exec.Command("git", "checkout", branch)
	cmd.Dir = repoPath
	cmd.Stderr = os.Stderr

	if err := cmd.Run(); err != nil {
		return fmt.Errorf("failed to checkout branch %s: %w", branch, err)
	}

	return nil
}

// CloneSourceRepo clones a source repository with shallow clone
func CloneSourceRepo(workDir, repo, branch string) (string, error) {
	// Create safe directory name
	safeName := strings.ReplaceAll(repo, "/", "_")
	repoPath := filepath.Join(workDir, "repos", safeName, branch)

	// If already cloned, fetch latest commits for the branch
	if _, err := os.Stat(filepath.Join(repoPath, ".git")); err == nil {
		fmt.Fprintf(os.Stderr, "  Repo already cloned at %s, fetching latest...\n", repoPath)

		fetchCmd := exec.Command("git", "fetch", "origin", branch, "--depth", "1")
		fetchCmd.Dir = repoPath
		fetchCmd.Stderr = os.Stderr
		if err := fetchCmd.Run(); err != nil {
			fmt.Fprintf(os.Stderr, "  Warning: fetch failed for %s: %v\n", repo, err)
			return repoPath, nil
		}

		resetCmd := exec.Command("git", "reset", "--hard", "origin/"+branch)
		resetCmd.Dir = repoPath
		resetCmd.Stderr = os.Stderr
		if err := resetCmd.Run(); err != nil {
			fmt.Fprintf(os.Stderr, "  Warning: reset failed for %s: %v\n", repo, err)
		}

		return repoPath, nil
	}

	// Create parent directory
	if err := os.MkdirAll(filepath.Dir(repoPath), 0755); err != nil {
		return "", err
	}

	// Clone with shallow depth
	url := fmt.Sprintf("https://github.com/%s.git", repo)
	fmt.Fprintf(os.Stderr, "  Cloning %s (branch: %s)...\n", repo, branch)

	cmd := exec.Command("git", "clone", "--depth", "1", "-b", branch, url, repoPath)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("failed to clone %s: %v - %s", repo, err, stderr.String())
	}

	return repoPath, nil
}

// AnalyzeRepo analyzes a cloned repository for Go modules and main packages
func AnalyzeRepo(repoPath, repo, branch string) (*RepoAnalysis, error) {
	analysis := &RepoAnalysis{
		Repo:         repo,
		Branch:       branch,
		GoModules:    []string{},
		MainPackages: []string{},
		ClonePath:    repoPath,
	}

	// Find all go.mod files
	err := filepath.Walk(repoPath, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil // Skip errors
		}

		// Skip vendor and hidden directories
		if info.IsDir() {
			name := info.Name()
			if name == "vendor" || strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			return nil
		}

		if info.Name() == "go.mod" {
			relPath, _ := filepath.Rel(repoPath, filepath.Dir(path))
			if relPath == "" {
				relPath = "."
			}
			analysis.GoModules = append(analysis.GoModules, relPath)
		}

		return nil
	})

	if err != nil {
		return nil, fmt.Errorf("failed to walk repo: %w", err)
	}

	// Find main packages using go list
	mainPackages, err := findMainPackages(repoPath)
	if err != nil {
		// Don't fail completely, just log warning
		fmt.Fprintf(os.Stderr, "  Warning: failed to find main packages: %v\n", err)
	} else {
		analysis.MainPackages = mainPackages
	}

	return analysis, nil
}

func findMainPackages(repoPath string) ([]string, error) {
	var mainPackages []string

	// Find all go.mod directories and run go list in each
	goModDirs := []string{}
	filepath.Walk(repoPath, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if info.IsDir() {
			name := info.Name()
			if name == "vendor" || strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if info.Name() == "go.mod" {
			goModDirs = append(goModDirs, filepath.Dir(path))
		}
		return nil
	})

	// If no go.mod found, try root
	if len(goModDirs) == 0 {
		goModDirs = []string{repoPath}
	}

	for _, modDir := range goModDirs {
		cmd := exec.Command("go", "list", "-f", `{{if eq .Name "main"}}{{.Dir}}{{end}}`, "./...")
		cmd.Dir = modDir
		cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOWORK=off")

		output, err := cmd.Output()
		if err != nil {
			continue // Skip modules that fail
		}

		scanner := bufio.NewScanner(bytes.NewReader(output))
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}

			// Convert absolute path to relative
			relPath, err := filepath.Rel(repoPath, line)
			if err != nil {
				relPath = line
			}
			mainPackages = append(mainPackages, relPath)
		}
	}

	return mainPackages, nil
}

// GetAvailableBranches returns list of branches available for analysis
func GetAvailableBranches(repoPath string) ([]string, error) {
	cmd := exec.Command("git", "branch", "-r")
	cmd.Dir = repoPath

	output, err := cmd.Output()
	if err != nil {
		return nil, err
	}

	var branches []string
	scanner := bufio.NewScanner(bytes.NewReader(output))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		line = strings.TrimPrefix(line, "origin/")
		if strings.HasPrefix(line, "openshift-4.") {
			// Extract just the version part
			parts := strings.Fields(line)
			if len(parts) > 0 {
				branches = append(branches, parts[0])
			}
		}
	}

	return branches, nil
}

// FetchAllBranches fetches all remote branches for a repository
func FetchAllBranches(repoPath string) error {
	cmd := exec.Command("git", "fetch", "--all", "--depth", "1")
	cmd.Dir = repoPath
	cmd.Stderr = os.Stderr
	return cmd.Run()
}
