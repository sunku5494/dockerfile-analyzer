package main

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	// Patterns to detect build commands
	makePattern       = regexp.MustCompile(`make\s+(-C\s+(\S+)|(\S+))`)
	goBuildPattern    = regexp.MustCompile(`go\s+build\s+.*?([./]\S+)`)
	cdBuildPattern    = regexp.MustCompile(`cd\s+(\S+)\s*[;&]+\s*(go\s+build|make)`)
	hackScriptPattern = regexp.MustCompile(`(\./)?hack/[^\s;]+\.sh`)
	copyFromPattern   = regexp.MustCompile(`COPY\s+--from=(\S+)\s+(\S+)\s+(\S+)`)
	fromPattern       = regexp.MustCompile(`^FROM\s+\S+\s+AS\s+(\S+)`)
	copyPattern       = regexp.MustCompile(`^COPY\s+(\S+)\s+(\S+)`)
)

// AnalyzeDockerfile parses a Dockerfile and extracts build information
func AnalyzeDockerfile(repoPath, dockerfilePath string) (*DockerfileAnalysis, error) {
	fullPath := filepath.Join(repoPath, dockerfilePath)

	file, err := os.Open(fullPath)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	analysis := &DockerfileAnalysis{
		Path:             dockerfilePath,
		BuildCommands:    []string{},
		BuildScope:       []string{},
		MakeTargets:      []string{},
		CopyPaths:        []string{},
		FromStages:       []string{},
		VendorPaths:      []string{},
		VendorPackages:   []string{},
		AllPackages:      []string{},
		LocalPackages:    []string{},
		ExternalPackages: []string{},
		ScriptsAnalyzed:  []string{},
	}

	scanner := bufio.NewScanner(file)
	var currentLine strings.Builder
	var hackScripts []string
	var allScripts []string
	hasMake := false
	hasGoBuild := false
	hasScript := false

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())

		// Skip empty lines and comments
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		// Handle line continuation
		if strings.HasSuffix(line, "\\") {
			currentLine.WriteString(strings.TrimSuffix(line, "\\"))
			currentLine.WriteString(" ")
			continue
		}

		if currentLine.Len() > 0 {
			currentLine.WriteString(line)
			line = currentLine.String()
			currentLine.Reset()
		}

		// Parse FROM statements (detect multi-stage)
		if matches := fromPattern.FindStringSubmatch(line); len(matches) > 1 {
			analysis.FromStages = append(analysis.FromStages, matches[1])
			analysis.IsMultiStage = true
		}

		// Parse COPY --from statements
		if matches := copyFromPattern.FindStringSubmatch(line); len(matches) > 3 {
			analysis.CopyPaths = append(analysis.CopyPaths, matches[2])
		}

		// Parse COPY statements (without --from)
		if matches := copyPattern.FindStringSubmatch(line); len(matches) > 2 {
			if !strings.HasPrefix(line, "COPY --from") {
				analysis.CopyPaths = append(analysis.CopyPaths, matches[1])
			}
		}

		// Parse RUN commands for build operations
		if strings.HasPrefix(line, "RUN ") {
			runContent := strings.TrimPrefix(line, "RUN ")
			parseBuildCommands(runContent, analysis)

			// Detect build method
			if strings.Contains(runContent, "make ") {
				hasMake = true
			}
			if strings.Contains(runContent, "go build") || strings.Contains(runContent, "go install") {
				hasGoBuild = true
			}

			// Collect hack scripts for vendor analysis
			if matches := hackScriptPattern.FindAllString(runContent, -1); len(matches) > 0 {
				hackScripts = append(hackScripts, matches...)
				hasScript = true
			}

			// Collect all script calls (not just hack scripts)
			scriptMatches := extractScriptCalls(runContent)
			allScripts = append(allScripts, scriptMatches...)

			// Check for direct vendor paths in go build commands
			checkVendorInBuildCommand(runContent, analysis)

			// Extract all package paths from go build commands
			extractAllPackagesFromRun(runContent, analysis)
		}
	}

	// Deduplicate and finalize
	analysis.BuildScope = deduplicateStrings(analysis.BuildScope)
	analysis.BuildCommands = deduplicateStrings(analysis.BuildCommands)
	analysis.MakeTargets = deduplicateStrings(analysis.MakeTargets)

	// Determine build method
	analysis.BuildMethod = determineBuildMethod(hasMake, hasGoBuild, hasScript)

	// Use enhanced Makefile parser for comprehensive package extraction
	if len(analysis.MakeTargets) > 0 {
		buildPkgs, err := ExtractAllPackages(repoPath, analysis.MakeTargets)
		if err == nil && buildPkgs != nil {
			analysis.VendorPaths = append(analysis.VendorPaths, buildPkgs.VendorPaths...)
			analysis.LocalPackages = append(analysis.LocalPackages, buildPkgs.LocalPaths...)
			analysis.AllPackages = append(analysis.AllPackages, buildPkgs.GoBuildPaths...)
			allScripts = append(allScripts, buildPkgs.ScriptCalls...)
		}

		// Also get vendor packages using existing method
		vendorPaths, vendorPackages := AnalyzeMakefileForVendor(repoPath, analysis.MakeTargets)
		analysis.VendorPaths = append(analysis.VendorPaths, vendorPaths...)
		analysis.VendorPackages = append(analysis.VendorPackages, vendorPackages...)

		// Trace scripts called from Makefile
		makefileScripts := TraceScriptFromMakefile(repoPath, analysis.MakeTargets)
		allScripts = append(allScripts, makefileScripts...)
	}

	// Analyze all collected scripts using enhanced parser
	allScripts = append(allScripts, hackScripts...)
	allScripts = deduplicateStrings(allScripts)

	for _, script := range allScripts {
		scriptAnalysis, err := ParseShellScript(repoPath, script)
		if err != nil || scriptAnalysis == nil {
			// Fall back to basic vendor tracing
			vendorPaths, vendorPackages := TraceHackScriptForVendor(repoPath, script)
			analysis.VendorPaths = append(analysis.VendorPaths, vendorPaths...)
			analysis.VendorPackages = append(analysis.VendorPackages, vendorPackages...)
			continue
		}

		analysis.ScriptsAnalyzed = append(analysis.ScriptsAnalyzed, script)
		analysis.VendorPaths = append(analysis.VendorPaths, scriptAnalysis.VendorPackages...)
		analysis.LocalPackages = append(analysis.LocalPackages, scriptAnalysis.LocalPackages...)
		analysis.AllPackages = append(analysis.AllPackages, scriptAnalysis.Packages...)

		// Extract upstream packages from vendor paths
		for _, vp := range scriptAnalysis.VendorPackages {
			pkg := ExtractUpstreamPackage(vp)
			analysis.VendorPackages = append(analysis.VendorPackages, pkg)
		}

		// Add any sub-scripts found
		allScripts = append(allScripts, scriptAnalysis.SubScripts...)
	}

	// Deduplicate all package information
	analysis.VendorPaths = deduplicateStrings(analysis.VendorPaths)
	analysis.VendorPackages = deduplicateStrings(analysis.VendorPackages)
	analysis.LocalPackages = deduplicateStrings(analysis.LocalPackages)
	analysis.AllPackages = deduplicateStrings(analysis.AllPackages)
	analysis.ScriptsAnalyzed = deduplicateStrings(analysis.ScriptsAnalyzed)

	// Categorize external packages (non-vendor, non-local)
	analysis.ExternalPackages = categorizeExternalPackages(analysis.AllPackages, analysis.VendorPaths, analysis.LocalPackages)

	// Set VendorBuilt flag if vendor paths were detected
	analysis.VendorBuilt = len(analysis.VendorPaths) > 0

	// Set VendorOnly flag if built purely from vendor dependencies (no local source)
	hasVendor := len(analysis.VendorPaths) > 0 || len(analysis.VendorPackages) > 0
	hasLocal := len(analysis.LocalPackages) > 0
	analysis.VendorOnly = hasVendor && !hasLocal

	return analysis, scanner.Err()
}

// extractScriptCalls finds all script calls in a RUN command
func extractScriptCalls(content string) []string {
	var scripts []string
	scriptPattern := regexp.MustCompile(`(?:bash\s+|sh\s+|\./)([^\s;|&"']+\.sh)`)

	if matches := scriptPattern.FindAllStringSubmatch(content, -1); len(matches) > 0 {
		for _, match := range matches {
			scripts = append(scripts, match[1])
		}
	}

	return scripts
}

// extractAllPackagesFromRun extracts all package paths from a RUN command
func extractAllPackagesFromRun(content string, analysis *DockerfileAnalysis) {
	// Extract go build paths
	if strings.Contains(content, "go build") || strings.Contains(content, "go install") {
		paths := ExtractGoBuildPaths(content)
		for _, path := range paths {
			path = strings.Trim(path, "\"'")
			analysis.AllPackages = append(analysis.AllPackages, path)

			if IsVendorPath(path) {
				analysis.VendorPaths = append(analysis.VendorPaths, path)
			} else if IsLocalPath(path) {
				analysis.LocalPackages = append(analysis.LocalPackages, path)
			}
		}
	}

	// Look for direct local package references
	localPattern := regexp.MustCompile(`\./(cmd|pkg|internal|api)/[^\s;|&"']+`)
	if matches := localPattern.FindAllString(content, -1); len(matches) > 0 {
		for _, match := range matches {
			match = strings.Trim(match, "\"'")
			analysis.LocalPackages = append(analysis.LocalPackages, match)
			analysis.AllPackages = append(analysis.AllPackages, match)
		}
	}
}

// determineBuildMethod returns a string describing the build method used
func determineBuildMethod(hasMake, hasGoBuild, hasScript bool) string {
	methods := []string{}

	if hasMake {
		methods = append(methods, "make")
	}
	if hasGoBuild {
		methods = append(methods, "go build")
	}
	if hasScript {
		methods = append(methods, "script")
	}

	if len(methods) == 0 {
		return "unknown"
	}

	return strings.Join(methods, "+")
}

// categorizeExternalPackages identifies packages that are not vendor or local
func categorizeExternalPackages(allPkgs, vendorPkgs, localPkgs []string) []string {
	vendorSet := make(map[string]bool)
	localSet := make(map[string]bool)

	for _, p := range vendorPkgs {
		vendorSet[p] = true
		vendorSet[strings.TrimPrefix(p, "./")] = true
	}
	for _, p := range localPkgs {
		localSet[p] = true
		localSet[strings.TrimPrefix(p, "./")] = true
	}

	var external []string
	for _, pkg := range allPkgs {
		cleanPkg := strings.TrimPrefix(pkg, "./")

		// Skip if it's a vendor or local path
		if vendorSet[pkg] || vendorSet[cleanPkg] {
			continue
		}
		if localSet[pkg] || localSet[cleanPkg] {
			continue
		}
		if IsVendorPath(pkg) || IsLocalPath(pkg) {
			continue
		}

		// Skip ./... patterns
		if pkg == "./..." || pkg == "..." {
			continue
		}

		external = append(external, pkg)
	}

	return deduplicateStrings(external)
}

// checkVendorInBuildCommand checks for vendor paths in go build commands
func checkVendorInBuildCommand(content string, analysis *DockerfileAnalysis) {
	// Check for direct vendor paths in go build commands
	if strings.Contains(content, "go build") || strings.Contains(content, "go install") {
		paths := ExtractGoBuildPaths(content)
		for _, path := range paths {
			if IsVendorPath(path) {
				analysis.VendorPaths = append(analysis.VendorPaths, path)
				pkg := ExtractUpstreamPackage(path)
				analysis.VendorPackages = append(analysis.VendorPackages, pkg)
			}
		}
	}
}

func parseBuildCommands(content string, analysis *DockerfileAnalysis) {
	// Detect make -C <dir>
	if matches := makePattern.FindAllStringSubmatch(content, -1); len(matches) > 0 {
		for _, match := range matches {
			if match[2] != "" { // make -C <dir>
				analysis.BuildCommands = append(analysis.BuildCommands, "make -C "+match[2])
				analysis.BuildScope = append(analysis.BuildScope, match[2])
			} else if match[3] != "" { // make <target>
				analysis.MakeTargets = append(analysis.MakeTargets, match[3])
				analysis.BuildCommands = append(analysis.BuildCommands, "make "+match[3])
			}
		}
	}

	// Detect go build
	if matches := goBuildPattern.FindAllStringSubmatch(content, -1); len(matches) > 0 {
		for _, match := range matches {
			if match[1] != "" {
				path := cleanBuildPath(match[1])
				analysis.BuildCommands = append(analysis.BuildCommands, "go build "+path)
				if path != "." && path != "./" {
					analysis.BuildScope = append(analysis.BuildScope, path)
				}
			}
		}
	}

	// Detect cd <dir> && (go build|make)
	if matches := cdBuildPattern.FindAllStringSubmatch(content, -1); len(matches) > 0 {
		for _, match := range matches {
			if match[1] != "" {
				dir := cleanBuildPath(match[1])
				analysis.BuildScope = append(analysis.BuildScope, dir)
				analysis.BuildCommands = append(analysis.BuildCommands, "cd "+dir+" && "+match[2])
			}
		}
	}

	// Detect hack scripts
	if matches := hackScriptPattern.FindAllString(content, -1); len(matches) > 0 {
		for _, match := range matches {
			analysis.BuildCommands = append(analysis.BuildCommands, match)
		}
	}
}

func cleanBuildPath(path string) string {
	path = strings.Trim(path, "\"'")
	path = strings.TrimPrefix(path, "./")
	path = strings.TrimSuffix(path, "/")
	return path
}

func deduplicateStrings(input []string) []string {
	seen := make(map[string]bool)
	result := []string{}

	for _, s := range input {
		if !seen[s] {
			seen[s] = true
			result = append(result, s)
		}
	}

	return result
}

// TraceHackScript attempts to parse a hack script for build commands
func TraceHackScript(repoPath, scriptPath string) ([]string, error) {
	fullPath := filepath.Join(repoPath, scriptPath)

	file, err := os.Open(fullPath)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	var buildCommands []string
	scanner := bufio.NewScanner(file)

	for scanner.Scan() {
		line := scanner.Text()

		// Look for go build commands
		if matches := goBuildPattern.FindAllStringSubmatch(line, -1); len(matches) > 0 {
			for _, match := range matches {
				if match[1] != "" {
					buildCommands = append(buildCommands, "go build "+cleanBuildPath(match[1]))
				}
			}
		}

		// Look for make commands
		if matches := makePattern.FindAllStringSubmatch(line, -1); len(matches) > 0 {
			for _, match := range matches {
				if match[2] != "" {
					buildCommands = append(buildCommands, "make -C "+match[2])
				} else if match[3] != "" {
					buildCommands = append(buildCommands, "make "+match[3])
				}
			}
		}
	}

	return buildCommands, scanner.Err()
}
