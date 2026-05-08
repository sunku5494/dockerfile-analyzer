package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func main() {
	// CLI flags
	workDir := flag.String("workdir", "./.analysis-data", "Working directory for cloned repos")
	branches := flag.String("branches", "4.12,4.13,4.14,4.15,4.16,4.17,4.18,4.19,4.20", "Comma-separated OCP versions to analyze")
	output := flag.String("output", "", "Output file for JSON report (default: stdout)")
	verbose := flag.Bool("verbose", false, "Enable verbose output")
	singleRepo := flag.String("repo", "", "Analyze only a specific repo (e.g., openshift/installer)")
	singleBranch := flag.String("branch", "", "Analyze only a specific branch (e.g., openshift-4.17)")
	skipClone := flag.Bool("skip-clone", false, "Skip cloning repos, use existing clones")
	listOnly := flag.Bool("list-only", false, "Only list candidate repos, don't analyze")
	payloadOnly := flag.Bool("payload-only", false, "Only analyze repos with payload images (for_payload: true)")
	allRepos := flag.Bool("all", false, "Analyze all repos, not just multi-image candidates")
	detectVendor := flag.Bool("detect-vendor", true, "Detect images built from vendor dependencies (default: true)")
	goVersionCheck := flag.Bool("go-version-check", false, "Check Go versions in .ci-operator.yaml and go.mod for core-payload repos")
	buildRootCheck := flag.Bool("build-root-check", false, "Extract build_root image tags for all payload component repos")
	streamsCheck := flag.Bool("streams-check", false, "Compare Go version from streams.yml builder images against CI Go version for core-payload repos")
	workers := flag.Int("workers", 0, "Number of parallel workers for --go-version-check / --build-root-check / --streams-check (0 = number of CPUs)")

	flag.Parse()

	// Streams check mode: run independently and exit
	if *streamsCheck {
		scBranches := strings.Split(*branches, ",")
		for i, b := range scBranches {
			scBranches[i] = "openshift-" + strings.TrimSpace(b)
		}
		if *singleBranch != "" {
			b := *singleBranch
			if !strings.HasPrefix(b, "openshift-") {
				b = "openshift-" + b
			}
			scBranches = []string{b}
		}
		if err := os.MkdirAll(*workDir, 0755); err != nil {
			fmt.Fprintf(os.Stderr, "Error creating work directory: %v\n", err)
			os.Exit(1)
		}
		RunStreamsCheck(*workDir, scBranches, *skipClone, *output, *workers)
		return
	}

	// Build-root check mode: run independently and exit
	if *buildRootCheck {
		brCheckBranches := strings.Split(*branches, ",")
		for i, b := range brCheckBranches {
			brCheckBranches[i] = "openshift-" + strings.TrimSpace(b)
		}
		if *singleBranch != "" {
			b := *singleBranch
			if !strings.HasPrefix(b, "openshift-") {
				b = "openshift-" + b
			}
			brCheckBranches = []string{b}
		}
		if err := os.MkdirAll(*workDir, 0755); err != nil {
			fmt.Fprintf(os.Stderr, "Error creating work directory: %v\n", err)
			os.Exit(1)
		}
		RunBuildRootCheck(*workDir, brCheckBranches, *skipClone, *output, *workers)
		return
	}

	// Go version check mode: run independently and exit
	if *goVersionCheck {
		// Build OCP version branch list (default covers 4.12–4.21 if user
		// didn't override; the existing -branches flag still applies)
		goCheckBranches := strings.Split(*branches, ",")
		for i, b := range goCheckBranches {
			goCheckBranches[i] = "openshift-" + strings.TrimSpace(b)
		}
		if *singleBranch != "" {
			b := *singleBranch
			if !strings.HasPrefix(b, "openshift-") {
				b = "openshift-" + b
			}
			goCheckBranches = []string{b}
		}
		if err := os.MkdirAll(*workDir, 0755); err != nil {
			fmt.Fprintf(os.Stderr, "Error creating work directory: %v\n", err)
			os.Exit(1)
		}
		RunGoVersionCheck(*workDir, goCheckBranches, *skipClone, *output, *workers)
		return
	}

	// Parse branches
	branchList := strings.Split(*branches, ",")
	for i, b := range branchList {
		branchList[i] = "openshift-" + strings.TrimSpace(b)
	}

	// Override with single branch if specified
	if *singleBranch != "" {
		if !strings.HasPrefix(*singleBranch, "openshift-") {
			*singleBranch = "openshift-" + *singleBranch
		}
		branchList = []string{*singleBranch}
	}

	// Create work directory
	if err := os.MkdirAll(*workDir, 0755); err != nil {
		fmt.Fprintf(os.Stderr, "Error creating work directory: %v\n", err)
		os.Exit(1)
	}

	fmt.Fprintf(os.Stderr, "=== Dockerfile Entry Point Mismatch Analyzer ===\n")
	fmt.Fprintf(os.Stderr, "Work directory: %s\n", *workDir)
	fmt.Fprintf(os.Stderr, "Branches to analyze: %v\n", branchList)
	fmt.Fprintf(os.Stderr, "\n")

	// Step 1: Clone ocp-build-data
	fmt.Fprintf(os.Stderr, "Step 1: Cloning ocp-build-data...\n")
	ocpBuildDataPath, err := CloneOCPBuildData(*workDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	// Fetch all branches
	fmt.Fprintf(os.Stderr, "Fetching all branches...\n")
	if err := FetchAllBranches(ocpBuildDataPath); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: failed to fetch branches: %v\n", err)
	}

	var allResults []AnalysisResult

	// Step 2: Analyze each branch
	for _, branch := range branchList {
		fmt.Fprintf(os.Stderr, "\n=== Analyzing branch: %s ===\n", branch)

		// Checkout branch
		if err := CheckoutBranch(ocpBuildDataPath, branch); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: failed to checkout %s: %v\n", branch, err)
			continue
		}

		// Parse image configs
		configs, err := ParseOCPBuildData(ocpBuildDataPath, branch)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Warning: failed to parse ocp-build-data: %v\n", err)
			continue
		}
		fmt.Fprintf(os.Stderr, "Found %d image configs\n", len(configs))

		// Filter to payload images if requested
		if *payloadOnly {
			configs = FilterPayloadImages(configs)
			fmt.Fprintf(os.Stderr, "Filtered to %d payload images\n", len(configs))
		}

		// Group by repo
		grouped := GroupByRepo(configs)
		fmt.Fprintf(os.Stderr, "Found %d unique source repos\n", len(grouped))

		// Filter to multi-image repos (candidates) unless --all is specified
		var candidates map[string]*RepoImages
		if *allRepos {
			candidates = grouped
			fmt.Fprintf(os.Stderr, "Analyzing all %d repos\n", len(candidates))
		} else {
			candidates = FilterMultiImageRepos(grouped)
			fmt.Fprintf(os.Stderr, "Found %d repos with multiple images (candidates)\n", len(candidates))
		}

		// Filter to single repo if specified
		if *singleRepo != "" {
			filtered := make(map[string]*RepoImages)
			for key, val := range candidates {
				if key == *singleRepo || strings.HasSuffix(key, "/"+*singleRepo) {
					filtered[key] = val
				}
			}
			candidates = filtered
			if len(candidates) == 0 {
				// Check in all repos, not just candidates
				for key, val := range grouped {
					if key == *singleRepo || strings.HasSuffix(key, "/"+*singleRepo) {
						candidates[key] = val
					}
				}
			}
		}

		if *listOnly {
			fmt.Fprintf(os.Stderr, "\nCandidate repos:\n")
			for repo, repoImages := range candidates {
				fmt.Fprintf(os.Stderr, "  %s (%d images):\n", repo, len(repoImages.Images))
				for _, img := range repoImages.Images {
					payloadMark := ""
					if img.ForPayload {
						payloadMark = " [PAYLOAD]"
					}
					fmt.Fprintf(os.Stderr, "    - %s -> %s%s\n", img.Dockerfile, img.Name, payloadMark)
				}
			}
			continue
		}

		// Step 3: Analyze each candidate repo
		for repo, repoImages := range candidates {
			fmt.Fprintf(os.Stderr, "\nAnalyzing %s...\n", repo)

			// Determine branch to clone
			targetBranch := ""
			if len(repoImages.Branches) > 0 {
				targetBranch = repoImages.Branches[0]
			} else {
				// Extract from branch name
				targetBranch = strings.Replace(branch, "openshift-", "release-", 1)
			}

			// Clone source repo
			var repoPath string
			if !*skipClone {
				repoPath, err = CloneSourceRepo(*workDir, repo, targetBranch)
				if err != nil {
					fmt.Fprintf(os.Stderr, "  Warning: failed to clone: %v\n", err)
					continue
				}
			} else {
				safeName := strings.ReplaceAll(repo, "/", "_")
				repoPath = filepath.Join(*workDir, "repos", safeName, targetBranch)
				if _, err := os.Stat(repoPath); os.IsNotExist(err) {
					fmt.Fprintf(os.Stderr, "  Warning: repo not found at %s\n", repoPath)
					continue
				}
			}

			// Analyze repo structure
			repoAnalysis, err := AnalyzeRepo(repoPath, repo, targetBranch)
			if err != nil {
				fmt.Fprintf(os.Stderr, "  Warning: failed to analyze repo: %v\n", err)
				continue
			}

			if *verbose {
				fmt.Fprintf(os.Stderr, "  Go modules: %v\n", repoAnalysis.GoModules)
				fmt.Fprintf(os.Stderr, "  Main packages: %v\n", repoAnalysis.MainPackages)
			}

			// Analyze Dockerfiles and detect mismatches
			result, err := AnalyzeForMismatches(repoPath, repoImages.Images, repoAnalysis)
			if err != nil {
				fmt.Fprintf(os.Stderr, "  Warning: failed to analyze mismatches: %v\n", err)
				continue
			}

			result.Branch = branch

			if result.MismatchDetected {
				fmt.Fprintf(os.Stderr, "  ⚠️  MISMATCH DETECTED: %d images build subset of code\n", len(result.Mismatches))
				for _, m := range result.Mismatches {
					fmt.Fprintf(os.Stderr, "    - %s: builds %v, GVS would also scan %v\n",
						m.Dockerfile, m.BuildScope, m.ExtraScan)
					if m.VendorBuilt && *detectVendor {
						fmt.Fprintf(os.Stderr, "      📦 VENDOR-BUILT: %v\n", m.VendorPackages)
					}
				}
			} else {
				fmt.Fprintf(os.Stderr, "  ✓ No mismatch detected\n")
			}

			// Check for vendor-built images even without mismatches
			if *detectVendor {
				for _, img := range result.Images {
					if img.VendorBuilt && *verbose {
						fmt.Fprintf(os.Stderr, "  📦 Vendor-built: %s (from %v)\n", img.Path, img.VendorPackages)
					}
				}
			}

			allResults = append(allResults, *result)
		}
	}

	if *listOnly {
		return
	}

	// Collect all image configs for vendor detection
	var allImageConfigs []ImageConfig
	for _, branch := range branchList {
		if err := CheckoutBranch(ocpBuildDataPath, branch); err != nil {
			continue
		}
		configs, err := ParseOCPBuildData(ocpBuildDataPath, branch)
		if err != nil {
			continue
		}
		allImageConfigs = append(allImageConfigs, configs...)
	}

	// Generate report
	report := FullReport{
		TotalImages:    0,
		CandidateRepos: 0,
		AnalyzedRepos:  len(allResults),
		MismatchCount:  0,
		Results:        allResults,
	}

	for _, r := range allResults {
		report.TotalImages += len(r.Images)
		if r.MismatchDetected {
			report.MismatchCount += len(r.Mismatches)
		}
	}

	// Detect vendor builds if enabled
	if *detectVendor {
		report.VendorBuiltCount = CountVendorBuilds(allResults)
		report.VendorBuilds = DetectVendorBuilds(allResults, allImageConfigs)
	}

	// Summary
	fmt.Fprintf(os.Stderr, "\n=== Summary ===\n")
	fmt.Fprintf(os.Stderr, "Analyzed repos: %d\n", report.AnalyzedRepos)
	fmt.Fprintf(os.Stderr, "Total images: %d\n", report.TotalImages)
	fmt.Fprintf(os.Stderr, "Mismatches found: %d\n", report.MismatchCount)
	if *detectVendor {
		fmt.Fprintf(os.Stderr, "Vendor-built images: %d\n", report.VendorBuiltCount)
	}

	// Output JSON
	jsonOutput, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error marshaling JSON: %v\n", err)
		os.Exit(1)
	}

	if *output != "" {
		if err := os.WriteFile(*output, jsonOutput, 0644); err != nil {
			fmt.Fprintf(os.Stderr, "Error writing output file: %v\n", err)
			os.Exit(1)
		}
		fmt.Fprintf(os.Stderr, "Report written to %s\n", *output)
	} else {
		fmt.Println(string(jsonOutput))
	}
}
