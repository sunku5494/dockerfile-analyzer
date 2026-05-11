package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

// releaseRepoConfig is the minimal YAML structure for ci-operator config files
// found in the openshift/release repo.
type releaseRepoConfig struct {
	BuildRoot struct {
		FromRepository bool `yaml:"from_repository"`
		ImageStreamTag struct {
			Name      string `yaml:"name"`
			Namespace string `yaml:"namespace"`
			Tag       string `yaml:"tag"`
		} `yaml:"image_stream_tag"`
	} `yaml:"build_root"`
}

// buildRootWorkItem represents a single (repo, branch, component) unit of work.
type buildRootWorkItem struct {
	repo         string
	repoName     string // short name after org/, e.g. "cluster-network-operator"
	component    string // ocp-build-data image name
	sourceBranch string // e.g. "release-4.14"
	ocpBranch    string // e.g. "openshift-4.14"
	ocpVersion   string // e.g. "4.14"
}

// CloneReleaseRepo shallow-clones the openshift/release repo (default branch).
func CloneReleaseRepo(workDir string) (string, error) {
	repoPath := filepath.Join(workDir, "release")

	if _, err := os.Stat(filepath.Join(repoPath, ".git")); err == nil {
		fmt.Fprintf(os.Stderr, "openshift/release already cloned at %s, fetching latest...\n", repoPath)

		fetchCmd := exec.Command("git", "fetch", "origin", "--depth", "1")
		fetchCmd.Dir = repoPath
		fetchCmd.Stderr = os.Stderr
		if err := fetchCmd.Run(); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: fetch failed for openshift/release: %v\n", err)
			return repoPath, nil
		}

		resetCmd := exec.Command("git", "reset", "--hard", "FETCH_HEAD")
		resetCmd.Dir = repoPath
		resetCmd.Stderr = os.Stderr
		if err := resetCmd.Run(); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: reset failed for openshift/release: %v\n", err)
		}

		return repoPath, nil
	}

	if err := os.MkdirAll(filepath.Dir(repoPath), 0755); err != nil {
		return "", err
	}

	fmt.Fprintf(os.Stderr, "Cloning openshift/release (this may take a moment)...\n")
	cmd := exec.Command("git", "clone", "--depth", "1",
		"--filter=blob:none", "--sparse",
		"https://github.com/openshift/release.git", repoPath)
	cmd.Stderr = os.Stderr

	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("failed to clone openshift/release: %w", err)
	}

	// Sparse-checkout only the ci-operator/config/openshift directory
	sparseCmd := exec.Command("git", "sparse-checkout", "set", "ci-operator/config/openshift")
	sparseCmd.Dir = repoPath
	sparseCmd.Stderr = os.Stderr
	if err := sparseCmd.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: sparse-checkout failed, full tree available: %v\n", err)
	}

	return repoPath, nil
}

// ReadBuildRootFromReleaseRepo reads the ci-operator config for a given repo
// and branch from the openshift/release clone.
//
// It returns the image_stream_tag.tag value and a fromRepository flag.
// When fromRepository is true the config delegates to the source repo's own
// .ci-operator.yaml (from_repository: true) and tag will be empty.
func ReadBuildRootFromReleaseRepo(releaseRepoPath, repoName, branchName string) (tag string, fromRepository bool, err error) {
	configPath := filepath.Join(releaseRepoPath,
		"ci-operator", "config", "openshift", repoName,
		fmt.Sprintf("openshift-%s-%s.yaml", repoName, branchName))

	data, readErr := os.ReadFile(configPath)
	if os.IsNotExist(readErr) {
		return "", false, fmt.Errorf("config not found at %s", configPath)
	}
	if readErr != nil {
		return "", false, fmt.Errorf("reading release config: %w", readErr)
	}

	var cfg releaseRepoConfig
	if parseErr := yaml.Unmarshal(data, &cfg); parseErr != nil {
		return "", false, fmt.Errorf("parsing release config: %w", parseErr)
	}

	if cfg.BuildRoot.FromRepository {
		return "", true, nil
	}

	tag = cfg.BuildRoot.ImageStreamTag.Tag
	if tag == "" {
		return "", false, fmt.Errorf("build_root.image_stream_tag.tag is empty in %s", configPath)
	}
	return tag, false, nil
}

// RunBuildRootCheck is the entry point for the --build-root-check mode.
//
// Phase 1 (sequential): checkout each ocp-build-data branch, parse payload
// images, and build a deduplicated list of work items.
//
// Phase 2 (concurrent): a worker pool clones each source repo, reads the
// build-root tag from .ci-operator.yaml (primary) or the openshift/release
// ci-operator config (fallback).
func RunBuildRootCheck(workDir string, branches []string, skipClone bool, outputFile string, workers int) {
	fmt.Fprintf(os.Stderr, "=== Build Root Tag Checker ===\n")

	// --- Phase 1: sequential pre-parse ---
	fmt.Fprintf(os.Stderr, "Cloning ocp-build-data...\n")
	ocpBuildDataPath, err := CloneOCPBuildData(workDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	fmt.Fprintf(os.Stderr, "Fetching all branches...\n")
	if err := FetchAllBranches(ocpBuildDataPath); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: failed to fetch branches: %v\n", err)
	}

	type seenKey struct{ repo, ocpVersion string }
	seen := make(map[seenKey]bool)
	var workItems []buildRootWorkItem

	for _, branch := range branches {
		ocpVersion := ocpVersionFromBranch(branch)
		fmt.Fprintf(os.Stderr, "\n[pre-parse] Branch: %s (OCP %s)\n", branch, ocpVersion)

		if err := CheckoutBranch(ocpBuildDataPath, branch); err != nil {
			fmt.Fprintf(os.Stderr, "  Warning: failed to checkout %s: %v\n", branch, err)
			continue
		}

		configs, err := ParseOCPBuildDataNoBranch(ocpBuildDataPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "  Warning: failed to parse ocp-build-data: %v\n", err)
			continue
		}

		payloadConfigs := FilterPayloadImages(configs)
		fmt.Fprintf(os.Stderr, "  Payload images: %d / %d total\n", len(payloadConfigs), len(configs))

		grouped := GroupByRepo(payloadConfigs)
		fmt.Fprintf(os.Stderr, "  Unique payload repos: %d\n", len(grouped))

		sourceBranch := strings.Replace(branch, "openshift-", "release-", 1)

		for repo, repoImages := range grouped {
			key := seenKey{repo: repo, ocpVersion: ocpVersion}
			if seen[key] {
				continue
			}
			seen[key] = true

			parts := strings.SplitN(repo, "/", 2)
			repoName := repo
			if len(parts) == 2 {
				repoName = parts[1]
			}

			for _, img := range repoImages.Images {
				if !img.ForPayload {
					continue
				}
				workItems = append(workItems, buildRootWorkItem{
					repo:         repo,
					repoName:     repoName,
					component:    img.Name,
					sourceBranch: sourceBranch,
					ocpBranch:    branch,
					ocpVersion:   ocpVersion,
				})
			}
		}
	}

	fmt.Fprintf(os.Stderr, "\nTotal work items: %d\n", len(workItems))
	if len(workItems) == 0 {
		fmt.Fprintf(os.Stderr, "No work items found — nothing to check.\n")
		return
	}

	// Clone openshift/release once for fallback lookups
	var releaseRepoPath string
	if !skipClone {
		releaseRepoPath, err = CloneReleaseRepo(workDir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Warning: could not clone openshift/release (fallback will be unavailable): %v\n", err)
		}
	} else {
		candidate := filepath.Join(workDir, "release")
		if _, statErr := os.Stat(filepath.Join(candidate, ".git")); statErr == nil {
			releaseRepoPath = candidate
		}
	}

	// --- Phase 2: concurrent worker pool ---
	if workers <= 0 {
		workers = runtime.NumCPU()
	}
	if workers > len(workItems) {
		workers = len(workItems)
	}
	fmt.Fprintf(os.Stderr, "Starting %d workers...\n\n", workers)

	jobs := make(chan buildRootWorkItem, len(workItems))
	results := make(chan BuildRootResult, len(workItems))

	var mu sync.Mutex
	var wg sync.WaitGroup

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for item := range jobs {
				result := processBuildRootItem(item, workDir, releaseRepoPath, skipClone, &mu)
				results <- result
			}
		}()
	}

	for _, item := range workItems {
		jobs <- item
	}
	close(jobs)

	go func() {
		wg.Wait()
		close(results)
	}()

	var allResults []BuildRootResult
	for r := range results {
		allResults = append(allResults, r)
	}

	sort.Slice(allResults, func(i, j int) bool {
		vi := allResults[i].OCPVersion
		vj := allResults[j].OCPVersion
		if vi != vj {
			return compareGoVersion(vi, vj) < 0
		}
		if allResults[i].Repo != allResults[j].Repo {
			return allResults[i].Repo < allResults[j].Repo
		}
		return allResults[i].Component < allResults[j].Component
	})

	// Build report
	tagMap := make(map[string]string)
	report := BuildRootReport{
		TotalComponents: len(allResults),
		TagMap:          tagMap,
		Results:         allResults,
	}

	for _, r := range allResults {
		mapKey := fmt.Sprintf("%s_%s", r.Component, r.Branch)
		if r.Tag != "" {
			tagMap[mapKey] = r.Tag
		}
		switch r.TagSource {
		case "ci-operator.yaml":
			report.FromCIOperator++
		case "release-repo":
			report.FromReleaseRepo++
		default:
			report.Missing++
		}
	}

	fmt.Fprintf(os.Stderr, "\n=== Build Root Tag Check Summary ===\n")
	fmt.Fprintf(os.Stderr, "Total components checked : %d\n", report.TotalComponents)
	fmt.Fprintf(os.Stderr, "From .ci-operator.yaml   : %d\n", report.FromCIOperator)
	fmt.Fprintf(os.Stderr, "From openshift/release   : %d\n", report.FromReleaseRepo)
	fmt.Fprintf(os.Stderr, "Missing / error          : %d\n", report.Missing)

	jsonOutput, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error marshaling JSON: %v\n", err)
		os.Exit(1)
	}

	if outputFile != "" {
		if err := os.WriteFile(outputFile, jsonOutput, 0644); err != nil {
			fmt.Fprintf(os.Stderr, "Error writing output file: %v\n", err)
			os.Exit(1)
		}
		fmt.Fprintf(os.Stderr, "Report written to %s\n", outputFile)
	} else {
		fmt.Println(string(jsonOutput))
	}
}

// processBuildRootItem clones (if needed) a single source repo, reads the
// build-root tag from .ci-operator.yaml, and falls back to the openshift/release
// ci-operator config when the file is absent. Safe for concurrent use.
func processBuildRootItem(item buildRootWorkItem, workDir, releaseRepoPath string, skipClone bool, mu *sync.Mutex) BuildRootResult {
	logf(mu, "  [worker] Checking %s (%s) @ %s...\n", item.component, item.repo, item.sourceBranch)

	result := BuildRootResult{
		Repo:       item.repo,
		Component:  item.component,
		Branch:     item.sourceBranch,
		OCPVersion: item.ocpVersion,
	}

	// Clone or locate the source repo
	var repoPath string
	if !skipClone {
		var err error
		repoPath, err = CloneSourceRepo(workDir, item.repo, item.sourceBranch)
		if err != nil {
			logf(mu, "  [worker] Clone failed for %s: %v\n", item.repo, err)
			// Fall through to release-repo fallback
			repoPath = ""
		}
	} else {
		safeName := strings.ReplaceAll(item.repo, "/", "_")
		candidate := filepath.Join(workDir, "repos", safeName, item.sourceBranch)
		if _, err := os.Stat(candidate); err == nil {
			repoPath = candidate
		}
	}

	// Primary: .ci-operator.yaml from the source repo
	if repoPath != "" {
		cfg, missing, err := ReadCIOperatorConfig(repoPath)
		if err != nil {
			logf(mu, "  [worker] %s: error reading .ci-operator.yaml: %v\n", item.component, err)
		}
		if !missing && cfg != nil && cfg.BuildRootImage.Tag != "" {
			result.Tag = cfg.BuildRootImage.Tag
			result.TagSource = "ci-operator.yaml"
			logf(mu, "  [worker] %s: tag=%s (from .ci-operator.yaml)\n", item.component, result.Tag)
			return result
		}
	}

	// Fallback: openshift/release ci-operator config
	if releaseRepoPath != "" {
		tag, _, err := ReadBuildRootFromReleaseRepo(releaseRepoPath, item.repoName, item.sourceBranch)
		if err == nil && tag != "" {
			result.Tag = tag
			result.TagSource = "release-repo"
			logf(mu, "  [worker] %s: tag=%s (from release repo)\n", item.component, result.Tag)
			return result
		}
		if err != nil {
			logf(mu, "  [worker] %s: release-repo fallback failed: %v\n", item.component, err)
		}
	}

	result.Error = "build_root tag not found in .ci-operator.yaml or release repo"
	logf(mu, "  [worker] %s: tag NOT FOUND\n", item.component)
	return result
}
