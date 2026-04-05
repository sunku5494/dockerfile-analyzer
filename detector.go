package main

import (
	"fmt"
	"path/filepath"
	"strings"
)

// DetectMismatches compares Dockerfile build scopes with GVS entry points
func DetectMismatches(dockerfiles []DockerfileAnalysis, repoAnalysis *RepoAnalysis) []ImageMismatch {
	var mismatches []ImageMismatch

	for _, df := range dockerfiles {
		mismatch := checkMismatch(df, repoAnalysis)
		if mismatch != nil {
			mismatches = append(mismatches, *mismatch)
		}
	}

	return mismatches
}

func checkMismatch(df DockerfileAnalysis, repo *RepoAnalysis) *ImageMismatch {
	// If no build scope detected, skip (can't determine mismatch)
	if len(df.BuildScope) == 0 && !df.VendorBuilt {
		return nil
	}

	// Get what GVS would scan
	gvsWouldScan := repo.MainPackages

	// Find main packages that are NOT in the Dockerfile's build scope
	var extraScan []string

	for _, mainPkg := range gvsWouldScan {
		inScope := false
		for _, scope := range df.BuildScope {
			if isInScope(mainPkg, scope) {
				inScope = true
				break
			}
		}
		if !inScope {
			extraScan = append(extraScan, mainPkg)
		}
	}

	// If there are packages GVS would scan that aren't in Dockerfile scope,
	// or if vendor-built images are detected
	if len(extraScan) > 0 || df.VendorBuilt {
		return &ImageMismatch{
			Dockerfile:     df.Path,
			BuildScope:     df.BuildScope,
			GVSWouldScan:   gvsWouldScan,
			ExtraScan:      extraScan,
			MismatchReason: buildMismatchReason(df, extraScan),
			VendorBuilt:    df.VendorBuilt,
			VendorPaths:    df.VendorPaths,
			VendorPackages: df.VendorPackages,
		}
	}

	return nil
}

// isInScope checks if a main package path is within the build scope
func isInScope(mainPkg, scope string) bool {
	// Normalize paths
	mainPkg = filepath.Clean(mainPkg)
	scope = filepath.Clean(scope)

	// Handle root scope
	if scope == "." || scope == "" {
		return true
	}

	// Check if mainPkg starts with scope
	if strings.HasPrefix(mainPkg, scope+"/") || mainPkg == scope {
		return true
	}

	// Check if scope is a parent directory
	if strings.HasPrefix(mainPkg, scope) {
		return true
	}

	return false
}

func buildMismatchReason(df DockerfileAnalysis, extraScan []string) string {
	var reasons []string

	if len(df.BuildCommands) > 0 {
		reasons = append(reasons, "Dockerfile builds only: "+strings.Join(df.BuildCommands, ", "))
	}

	if len(extraScan) > 0 {
		if len(extraScan) <= 3 {
			reasons = append(reasons, "GVS would also scan: "+strings.Join(extraScan, ", "))
		} else {
			reasons = append(reasons, fmt.Sprintf("GVS would also scan %d additional main packages", len(extraScan)))
		}
	}

	if df.VendorBuilt && len(df.VendorPackages) > 0 {
		reasons = append(reasons, "Builds from vendor: "+strings.Join(df.VendorPackages, ", "))
	}

	return strings.Join(reasons, "; ")
}

// DetectVendorBuilds identifies images that are built from vendor dependencies
func DetectVendorBuilds(results []AnalysisResult, images []ImageConfig) []VendorBuildInfo {
	var vendorBuilds []VendorBuildInfo

	imageMap := make(map[string]ImageConfig)
	for _, img := range images {
		imageMap[img.Dockerfile] = img
	}

	for _, result := range results {
		for _, df := range result.Images {
			if !df.VendorBuilt {
				continue
			}

			img, ok := imageMap[df.Path]
			forPayload := false
			imageName := ""
			if ok {
				forPayload = img.ForPayload
				imageName = img.Name
			}

			// Get primary upstream package
			upstreamPkg := ""
			if len(df.VendorPackages) > 0 {
				upstreamPkg = df.VendorPackages[0]
			}

			// Get make target if available
			makeTarget := ""
			if len(df.MakeTargets) > 0 {
				makeTarget = df.MakeTargets[0]
			}

			vendorBuilds = append(vendorBuilds, VendorBuildInfo{
				ImageName:       imageName,
				Repo:            result.Repo,
				Branch:          result.Branch,
				Dockerfile:      df.Path,
				MakeTarget:      makeTarget,
				VendorPaths:     df.VendorPaths,
				UpstreamPackage: upstreamPkg,
				ForPayload:      forPayload,
			})
		}
	}

	return vendorBuilds
}

// CountVendorBuilds counts the number of vendor-built images in results
func CountVendorBuilds(results []AnalysisResult) int {
	count := 0
	for _, result := range results {
		for _, df := range result.Images {
			if df.VendorBuilt {
				count++
			}
		}
	}
	return count
}

// AnalyzeForMismatches performs full analysis on a repository
func AnalyzeForMismatches(repoPath string, images []ImageConfig, repoAnalysis *RepoAnalysis) (*AnalysisResult, error) {
	result := &AnalysisResult{
		Repo:             repoAnalysis.Repo,
		Branch:           repoAnalysis.Branch,
		Images:           []DockerfileAnalysis{},
		GVSScope:         *repoAnalysis,
		MismatchDetected: false,
		Mismatches:       []ImageMismatch{},
	}

	// Analyze each Dockerfile
	for _, img := range images {
		dfAnalysis, err := AnalyzeDockerfile(repoPath, img.Dockerfile)
		if err != nil {
			continue // Skip Dockerfiles we can't analyze
		}
		dfAnalysis.Path = img.Dockerfile
		result.Images = append(result.Images, *dfAnalysis)
	}

	// Detect mismatches
	result.Mismatches = DetectMismatches(result.Images, repoAnalysis)
	result.MismatchDetected = len(result.Mismatches) > 0

	// Add image names to mismatches
	for i := range result.Mismatches {
		for _, img := range images {
			if img.Dockerfile == result.Mismatches[i].Dockerfile {
				result.Mismatches[i].ImageName = img.Name
				break
			}
		}
	}

	return result, nil
}

// ClassifyBuildScope categorizes the build scope type
func ClassifyBuildScope(df DockerfileAnalysis) string {
	if len(df.BuildScope) == 0 {
		if len(df.BuildCommands) > 0 {
			// Has commands but no detected scope - likely full repo
			for _, cmd := range df.BuildCommands {
				if strings.Contains(cmd, "hack/") {
					return "script-based"
				}
			}
			return "full-repo"
		}
		return "unknown"
	}

	if len(df.BuildScope) == 1 {
		scope := df.BuildScope[0]
		if scope == "." || scope == "" {
			return "full-repo"
		}
		return "subdirectory"
	}

	return "multiple-targets"
}

// SummarizeAnalysis creates a summary of the analysis results
func SummarizeAnalysis(results []AnalysisResult) map[string]int {
	summary := map[string]int{
		"total_repos":      len(results),
		"with_mismatch":    0,
		"subdirectory":     0,
		"full_repo":        0,
		"script_based":     0,
		"total_images":     0,
		"total_mismatches": 0,
	}

	for _, result := range results {
		if result.MismatchDetected {
			summary["with_mismatch"]++
			summary["total_mismatches"] += len(result.Mismatches)
		}

		for _, df := range result.Images {
			summary["total_images"]++
			classification := ClassifyBuildScope(df)
			summary[classification]++
		}
	}

	return summary
}
