package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
)

// streamsWorkItem represents a single (component, OCP version) unit of work.
type streamsWorkItem struct {
	repo             string
	repoName         string // short name after org/, e.g. "cluster-config-operator"
	component        string // ocp-build-data image name
	payloadName      string
	sourceBranch     string // e.g. "release-4.17"
	ocpBranch        string // e.g. "openshift-4.17"
	ocpVersion       string // e.g. "4.17"
	builderStream    string // e.g. "rhel-9-golang"
	streamsGoVersion string // Go version extracted from streams.yml builder image
	maxGoVersion     string // from MaxGoVersions map (informational)
}

// RunStreamsCheck is the entry point for the --streams-check mode.
//
// Phase 1 (sequential): for each OCP branch, checkout ocp-build-data, parse
// streams.yml and images/*.yml, and build a flat list of work items with
// the streams Go version already resolved.
//
// Phase 2 (concurrent): a worker pool clones each source repo and compares
// the streams Go version against the CI Go version.
func RunStreamsCheck(workDir string, branches []string, skipClone bool, outputFile string, workers int) {
	fmt.Fprintf(os.Stderr, "=== Streams-Based Go Version Checker ===\n")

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

	type seenKey struct{ component, ocpVersion string }
	seen := make(map[seenKey]bool)
	var workItems []streamsWorkItem

	for _, branch := range branches {
		ocpVersion := ocpVersionFromBranch(branch)
		fmt.Fprintf(os.Stderr, "\n[pre-parse] Branch: %s (OCP %s)\n", branch, ocpVersion)

		if err := CheckoutBranch(ocpBuildDataPath, branch); err != nil {
			fmt.Fprintf(os.Stderr, "  Warning: failed to checkout %s: %v\n", branch, err)
			continue
		}

		// Parse streams.yml for this OCP version
		streamsMap, err := ParseStreamsYaml(ocpBuildDataPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "  Warning: failed to parse streams.yml: %v\n", err)
			continue
		}

		configs, err := ParseOCPBuildDataNoBranch(ocpBuildDataPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "  Warning: failed to parse ocp-build-data: %v\n", err)
			continue
		}

		payloadConfigs := FilterPayloadImages(configs)
		fmt.Fprintf(os.Stderr, "  Payload images: %d / %d total\n", len(payloadConfigs), len(configs))

		sourceBranch := strings.Replace(branch, "openshift-", "release-", 1)
		maxGoVer := MaxGoVersions[ocpVersion]

		for _, img := range payloadConfigs {
			key := seenKey{component: img.Name, ocpVersion: ocpVersion}
			if seen[key] {
				continue
			}
			seen[key] = true

			stream := img.BuilderStream
			var streamsGoVer string
			if stream != "" {
				if entry, ok := streamsMap[stream]; ok && entry.Image != "" {
					streamsGoVer = ExtractGoVersionFromBuilderImage(entry.Image)
				}
			}

			parts := strings.SplitN(img.SourceRepo, "/", 2)
			repoName := img.SourceRepo
			if len(parts) == 2 {
				repoName = parts[1]
			}

			workItems = append(workItems, streamsWorkItem{
				repo:             img.SourceRepo,
				repoName:         repoName,
				component:        img.Name,
				payloadName:      img.PayloadName,
				sourceBranch:     sourceBranch,
				ocpBranch:        branch,
				ocpVersion:       ocpVersion,
				builderStream:    stream,
				streamsGoVersion: streamsGoVer,
				maxGoVersion:     maxGoVer,
			})
		}
	}

	fmt.Fprintf(os.Stderr, "\nTotal work items: %d\n", len(workItems))
	if len(workItems) == 0 {
		fmt.Fprintf(os.Stderr, "No work items found — nothing to check.\n")
		return
	}

	// Clone openshift/release once for CI config fallback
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

	jobs := make(chan streamsWorkItem, len(workItems))
	results := make(chan StreamsCheckResult, len(workItems))

	var mu sync.Mutex
	var wg sync.WaitGroup

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for item := range jobs {
				result := processStreamsItem(item, workDir, releaseRepoPath, skipClone, &mu)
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

	var allResults []StreamsCheckResult
	for r := range results {
		allResults = append(allResults, r)
	}

	// Sort: by OCP version (numeric), then repo, then component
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
	report := StreamsCheckReport{
		TotalComponents: len(allResults),
		Results:         allResults,
	}
	for _, r := range allResults {
		if r.Error != "" {
			report.ErrorCount++
		} else if r.CIConfigMissing && r.CIGoVersion == "" {
			report.MissingCICount++
		} else if r.Mismatch {
			report.MismatchCount++
		} else {
			report.MatchCount++
		}
		if r.CIVersionConflict {
			report.CIVersionConflictCount++
		}
	}

	fmt.Fprintf(os.Stderr, "\n=== Streams Check Summary ===\n")
	fmt.Fprintf(os.Stderr, "Total components    : %d\n", report.TotalComponents)
	fmt.Fprintf(os.Stderr, "Match               : %d\n", report.MatchCount)
	fmt.Fprintf(os.Stderr, "Mismatch            : %d\n", report.MismatchCount)
	fmt.Fprintf(os.Stderr, "CI missing          : %d\n", report.MissingCICount)
	fmt.Fprintf(os.Stderr, "CI version conflict : %d\n", report.CIVersionConflictCount)
	fmt.Fprintf(os.Stderr, "Errors              : %d\n", report.ErrorCount)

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

// processStreamsItem handles a single work item: clone (if needed), read CI
// config, read go.mod, and compare against the streams Go version.
func processStreamsItem(item streamsWorkItem, workDir, releaseRepoPath string, skipClone bool, mu *sync.Mutex) StreamsCheckResult {
	logf(mu, "  [worker] Checking %s (%s) @ %s...\n", item.component, item.repo, item.sourceBranch)

	result := StreamsCheckResult{
		Repo:             item.repo,
		Component:        item.component,
		PayloadName:      item.payloadName,
		Branch:           item.sourceBranch,
		OCPVersion:       item.ocpVersion,
		BuilderStream:    item.builderStream,
		StreamsGoVersion: item.streamsGoVersion,
		MaxGoVersion:     item.maxGoVersion,
	}

	// Clone or locate the source repo
	var repoPath string
	if !skipClone {
		var cloneErr error
		repoPath, cloneErr = CloneSourceRepo(workDir, item.repo, item.sourceBranch)
		if cloneErr != nil {
			logf(mu, "  [worker] Clone failed for %s: %v\n", item.repo, cloneErr)
			repoPath = ""
		}
	} else {
		safeName := strings.ReplaceAll(item.repo, "/", "_")
		candidate := filepath.Join(workDir, "repos", safeName, item.sourceBranch)
		if _, err := os.Stat(candidate); err == nil {
			repoPath = candidate
		}
	}

	// Step 1: Read release repo ci-operator config.
	// Path: ci-operator/config/openshift/<repoName>/openshift-<repoName>-<sourceBranch>.yaml
	// from_repository: true means the component manages its own build root via .ci-operator.yaml;
	// in that case we skip setting ReleaseRepoGoVersion and let Step 2 handle it.
	if releaseRepoPath != "" {
		tag, fromRepository, err := ReadBuildRootFromReleaseRepo(releaseRepoPath, item.repoName, item.sourceBranch)
		if err == nil {
			if fromRepository {
				logf(mu, "  [worker] %s: release repo config has from_repository=true\n", item.component)
			} else if tag != "" {
				if goVer := ExtractGoVersionFromTag(tag); goVer != "" {
					result.ReleaseRepoGoVersion = goVer
					logf(mu, "  [worker] %s: release repo Go version: %s\n", item.component, goVer)
				}
			}
		} else {
			logf(mu, "  [worker] %s: release repo config not found: %v\n", item.component, err)
		}
	}

	// Step 2: Always read .ci-operator.yaml from the source repo (independent of Step 1).
	if repoPath != "" {
		cfg, missing, err := ReadCIOperatorConfig(repoPath)
		if err != nil {
			logf(mu, "  [worker] %s: error reading .ci-operator.yaml: %v\n", item.component, err)
		}
		if missing {
			result.CIConfigMissing = true
		} else if cfg != nil && cfg.BuildRootImage.Tag != "" {
			result.CIOperatorGoVersion = ExtractGoVersionFromTag(cfg.BuildRootImage.Tag)
		}
	}

	// Step 3: Derive effective CI Go version — release repo takes precedence.
	if result.ReleaseRepoGoVersion != "" {
		result.CIGoVersion = result.ReleaseRepoGoVersion
	} else {
		result.CIGoVersion = result.CIOperatorGoVersion
	}

	// Step 4: Flag when both sources are present but disagree.
	if result.ReleaseRepoGoVersion != "" && result.CIOperatorGoVersion != "" &&
		compareGoVersion(result.ReleaseRepoGoVersion, result.CIOperatorGoVersion) != 0 {
		result.CIVersionConflict = true
		logf(mu, "  [worker] %s: CI version conflict: release-repo=%s .ci-operator.yaml=%s\n",
			item.component, result.ReleaseRepoGoVersion, result.CIOperatorGoVersion)
	}

	// Read go.mod
	if repoPath != "" {
		modInfo := ReadGoMod(repoPath)
		if modInfo.Missing {
			result.GoModMissing = true
		} else {
			result.GoModVersion = modInfo.GoVersion
			result.GoModToolchain = modInfo.Toolchain
		}
	}

	// Compare: streams Go version vs CI Go version
	if item.streamsGoVersion != "" && result.CIGoVersion != "" {
		result.Mismatch = compareGoVersion(item.streamsGoVersion, result.CIGoVersion) != 0
	}

	// Log summary
	if result.CIConfigMissing && result.CIGoVersion == "" {
		logf(mu, "  [worker] %s: CI config MISSING\n", item.component)
	} else if result.CIGoVersion != "" {
		matchStr := "MATCH"
		if result.Mismatch {
			matchStr = "MISMATCH"
		}
		logf(mu, "  [worker] %s: streams=%s ci=%s [%s]\n",
			item.component, item.streamsGoVersion, result.CIGoVersion, matchStr)
	}

	return result
}
