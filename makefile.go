package main

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	// Makefile patterns
	targetPattern      = regexp.MustCompile(`^([a-zA-Z0-9_-]+)\s*:`)
	variablePattern    = regexp.MustCompile(`^([A-Z_][A-Z0-9_]*)\s*[:?]?=\s*(.*)`)
	variableRefPattern = regexp.MustCompile(`\$\(([A-Z_][A-Z0-9_]*)\)|\$\{([A-Z_][A-Z0-9_]*)\}`)
	goBuildMakePattern = regexp.MustCompile(`go\s+build\s+(?:-[a-z]+\s+\S+\s+)*(?:-o\s+\S+\s+)?(.+)`)
	vendorPathPattern  = regexp.MustCompile(`vendor/([^/\s]+/[^/\s]+)`)
	includePattern     = regexp.MustCompile(`^(?:-)?include\s+(.+)`)
	shellCmdPattern    = regexp.MustCompile(`\$\(shell\s+([^)]+)\)`)
	wildcardPattern    = regexp.MustCompile(`\$\(wildcard\s+([^)]+)\)`)
	scriptCallPattern  = regexp.MustCompile(`(?:\./|bash\s+|sh\s+)?([^\s;|&]+\.sh)`)
	goListPattern      = regexp.MustCompile(`go\s+list\s+([^\s|&;]+)`)
	localPkgPattern    = regexp.MustCompile(`\./(cmd|pkg|internal|api)/[^\s;|&"']+`)
)

// MakefileAnalysis contains parsed Makefile information
type MakefileAnalysis struct {
	Variables    map[string]string
	Targets      map[string][]string
	GoBuildPaths []string
	VendorPaths  []string
}

// BuildPackages holds all extracted packages from a build system
type BuildPackages struct {
	GoBuildPaths []string
	VendorPaths  []string
	LocalPaths   []string
	ScriptCalls  []string
}

// DeepMakefileAnalysis extends MakefileAnalysis with comprehensive package tracking
type DeepMakefileAnalysis struct {
	*MakefileAnalysis
	IncludedFiles []string
	AllPackages   *BuildPackages
	RepoPath      string
}

// ParseMakefile reads and parses a Makefile
func ParseMakefile(repoPath string) (*MakefileAnalysis, error) {
	makefilePath := filepath.Join(repoPath, "Makefile")

	// Try Makefile first, then makefile
	if _, err := os.Stat(makefilePath); os.IsNotExist(err) {
		makefilePath = filepath.Join(repoPath, "makefile")
		if _, err := os.Stat(makefilePath); os.IsNotExist(err) {
			return nil, err
		}
	}

	file, err := os.Open(makefilePath)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	analysis := &MakefileAnalysis{
		Variables:    make(map[string]string),
		Targets:      make(map[string][]string),
		GoBuildPaths: []string{},
		VendorPaths:  []string{},
	}

	scanner := bufio.NewScanner(file)
	var currentTarget string
	var currentCommands []string
	var lineBuffer strings.Builder

	for scanner.Scan() {
		line := scanner.Text()

		// Handle line continuation
		if strings.HasSuffix(line, "\\") {
			lineBuffer.WriteString(strings.TrimSuffix(line, "\\"))
			lineBuffer.WriteString(" ")
			continue
		}

		if lineBuffer.Len() > 0 {
			lineBuffer.WriteString(line)
			line = lineBuffer.String()
			lineBuffer.Reset()
		}

		// Skip empty lines and comments
		trimmedLine := strings.TrimSpace(line)
		if trimmedLine == "" || strings.HasPrefix(trimmedLine, "#") {
			continue
		}

		// Parse variable definitions
		if matches := variablePattern.FindStringSubmatch(trimmedLine); len(matches) > 2 {
			analysis.Variables[matches[1]] = strings.TrimSpace(matches[2])
			continue
		}

		// Parse target definitions
		if matches := targetPattern.FindStringSubmatch(trimmedLine); len(matches) > 1 {
			// Save previous target's commands
			if currentTarget != "" {
				analysis.Targets[currentTarget] = currentCommands
			}
			currentTarget = matches[1]
			currentCommands = []string{}
			continue
		}

		// Parse commands (lines starting with tab)
		if strings.HasPrefix(line, "\t") && currentTarget != "" {
			cmd := strings.TrimPrefix(line, "\t")
			currentCommands = append(currentCommands, cmd)

			// Extract go build paths
			resolvedCmd := ResolveVariables(cmd, analysis.Variables)
			goBuildPaths := ExtractGoBuildPaths(resolvedCmd)
			analysis.GoBuildPaths = append(analysis.GoBuildPaths, goBuildPaths...)

			// Check for vendor paths
			for _, path := range goBuildPaths {
				if IsVendorPath(path) {
					analysis.VendorPaths = append(analysis.VendorPaths, path)
				}
			}
		}
	}

	// Save last target's commands
	if currentTarget != "" {
		analysis.Targets[currentTarget] = currentCommands
	}

	return analysis, scanner.Err()
}

// ParseMakefileDeep performs deep parsing of a Makefile including included files
func ParseMakefileDeep(repoPath string) (*DeepMakefileAnalysis, error) {
	return parseMakefileDeepRecursive(repoPath, "Makefile", make(map[string]bool))
}

// parseMakefileDeepRecursive parses a Makefile and recursively processes included files
func parseMakefileDeepRecursive(repoPath, makefileName string, visited map[string]bool) (*DeepMakefileAnalysis, error) {
	makefilePath := filepath.Join(repoPath, makefileName)

	// Try different Makefile name variants
	if _, err := os.Stat(makefilePath); os.IsNotExist(err) {
		if makefileName == "Makefile" {
			makefilePath = filepath.Join(repoPath, "makefile")
		}
		if _, err := os.Stat(makefilePath); os.IsNotExist(err) {
			return nil, err
		}
	}

	// Prevent infinite loops from circular includes
	absPath, _ := filepath.Abs(makefilePath)
	if visited[absPath] {
		return nil, nil
	}
	visited[absPath] = true

	file, err := os.Open(makefilePath)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	analysis := &DeepMakefileAnalysis{
		MakefileAnalysis: &MakefileAnalysis{
			Variables:    make(map[string]string),
			Targets:      make(map[string][]string),
			GoBuildPaths: []string{},
			VendorPaths:  []string{},
		},
		IncludedFiles: []string{},
		AllPackages: &BuildPackages{
			GoBuildPaths: []string{},
			VendorPaths:  []string{},
			LocalPaths:   []string{},
			ScriptCalls:  []string{},
		},
		RepoPath: repoPath,
	}

	scanner := bufio.NewScanner(file)
	var currentTarget string
	var currentCommands []string
	var lineBuffer strings.Builder

	for scanner.Scan() {
		line := scanner.Text()

		// Handle line continuation
		if strings.HasSuffix(line, "\\") {
			lineBuffer.WriteString(strings.TrimSuffix(line, "\\"))
			lineBuffer.WriteString(" ")
			continue
		}

		if lineBuffer.Len() > 0 {
			lineBuffer.WriteString(line)
			line = lineBuffer.String()
			lineBuffer.Reset()
		}

		trimmedLine := strings.TrimSpace(line)
		if trimmedLine == "" || strings.HasPrefix(trimmedLine, "#") {
			continue
		}

		// Parse include directives
		if matches := includePattern.FindStringSubmatch(trimmedLine); len(matches) > 1 {
			includeFiles := strings.Fields(matches[1])
			for _, incFile := range includeFiles {
				// Resolve variables in include path
				incFile = ResolveVariables(incFile, analysis.Variables)
				incFile = strings.Trim(incFile, "\"'")

				// Handle wildcards in includes
				if strings.Contains(incFile, "*") {
					globMatches, _ := filepath.Glob(filepath.Join(repoPath, incFile))
					for _, match := range globMatches {
						relPath, _ := filepath.Rel(repoPath, match)
						analysis.IncludedFiles = append(analysis.IncludedFiles, relPath)
						// Recursively parse included file
						subAnalysis, err := parseMakefileDeepRecursive(repoPath, relPath, visited)
						if err == nil && subAnalysis != nil {
							mergeDeepAnalysis(analysis, subAnalysis)
						}
					}
				} else {
					analysis.IncludedFiles = append(analysis.IncludedFiles, incFile)
					subAnalysis, err := parseMakefileDeepRecursive(repoPath, incFile, visited)
					if err == nil && subAnalysis != nil {
						mergeDeepAnalysis(analysis, subAnalysis)
					}
				}
			}
			continue
		}

		// Parse variable definitions
		if matches := variablePattern.FindStringSubmatch(trimmedLine); len(matches) > 2 {
			value := strings.TrimSpace(matches[2])
			// Handle complex variable patterns
			value = ResolveComplexVariables(value, analysis.Variables, repoPath)
			analysis.Variables[matches[1]] = value
			continue
		}

		// Parse target definitions
		if matches := targetPattern.FindStringSubmatch(trimmedLine); len(matches) > 1 {
			if currentTarget != "" {
				analysis.Targets[currentTarget] = currentCommands
			}
			currentTarget = matches[1]
			currentCommands = []string{}
			continue
		}

		// Parse commands (lines starting with tab)
		if strings.HasPrefix(line, "\t") && currentTarget != "" {
			cmd := strings.TrimPrefix(line, "\t")
			currentCommands = append(currentCommands, cmd)

			// Extract all packages from the command
			resolvedCmd := ResolveVariables(cmd, analysis.Variables)
			resolvedCmd = ResolveComplexVariables(resolvedCmd, analysis.Variables, repoPath)
			extractAllPackagesFromCommand(resolvedCmd, analysis.AllPackages)
		}
	}

	if currentTarget != "" {
		analysis.Targets[currentTarget] = currentCommands
	}

	// Copy to base analysis
	analysis.GoBuildPaths = analysis.AllPackages.GoBuildPaths
	analysis.VendorPaths = analysis.AllPackages.VendorPaths

	return analysis, scanner.Err()
}

// ResolveComplexVariables handles complex patterns like $(shell ...) and $(wildcard ...)
func ResolveComplexVariables(value string, variables map[string]string, repoPath string) string {
	result := value

	// Handle $(shell ...) - extract any paths from the command
	if matches := shellCmdPattern.FindAllStringSubmatch(result, -1); len(matches) > 0 {
		for _, match := range matches {
			shellCmd := match[1]
			// If it's a go list command, try to resolve it
			if strings.Contains(shellCmd, "go list") {
				if goListMatch := goListPattern.FindStringSubmatch(shellCmd); len(goListMatch) > 1 {
					// Replace $(shell go list ...) with the pattern
					result = strings.Replace(result, match[0], goListMatch[1], 1)
				}
			} else {
				// For other shell commands, just remove the $(shell) wrapper
				result = strings.Replace(result, match[0], "", 1)
			}
		}
	}

	// Handle $(wildcard ...) - try to expand if possible
	if matches := wildcardPattern.FindAllStringSubmatch(result, -1); len(matches) > 0 {
		for _, match := range matches {
			pattern := match[1]
			if repoPath != "" {
				globMatches, err := filepath.Glob(filepath.Join(repoPath, pattern))
				if err == nil && len(globMatches) > 0 {
					var relPaths []string
					for _, m := range globMatches {
						if rel, err := filepath.Rel(repoPath, m); err == nil {
							relPaths = append(relPaths, rel)
						}
					}
					result = strings.Replace(result, match[0], strings.Join(relPaths, " "), 1)
				} else {
					result = strings.Replace(result, match[0], pattern, 1)
				}
			}
		}
	}

	// Standard variable resolution
	result = ResolveVariables(result, variables)

	return result
}

// extractAllPackagesFromCommand extracts all package types from a command
func extractAllPackagesFromCommand(cmd string, pkgs *BuildPackages) {
	// Extract go build paths
	goBuildPaths := ExtractGoBuildPaths(cmd)
	for _, path := range goBuildPaths {
		path = strings.Trim(path, "\"'")
		if IsVendorPath(path) {
			pkgs.VendorPaths = append(pkgs.VendorPaths, path)
		} else if IsLocalPath(path) {
			pkgs.LocalPaths = append(pkgs.LocalPaths, path)
		}
		pkgs.GoBuildPaths = append(pkgs.GoBuildPaths, path)
	}

	// Extract local package paths from commands
	if matches := localPkgPattern.FindAllString(cmd, -1); len(matches) > 0 {
		for _, match := range matches {
			match = strings.Trim(match, "\"'")
			pkgs.LocalPaths = append(pkgs.LocalPaths, match)
			if !containsString(pkgs.GoBuildPaths, match) {
				pkgs.GoBuildPaths = append(pkgs.GoBuildPaths, match)
			}
		}
	}

	// Extract script calls
	if matches := scriptCallPattern.FindAllStringSubmatch(cmd, -1); len(matches) > 0 {
		for _, match := range matches {
			script := match[1]
			if strings.HasSuffix(script, ".sh") && !containsString(pkgs.ScriptCalls, script) {
				pkgs.ScriptCalls = append(pkgs.ScriptCalls, script)
			}
		}
	}
}

// IsLocalPath checks if a path is a local package path
func IsLocalPath(path string) bool {
	path = strings.TrimPrefix(path, "./")
	return strings.HasPrefix(path, "cmd/") ||
		strings.HasPrefix(path, "pkg/") ||
		strings.HasPrefix(path, "internal/") ||
		strings.HasPrefix(path, "api/") ||
		path == "./..." ||
		path == "..."
}

// mergeDeepAnalysis merges a child analysis into a parent
func mergeDeepAnalysis(parent, child *DeepMakefileAnalysis) {
	// Merge variables (child can override)
	for k, v := range child.Variables {
		if _, exists := parent.Variables[k]; !exists {
			parent.Variables[k] = v
		}
	}

	// Merge targets
	for k, v := range child.Targets {
		if _, exists := parent.Targets[k]; !exists {
			parent.Targets[k] = v
		}
	}

	// Merge packages
	parent.AllPackages.GoBuildPaths = append(parent.AllPackages.GoBuildPaths, child.AllPackages.GoBuildPaths...)
	parent.AllPackages.VendorPaths = append(parent.AllPackages.VendorPaths, child.AllPackages.VendorPaths...)
	parent.AllPackages.LocalPaths = append(parent.AllPackages.LocalPaths, child.AllPackages.LocalPaths...)
	parent.AllPackages.ScriptCalls = append(parent.AllPackages.ScriptCalls, child.AllPackages.ScriptCalls...)
}

// ExtractAllPackages analyzes a repository and extracts all build packages
func ExtractAllPackages(repoPath string, makeTargets []string) (*BuildPackages, error) {
	deepAnalysis, err := ParseMakefileDeep(repoPath)
	if err != nil {
		// If no Makefile, return empty packages
		return &BuildPackages{
			GoBuildPaths: []string{},
			VendorPaths:  []string{},
			LocalPaths:   []string{},
			ScriptCalls:  []string{},
		}, nil
	}

	result := &BuildPackages{
		GoBuildPaths: []string{},
		VendorPaths:  []string{},
		LocalPaths:   []string{},
		ScriptCalls:  []string{},
	}

	// If specific targets are requested, analyze those
	if len(makeTargets) > 0 {
		for _, target := range makeTargets {
			if commands, ok := deepAnalysis.Targets[target]; ok {
				for _, cmd := range commands {
					resolvedCmd := ResolveVariables(cmd, deepAnalysis.Variables)
					resolvedCmd = ResolveComplexVariables(resolvedCmd, deepAnalysis.Variables, repoPath)
					extractAllPackagesFromCommand(resolvedCmd, result)
				}
			}
		}
	}

	// Also include all packages found during deep parsing
	result.GoBuildPaths = append(result.GoBuildPaths, deepAnalysis.AllPackages.GoBuildPaths...)
	result.VendorPaths = append(result.VendorPaths, deepAnalysis.AllPackages.VendorPaths...)
	result.LocalPaths = append(result.LocalPaths, deepAnalysis.AllPackages.LocalPaths...)
	result.ScriptCalls = append(result.ScriptCalls, deepAnalysis.AllPackages.ScriptCalls...)

	// Deduplicate
	result.GoBuildPaths = deduplicateStrings(result.GoBuildPaths)
	result.VendorPaths = deduplicateStrings(result.VendorPaths)
	result.LocalPaths = deduplicateStrings(result.LocalPaths)
	result.ScriptCalls = deduplicateStrings(result.ScriptCalls)

	return result, nil
}

// TraceScriptFromMakefile traces scripts called from Makefile targets
func TraceScriptFromMakefile(repoPath string, makeTargets []string) []string {
	deepAnalysis, err := ParseMakefileDeep(repoPath)
	if err != nil {
		return nil
	}

	var scripts []string
	seenScripts := make(map[string]bool)

	// Check specific targets
	for _, target := range makeTargets {
		if commands, ok := deepAnalysis.Targets[target]; ok {
			for _, cmd := range commands {
				resolvedCmd := ResolveVariables(cmd, deepAnalysis.Variables)
				if matches := scriptCallPattern.FindAllStringSubmatch(resolvedCmd, -1); len(matches) > 0 {
					for _, match := range matches {
						script := match[1]
						if strings.HasSuffix(script, ".sh") && !seenScripts[script] {
							seenScripts[script] = true
							scripts = append(scripts, script)
						}
					}
				}
			}
		}
	}

	// Also include scripts found in deep analysis
	for _, script := range deepAnalysis.AllPackages.ScriptCalls {
		if !seenScripts[script] {
			seenScripts[script] = true
			scripts = append(scripts, script)
		}
	}

	return scripts
}

// containsString checks if a slice contains a string
func containsString(slice []string, s string) bool {
	for _, item := range slice {
		if item == s {
			return true
		}
	}
	return false
}

// FindTarget locates a specific target in the Makefile and returns its commands
func FindTarget(analysis *MakefileAnalysis, targetName string) []string {
	if commands, ok := analysis.Targets[targetName]; ok {
		return commands
	}
	return nil
}

// ExtractGoBuildPaths extracts Go build paths from a command string
func ExtractGoBuildPaths(cmd string) []string {
	var paths []string

	// Check for go build commands
	if !strings.Contains(cmd, "go build") && !strings.Contains(cmd, "go install") {
		return paths
	}

	// Extract paths from go build command
	if matches := goBuildMakePattern.FindAllStringSubmatch(cmd, -1); len(matches) > 0 {
		for _, match := range matches {
			if len(match) > 1 {
				// Split by spaces to get individual paths
				parts := strings.Fields(match[1])
				for _, part := range parts {
					// Clean up the path
					part = strings.Trim(part, "\"'")
					if part != "" && !strings.HasPrefix(part, "-") {
						paths = append(paths, part)
					}
				}
			}
		}
	}

	// Also look for direct vendor paths in the command
	if vendorMatches := vendorPathPattern.FindAllStringSubmatch(cmd, -1); len(vendorMatches) > 0 {
		for _, match := range vendorMatches {
			if len(match) > 0 {
				paths = append(paths, match[0])
			}
		}
	}

	return paths
}

// ResolveVariables replaces variable references with their values
func ResolveVariables(cmd string, variables map[string]string) string {
	result := cmd

	// Replace $(VAR) and ${VAR} patterns
	for {
		matches := variableRefPattern.FindStringSubmatch(result)
		if len(matches) == 0 {
			break
		}

		varName := matches[1]
		if varName == "" {
			varName = matches[2]
		}

		if value, ok := variables[varName]; ok {
			// Replace all occurrences of this variable
			result = variableRefPattern.ReplaceAllStringFunc(result, func(s string) string {
				m := variableRefPattern.FindStringSubmatch(s)
				if len(m) > 0 && (m[1] == varName || m[2] == varName) {
					return value
				}
				return s
			})
		} else {
			// If variable not found, remove it to prevent infinite loop
			result = strings.Replace(result, matches[0], "", 1)
		}
	}

	return result
}

// IsVendorPath checks if a path starts with vendor/
func IsVendorPath(path string) bool {
	path = strings.TrimPrefix(path, "./")
	return strings.HasPrefix(path, "vendor/")
}

// ExtractUpstreamPackage extracts the upstream package name from a vendor path
func ExtractUpstreamPackage(vendorPath string) string {
	vendorPath = strings.TrimPrefix(vendorPath, "./")
	vendorPath = strings.TrimPrefix(vendorPath, "vendor/")

	// Extract the first two path components (e.g., "k8s.io/kubernetes")
	parts := strings.SplitN(vendorPath, "/", 3)
	if len(parts) >= 2 {
		return parts[0] + "/" + parts[1]
	}
	if len(parts) == 1 {
		return parts[0]
	}
	return vendorPath
}

// AnalyzeMakefileForVendor analyzes a Makefile for vendor-built targets
func AnalyzeMakefileForVendor(repoPath string, makeTargets []string) ([]string, []string) {
	analysis, err := ParseMakefile(repoPath)
	if err != nil {
		return nil, nil
	}

	var vendorPaths []string
	var vendorPackages []string
	seenPackages := make(map[string]bool)

	// If specific targets provided, analyze those
	if len(makeTargets) > 0 {
		for _, target := range makeTargets {
			commands := FindTarget(analysis, target)
			for _, cmd := range commands {
				resolvedCmd := ResolveVariables(cmd, analysis.Variables)
				goBuildPaths := ExtractGoBuildPaths(resolvedCmd)
				for _, path := range goBuildPaths {
					if IsVendorPath(path) {
						vendorPaths = append(vendorPaths, path)
						pkg := ExtractUpstreamPackage(path)
						if !seenPackages[pkg] {
							seenPackages[pkg] = true
							vendorPackages = append(vendorPackages, pkg)
						}
					}
				}
			}
		}
	}

	// Also check all vendor paths found in the Makefile
	for _, path := range analysis.VendorPaths {
		vendorPaths = append(vendorPaths, path)
		pkg := ExtractUpstreamPackage(path)
		if !seenPackages[pkg] {
			seenPackages[pkg] = true
			vendorPackages = append(vendorPackages, pkg)
		}
	}

	return deduplicateStrings(vendorPaths), vendorPackages
}

// TraceHackScriptForVendor looks for vendor paths in hack scripts
func TraceHackScriptForVendor(repoPath, scriptPath string) ([]string, []string) {
	fullPath := filepath.Join(repoPath, scriptPath)

	file, err := os.Open(fullPath)
	if err != nil {
		return nil, nil
	}
	defer file.Close()

	var vendorPaths []string
	var vendorPackages []string
	seenPackages := make(map[string]bool)

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := scanner.Text()

		// Look for go build commands
		goBuildPaths := ExtractGoBuildPaths(line)
		for _, path := range goBuildPaths {
			if IsVendorPath(path) {
				vendorPaths = append(vendorPaths, path)
				pkg := ExtractUpstreamPackage(path)
				if !seenPackages[pkg] {
					seenPackages[pkg] = true
					vendorPackages = append(vendorPackages, pkg)
				}
			}
		}

		// Also check for direct vendor path references
		if vendorMatches := vendorPathPattern.FindAllStringSubmatch(line, -1); len(vendorMatches) > 0 {
			for _, match := range vendorMatches {
				if len(match) > 0 {
					vendorPaths = append(vendorPaths, match[0])
					pkg := ExtractUpstreamPackage(match[0])
					if !seenPackages[pkg] {
						seenPackages[pkg] = true
						vendorPackages = append(vendorPackages, pkg)
					}
				}
			}
		}
	}

	return deduplicateStrings(vendorPaths), vendorPackages
}
