package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// ParseOCPBuildData parses all images/*.yml files from ocp-build-data repo
func ParseOCPBuildData(repoPath, branch string) ([]ImageConfig, error) {
	imagesDir := filepath.Join(repoPath, "images")

	entries, err := os.ReadDir(imagesDir)
	if err != nil {
		return nil, fmt.Errorf("failed to read images directory: %w", err)
	}

	var configs []ImageConfig

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".yml") {
			continue
		}

		configPath := filepath.Join(imagesDir, entry.Name())
		config, err := parseImageConfig(configPath, branch)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Warning: failed to parse %s: %v\n", entry.Name(), err)
			continue
		}

		if config != nil {
			configs = append(configs, *config)
		}
	}

	return configs, nil
}

func parseImageConfig(path, branch string) (*ImageConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	var content OCPBuildDataContent
	if err := yaml.Unmarshal(data, &content); err != nil {
		return nil, err
	}

	// Skip if no source git info
	if content.Content.Source.Git.URL == "" && content.Content.Source.Git.Web == "" {
		return nil, nil
	}

	// Skip if no dockerfile
	if content.Content.Source.Dockerfile == "" {
		return nil, nil
	}

	// Extract repo from git URL
	sourceRepo := extractRepoFromURL(content.Content.Source.Git.URL)
	if sourceRepo == "" {
		sourceRepo = extractRepoFromURL(content.Content.Source.Git.Web)
	}

	// Convert branch pattern like "release-{MAJOR}.{MINOR}" to actual branch
	branchPattern := content.Content.Source.Git.Branch.Target
	actualBranch := resolveBranchPattern(branchPattern, branch)

	var builderStream string
	if len(content.From.Builder) > 0 {
		builderStream = content.From.Builder[0].Stream
	}

	return &ImageConfig{
		Name:          content.Name,
		Dockerfile:    content.Content.Source.Dockerfile,
		SourceRepo:    sourceRepo,
		SourceRepoWeb: content.Content.Source.Git.Web,
		BranchPattern: actualBranch,
		ForPayload:    content.ForPayload,
		ForRelease:    content.ForRelease,
		ConfigFile:    filepath.Base(path),
		BuilderStream: builderStream,
		PayloadName:   content.PayloadName,
	}, nil
}

// extractRepoFromURL extracts org/repo from git URL
func extractRepoFromURL(url string) string {
	// Handle git@github.com:org/repo.git
	if strings.HasPrefix(url, "git@") {
		parts := strings.SplitN(url, ":", 2)
		if len(parts) == 2 {
			repo := strings.TrimSuffix(parts[1], ".git")
			// Convert openshift-priv to openshift
			repo = strings.Replace(repo, "openshift-priv/", "openshift/", 1)
			return repo
		}
	}

	// Handle https://github.com/org/repo
	if strings.Contains(url, "github.com") {
		parts := strings.Split(url, "github.com/")
		if len(parts) == 2 {
			repo := strings.TrimSuffix(parts[1], ".git")
			repo = strings.TrimSuffix(repo, "/")
			return repo
		}
	}

	return ""
}

// resolveBranchPattern converts branch pattern to actual branch name
func resolveBranchPattern(pattern, ocpBranch string) string {
	if pattern == "" {
		return ""
	}

	// ocpBranch is like "openshift-4.17"
	parts := strings.Split(ocpBranch, "-")
	if len(parts) < 2 {
		return pattern
	}

	version := parts[len(parts)-1] // "4.17"
	versionParts := strings.Split(version, ".")
	if len(versionParts) < 2 {
		return pattern
	}

	major := versionParts[0]
	minor := versionParts[1]

	// Replace {MAJOR} and {MINOR} in pattern
	result := pattern
	result = strings.ReplaceAll(result, "{MAJOR}", major)
	result = strings.ReplaceAll(result, "{MINOR}", minor)

	return result
}

// ParseOCPBuildDataNoBranch parses images/*.yml without resolving the
// branch.target pattern. Use this when the caller derives the source
// branch independently (e.g. go-version-check mode).
func ParseOCPBuildDataNoBranch(repoPath string) ([]ImageConfig, error) {
	return ParseOCPBuildData(repoPath, "")
}

// GroupByRepo groups image configs by source repository
func GroupByRepo(configs []ImageConfig) map[string]*RepoImages {
	grouped := make(map[string]*RepoImages)

	for _, config := range configs {
		if config.SourceRepo == "" {
			continue
		}

		key := config.SourceRepo
		if _, exists := grouped[key]; !exists {
			grouped[key] = &RepoImages{
				Repo:    config.SourceRepo,
				RepoWeb: config.SourceRepoWeb,
				Images:  []ImageConfig{},
			}
		}

		grouped[key].Images = append(grouped[key].Images, config)

		// Track branches
		if config.BranchPattern != "" {
			found := false
			for _, b := range grouped[key].Branches {
				if b == config.BranchPattern {
					found = true
					break
				}
			}
			if !found {
				grouped[key].Branches = append(grouped[key].Branches, config.BranchPattern)
			}
		}
	}

	return grouped
}

// FilterMultiImageRepos returns repos with 2+ different Dockerfiles
func FilterMultiImageRepos(grouped map[string]*RepoImages) map[string]*RepoImages {
	filtered := make(map[string]*RepoImages)

	for key, repoImages := range grouped {
		// Count unique Dockerfiles
		dockerfiles := make(map[string]bool)
		for _, img := range repoImages.Images {
			dockerfiles[img.Dockerfile] = true
		}

		if len(dockerfiles) >= 2 {
			filtered[key] = repoImages
		}
	}

	return filtered
}

// FilterPayloadImages returns only images with for_payload: true
func FilterPayloadImages(configs []ImageConfig) []ImageConfig {
	var filtered []ImageConfig
	for _, config := range configs {
		if config.ForPayload {
			filtered = append(filtered, config)
		}
	}
	return filtered
}

// StreamEntry holds the parsed fields we care about from a single stream
// definition in streams.yml.
type StreamEntry struct {
	Image string `yaml:"image"`
}

// ParseStreamsYaml reads streams.yml from the ocp-build-data checkout and
// returns a map of stream-name -> StreamEntry.
func ParseStreamsYaml(ocpBuildDataPath string) (map[string]StreamEntry, error) {
	path := filepath.Join(ocpBuildDataPath, "streams.yml")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading streams.yml: %w", err)
	}

	var raw map[string]StreamEntry
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parsing streams.yml: %w", err)
	}
	return raw, nil
}

// Matches versions like "v1.22.12-..." or "golang-builder-v1.22.12-..."
var builderImageVersionRegex = regexp.MustCompile(`v(\d+\.\d+)\.\d+`)

// ExtractGoVersionFromBuilderImage extracts the Go major.minor version from a
// builder image reference. Example inputs:
//
//	"quay.io/.../golang-builder-v1.22.12-202603181325.p2.g388ceb2.el9" -> "1.22"
//	"golang-builder-v1.23.10-202603131509.p2.gd0321dd.el9"            -> "1.23"
func ExtractGoVersionFromBuilderImage(imageRef string) string {
	m := builderImageVersionRegex.FindStringSubmatch(imageRef)
	if len(m) < 2 {
		return ""
	}
	return m[1]
}
