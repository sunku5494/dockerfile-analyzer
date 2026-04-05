package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

// MaxGoVersions maps OCP release version to the expected maximum Go version
var MaxGoVersions = map[string]string{
	"4.12": "1.19",
	"4.13": "1.19",
	"4.14": "1.20",
	"4.15": "1.20",
	"4.16": "1.21",
	"4.17": "1.22",
	"4.18": "1.22",
	"4.19": "1.23",
	"4.20": "1.24",
	"4.21": "1.24",
	"4.22": "1.25",
	"4.23": "1.26",
	"4.24": "1.26",
}

// ciOperatorConfig is the minimal structure needed from .ci-operator.yaml
type ciOperatorConfig struct {
	BuildRootImage struct {
		Name      string `yaml:"name"`
		Namespace string `yaml:"namespace"`
		Tag       string `yaml:"tag"`
	} `yaml:"build_root_image"`
}

// workItem represents a single (repo, branch) unit of work for the worker pool
type workItem struct {
	repo          string   // e.g. "openshift/cluster-network-operator"
	sourceBranch  string   // e.g. "release-4.14"
	ocpBranch     string   // e.g. "openshift-4.14"
	ocpVersion    string   // e.g. "4.14"
	isPayloadRepo bool     // true when the repo has at least one for_payload: true image
	payloadImages []string // ocp-build-data image names with for_payload: true
}

var goVersionTagRegex = regexp.MustCompile(`golang-(\d+\.\d+)`)

// ReadCIOperatorConfig reads .ci-operator.yaml from the repo root and returns the
// parsed config. If the file is absent, the second return value is true.
func ReadCIOperatorConfig(repoPath string) (*ciOperatorConfig, bool, error) {
	path := filepath.Join(repoPath, ".ci-operator.yaml")
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, true, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("reading .ci-operator.yaml: %w", err)
	}

	var cfg ciOperatorConfig
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, false, fmt.Errorf("parsing .ci-operator.yaml: %w", err)
	}
	return &cfg, false, nil
}

// ExtractGoVersionFromTag extracts the Go minor version (e.g. "1.20") from a
// build-root image tag like "rhel-8-release-golang-1.20-openshift-4.14".
// Returns an empty string if no golang version is found.
func ExtractGoVersionFromTag(tag string) string {
	m := goVersionTagRegex.FindStringSubmatch(tag)
	if len(m) < 2 {
		return ""
	}
	return m[1]
}

// goModInfo holds the relevant Go version fields from a go.mod file.
type goModInfo struct {
	GoVersion string // from "go X.Y" directive
	Toolchain string // from "toolchain goX.Y.Z" directive (Go 1.21+)
	Missing   bool
}

// ReadGoMod reads the root go.mod and extracts the go and toolchain directives.
func ReadGoMod(repoPath string) goModInfo {
	path := filepath.Join(repoPath, "go.mod")
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return goModInfo{Missing: true}
	}
	if err != nil {
		return goModInfo{Missing: true}
	}
	defer f.Close()

	var info goModInfo
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "go ") {
			parts := strings.Fields(line)
			if len(parts) >= 2 {
				info.GoVersion = majorMinor(parts[1])
			}
		} else if strings.HasPrefix(line, "toolchain ") {
			parts := strings.Fields(line)
			if len(parts) >= 2 {
				info.Toolchain = strings.TrimPrefix(parts[1], "go")
			}
		}
	}
	return info
}

// majorMinor returns the "X.Y" prefix of a version string (drops patch).
func majorMinor(v string) string {
	parts := strings.SplitN(v, ".", 3)
	if len(parts) >= 2 {
		return parts[0] + "." + parts[1]
	}
	return v
}

// compareGoVersion compares two "X.Y" version strings.
// Returns -1 if a < b, 0 if equal, +1 if a > b.
func compareGoVersion(a, b string) int {
	aParts := strings.SplitN(a, ".", 2)
	bParts := strings.SplitN(b, ".", 2)

	if len(aParts) < 2 || len(bParts) < 2 {
		if a == b {
			return 0
		}
		if a < b {
			return -1
		}
		return 1
	}

	aMaj, _ := strconv.Atoi(aParts[0])
	bMaj, _ := strconv.Atoi(bParts[0])
	if aMaj != bMaj {
		if aMaj < bMaj {
			return -1
		}
		return 1
	}

	aMin, _ := strconv.Atoi(aParts[1])
	bMin, _ := strconv.Atoi(bParts[1])
	if aMin < bMin {
		return -1
	}
	if aMin > bMin {
		return 1
	}
	return 0
}

// ocpVersionFromBranch converts an ocp-build-data branch name like
// "openshift-4.14" to the plain OCP version "4.14".
func ocpVersionFromBranch(branch string) string {
	return strings.TrimPrefix(branch, "openshift-")
}

var sourceBranchVersionRe = regexp.MustCompile(`release-(\d+\.\d+)`)

// ocpVersionFromSourceBranch extracts the OCP version from a source repo branch
// name like "release-4.14" → "4.14". Returns "" if the pattern doesn't match.
func ocpVersionFromSourceBranch(sourceBranch string) string {
	m := sourceBranchVersionRe.FindStringSubmatch(sourceBranch)
	if len(m) < 2 {
		return ""
	}
	return m[1]
}

// CheckRepoGoVersion inspects a cloned repo's .ci-operator.yaml and go.mod
// and compares the discovered Go versions against the expected maximum for the
// given OCP version.
func CheckRepoGoVersion(repoPath, repo, branch string) GoVersionResult {
	ocpVersion := ocpVersionFromBranch(branch)
	result := GoVersionResult{
		Repo:       repo,
		Branch:     branch,
		OCPVersion: ocpVersion,
	}

	expected, ok := MaxGoVersions[ocpVersion]
	if !ok {
		result.Error = fmt.Sprintf("no max Go version defined for OCP %s", ocpVersion)
		return result
	}
	result.ExpectedGoVersion = expected

	// --- .ci-operator.yaml ---
	cfg, missing, err := ReadCIOperatorConfig(repoPath)
	if err != nil {
		result.Error = err.Error()
	}
	if missing {
		result.CIConfigMissing = true
	} else if cfg != nil {
		ciVer := ExtractGoVersionFromTag(cfg.BuildRootImage.Tag)
		result.CIGoVersion = ciVer
		if ciVer != "" {
			result.CIVersionMatch = compareGoVersion(ciVer, expected) == 0
		}
	}

	// --- go.mod ---
	modInfo := ReadGoMod(repoPath)
	if modInfo.Missing {
		result.GoModMissing = true
	} else {
		result.GoModVersion = modInfo.GoVersion
		result.GoModToolchain = modInfo.Toolchain
		if modInfo.GoVersion != "" {
			result.GoModVersionMatch = compareGoVersion(modInfo.GoVersion, expected) == 0
		}
	}

	return result
}

// logf writes a formatted message to stderr under the protection of mu.
func logf(mu *sync.Mutex, format string, args ...interface{}) {
	mu.Lock()
	fmt.Fprintf(os.Stderr, format, args...)
	mu.Unlock()
}

// RunGoVersionCheck is the main entry point for the --go-version-check mode.
//
// Execution is split into two phases:
//
//  1. Sequential pre-parse: ocp-build-data is checked out once per branch and
//     all payload repos are collected into a flat workItem slice. This must be
//     sequential because the checkout mutates a shared git working tree.
//
//  2. Concurrent worker pool: each workItem (clone + check) is processed by one
//     of `workers` goroutines. workers<=0 defaults to runtime.NumCPU().
func RunGoVersionCheck(workDir string, branches []string, skipClone bool, outputFile string, workers int) {
	fmt.Fprintf(os.Stderr, "=== Go Version CI Checker ===\n")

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
	var workItems []workItem

	for _, branch := range branches {
		ocpVersion := ocpVersionFromBranch(branch)
		fmt.Fprintf(os.Stderr, "\n[pre-parse] Branch: %s (OCP %s)\n", branch, ocpVersion)

		if _, defined := MaxGoVersions[ocpVersion]; !defined {
			fmt.Fprintf(os.Stderr, "  Skipping: no max Go version defined for OCP %s\n", ocpVersion)
			continue
		}

		if err := CheckoutBranch(ocpBuildDataPath, branch); err != nil {
			fmt.Fprintf(os.Stderr, "  Warning: failed to checkout %s: %v\n", branch, err)
			continue
		}

		configs, err := ParseOCPBuildData(ocpBuildDataPath, branch)
		if err != nil {
			fmt.Fprintf(os.Stderr, "  Warning: failed to parse ocp-build-data: %v\n", err)
			continue
		}

		payloadConfigs := FilterPayloadImages(configs)
		fmt.Fprintf(os.Stderr, "  Payload images: %d / %d total\n", len(payloadConfigs), len(configs))

		grouped := GroupByRepo(payloadConfigs)
		fmt.Fprintf(os.Stderr, "  Unique payload repos: %d\n", len(grouped))

		for repo, repoImages := range grouped {
			key := seenKey{repo: repo, ocpVersion: ocpVersion}
			if seen[key] {
				continue
			}
			seen[key] = true

			sourceBranch := strings.Replace(branch, "openshift-", "release-", 1)
			if len(repoImages.Branches) > 0 {
				sourceBranch = repoImages.Branches[0]
			}

			// Collect the names of images from this repo that are in the payload.
			var payloadImageNames []string
			for _, img := range repoImages.Images {
				if img.ForPayload {
					payloadImageNames = append(payloadImageNames, img.Name)
				}
			}

			// #region agent log
			if f, err := os.OpenFile("/tmp/debug-626b36.log", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644); err == nil {
				branchesJSON, _ := json.Marshal(repoImages.Branches)
				expectedSrc := strings.Replace(branch, "openshift-", "release-", 1)
				mismatch := sourceBranch != expectedSrc
				fmt.Fprintf(f, "{\"sessionId\":\"626b36\",\"runId\":\"run1\",\"hypothesisId\":\"A-B-C\",\"location\":\"go_version_checker.go:preparse\",\"message\":\"work item built\",\"data\":{\"repo\":%q,\"ocpBranch\":%q,\"ocpVersion\":%q,\"resolvedBranches\":%s,\"sourceBranchChosen\":%q,\"expectedSrcBranch\":%q,\"mismatch\":%t},\"timestamp\":%d}\n",
					repo, branch, ocpVersion, branchesJSON, sourceBranch, expectedSrc, mismatch, time.Now().UnixMilli())
				f.Close()
			}
			// #endregion

			workItems = append(workItems, workItem{
				repo:          repo,
				sourceBranch:  sourceBranch,
				ocpBranch:     branch,
				ocpVersion:    ocpVersion,
				isPayloadRepo: true,
				payloadImages: payloadImageNames,
			})
		}
	}

	fmt.Fprintf(os.Stderr, "\nTotal work items: %d\n", len(workItems))

	if len(workItems) == 0 {
		fmt.Fprintf(os.Stderr, "No work items found — nothing to check.\n")
		return
	}

	// --- Phase 2: concurrent worker pool ---
	if workers <= 0 {
		workers = runtime.NumCPU()
	}
	if workers > len(workItems) {
		workers = len(workItems)
	}
	fmt.Fprintf(os.Stderr, "Starting %d workers...\n\n", workers)

	jobs := make(chan workItem, len(workItems))
	results := make(chan GoVersionResult, len(workItems))

	var mu sync.Mutex // guards stderr from concurrent workers
	var wg sync.WaitGroup

	// Launch workers
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for item := range jobs {
				result := processWorkItem(item, workDir, skipClone, &mu)
				results <- result
			}
		}()
	}

	// Feed jobs
	for _, item := range workItems {
		jobs <- item
	}
	close(jobs)

	// Close results channel once all workers are done
	go func() {
		wg.Wait()
		close(results)
	}()

	// Collect results
	var allResults []GoVersionResult
	for r := range results {
		allResults = append(allResults, r)
	}

	// Sort for deterministic output: by OCP version (numeric), then repo name
	sort.Slice(allResults, func(i, j int) bool {
		vi := allResults[i].OCPVersion
		vj := allResults[j].OCPVersion
		if vi != vj {
			return compareGoVersion(vi, vj) < 0
		}
		return allResults[i].Repo < allResults[j].Repo
	})

	// Build summary report
	report := GoVersionReport{
		TotalRepos: len(allResults),
		Results:    allResults,
	}
	for _, r := range allResults {
		if r.CIConfigMissing {
			report.MissingCICount++
		} else if r.CIGoVersion != "" {
			if r.CIVersionMatch {
				report.CIMatchCount++
			} else {
				report.CIMismatchCount++
			}
		}
		if r.GoModMissing {
			report.MissingGoModCount++
		} else if r.GoModVersion != "" {
			if r.GoModVersionMatch {
				report.GoModMatchCount++
			} else {
				report.GoModMismatchCount++
			}
		}
	}

	fmt.Fprintf(os.Stderr, "\n=== Go Version Check Summary ===\n")
	fmt.Fprintf(os.Stderr, "Total repos checked : %d\n", report.TotalRepos)
	fmt.Fprintf(os.Stderr, "CI config  - match  : %d | mismatch: %d | missing: %d\n",
		report.CIMatchCount, report.CIMismatchCount, report.MissingCICount)
	fmt.Fprintf(os.Stderr, "go.mod     - match  : %d | mismatch: %d | missing: %d\n",
		report.GoModMatchCount, report.GoModMismatchCount, report.MissingGoModCount)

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

// processWorkItem clones (if needed) and checks a single repo's Go versions.
// It is safe to call from multiple goroutines concurrently.
func processWorkItem(item workItem, workDir string, skipClone bool, mu *sync.Mutex) GoVersionResult {
	logf(mu, "  [worker] Checking %s @ %s...\n", item.repo, item.sourceBranch)

	// #region agent log
	if f, err := os.OpenFile("/tmp/debug-626b36.log", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644); err == nil {
		fmt.Fprintf(f, "{\"sessionId\":\"626b36\",\"runId\":\"run1\",\"hypothesisId\":\"C-D\",\"location\":\"go_version_checker.go:processWorkItem\",\"message\":\"worker received item\",\"data\":{\"repo\":%q,\"ocpBranch\":%q,\"ocpVersion\":%q,\"sourceBranch\":%q},\"timestamp\":%d}\n",
			item.repo, item.ocpBranch, item.ocpVersion, item.sourceBranch, time.Now().UnixMilli())
		f.Close()
	}
	// #endregion

	// Determine which OCP version to use for the expected Go version comparison.
	// When ocp-build-data pins a component to a newer source branch (e.g. OCP 4.12
	// points to release-4.14), we compare against the source branch's OCP version
	// so the check is meaningful. The original ocp-build-data context is preserved
	// in OCPVersion; SourceBranchOCPVersion records the pinned version.
	srcBranchOCPVersion := ocpVersionFromSourceBranch(item.sourceBranch)
	effectiveOCPVersion := item.ocpVersion
	pinned := false
	if srcBranchOCPVersion != "" && srcBranchOCPVersion != item.ocpVersion {
		effectiveOCPVersion = srcBranchOCPVersion
		pinned = true
	}

	var repoPath string
	if !skipClone {
		var err error
		repoPath, err = CloneSourceRepo(workDir, item.repo, item.sourceBranch)
		if err != nil {
			logf(mu, "  [worker] Clone failed: %s: %v\n", item.repo, err)
			return GoVersionResult{
				Repo:                   item.repo,
				Branch:                 item.sourceBranch,
				OCPVersion:             item.ocpVersion,
				SourceBranchOCPVersion: srcBranchOCPVersion,
				BranchPinned:           pinned,
				IsPayloadRepo:          item.isPayloadRepo,
				PayloadImages:          item.payloadImages,
				ExpectedGoVersion:      MaxGoVersions[effectiveOCPVersion],
				Error:                  fmt.Sprintf("clone failed: %v", err),
			}
		}
	} else {
		safeName := strings.ReplaceAll(item.repo, "/", "_")
		repoPath = filepath.Join(workDir, "repos", safeName, item.sourceBranch)
		if _, err := os.Stat(repoPath); os.IsNotExist(err) {
			logf(mu, "  [worker] Repo not found at %s, skipping\n", repoPath)
			return GoVersionResult{
				Repo:                   item.repo,
				Branch:                 item.sourceBranch,
				OCPVersion:             item.ocpVersion,
				SourceBranchOCPVersion: srcBranchOCPVersion,
				BranchPinned:           pinned,
				IsPayloadRepo:          item.isPayloadRepo,
				PayloadImages:          item.payloadImages,
				ExpectedGoVersion:      MaxGoVersions[effectiveOCPVersion],
				Error:                  fmt.Sprintf("repo not found at %s", repoPath),
			}
		}
	}

	// Use effectiveOCPVersion (source branch version when pinned) so that the
	// Go version comparison is against the right baseline.
	effectiveBranch := "openshift-" + effectiveOCPVersion
	result := CheckRepoGoVersion(repoPath, item.repo, effectiveBranch)
	result.Branch = item.sourceBranch
	result.OCPVersion = item.ocpVersion // restore original ocp-build-data context
	if pinned {
		result.SourceBranchOCPVersion = srcBranchOCPVersion
		result.BranchPinned = true
	}
	result.IsPayloadRepo = item.isPayloadRepo
	result.PayloadImages = item.payloadImages

	// Log result summary
	if result.CIConfigMissing {
		logf(mu, "  [worker] %s: .ci-operator.yaml MISSING\n", item.repo)
	} else if result.CIGoVersion != "" {
		matchStr := "MATCH"
		if !result.CIVersionMatch {
			matchStr = "MISMATCH"
		}
		logf(mu, "  [worker] %s: CI Go %s vs expected %s [%s]\n",
			item.repo, result.CIGoVersion, result.ExpectedGoVersion, matchStr)
	}

	if result.GoModMissing {
		logf(mu, "  [worker] %s: go.mod MISSING\n", item.repo)
	} else if result.GoModVersion != "" {
		matchStr := "MATCH"
		if !result.GoModVersionMatch {
			matchStr = "MISMATCH"
		}
		toolchainStr := ""
		if result.GoModToolchain != "" {
			toolchainStr = fmt.Sprintf(", toolchain: %s", result.GoModToolchain)
		}
		logf(mu, "  [worker] %s: go.mod Go %s%s vs expected %s [%s]\n",
			item.repo, result.GoModVersion, toolchainStr, result.ExpectedGoVersion, matchStr)
	}

	return result
}
