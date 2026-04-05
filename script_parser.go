package main

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	// Shell script patterns
	shGoBuildPattern    = regexp.MustCompile(`go\s+build\s+(?:[^|;&\n]+)?([./][^\s;|&"']+|vendor/[^\s;|&"']+)`)
	shGoInstallPattern  = regexp.MustCompile(`go\s+install\s+(?:[^|;&\n]+)?([./][^\s;|&"']+|vendor/[^\s;|&"']+)`)
	shGoListPattern     = regexp.MustCompile(`go\s+list\s+([^\s|;&)]+)`)
	shMakePattern       = regexp.MustCompile(`make\s+(?:-C\s+(\S+)\s+)?(\S+)?`)
	shVarAssignPattern  = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)=["']?([^"'\n]+)["']?`)
	shVarRefPattern     = regexp.MustCompile(`\$\{?([A-Za-z_][A-Za-z0-9_]*)\}?`)
	shSourcePattern     = regexp.MustCompile(`(?:source|\.)\s+["']?([^\s"';]+)["']?`)
	shSubScriptPattern  = regexp.MustCompile(`(?:bash|sh|\./)([^\s;|&"']+\.sh)`)
	shForPkgPattern     = regexp.MustCompile(`for\s+\w+\s+in\s+\$\(go\s+list\s+([^)]+)\)`)
	shBuildAllPattern   = regexp.MustCompile(`go\s+(?:build|install)\s+[^|;&]*\./\.\.\.`)
	shLocalPathPattern  = regexp.MustCompile(`\./(?:cmd|pkg|internal|api)/[^\s;|&"']+`)
	shVendorBuildPattern = regexp.MustCompile(`vendor/[^\s;|&"'/]+/[^\s;|&"']+`)
	shFunctionPattern   = regexp.MustCompile(`^([a-zA-Z_][a-zA-Z0-9_]*)\s*\(\s*\)\s*\{`)
)

// ScriptAnalysis contains all build-related info from a shell script
type ScriptAnalysis struct {
	ScriptPath      string
	GoBuildCommands []string
	MakeCommands    []string
	SubScripts      []string
	Packages        []string
	VendorPackages  []string
	LocalPackages   []string
	Variables       map[string]string
	Functions       map[string][]string
	BuildsAll       bool
}

// ParseShellScript analyzes a shell script for build commands and packages
func ParseShellScript(repoPath, scriptPath string) (*ScriptAnalysis, error) {
	return parseShellScriptRecursive(repoPath, scriptPath, make(map[string]bool), 0)
}

// parseShellScriptRecursive handles script parsing with cycle detection
func parseShellScriptRecursive(repoPath, scriptPath string, visited map[string]bool, depth int) (*ScriptAnalysis, error) {
	// Limit recursion depth
	if depth > 10 {
		return nil, nil
	}

	fullPath := filepath.Join(repoPath, scriptPath)

	// Check for common script locations if not found
	if _, err := os.Stat(fullPath); os.IsNotExist(err) {
		// Try hack/ directory
		hackPath := filepath.Join(repoPath, "hack", filepath.Base(scriptPath))
		if _, err := os.Stat(hackPath); err == nil {
			fullPath = hackPath
			scriptPath = filepath.Join("hack", filepath.Base(scriptPath))
		} else {
			// Try scripts/ directory
			scriptsPath := filepath.Join(repoPath, "scripts", filepath.Base(scriptPath))
			if _, err := os.Stat(scriptsPath); err == nil {
				fullPath = scriptsPath
				scriptPath = filepath.Join("scripts", filepath.Base(scriptPath))
			} else {
				return nil, err
			}
		}
	}

	// Prevent infinite loops from circular sources
	absPath, _ := filepath.Abs(fullPath)
	if visited[absPath] {
		return nil, nil
	}
	visited[absPath] = true

	file, err := os.Open(fullPath)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	analysis := &ScriptAnalysis{
		ScriptPath:      scriptPath,
		GoBuildCommands: []string{},
		MakeCommands:    []string{},
		SubScripts:      []string{},
		Packages:        []string{},
		VendorPackages:  []string{},
		LocalPackages:   []string{},
		Variables:       make(map[string]string),
		Functions:       make(map[string][]string),
	}

	scanner := bufio.NewScanner(file)
	var lineBuffer strings.Builder
	var currentFunction string
	var functionLines []string
	braceCount := 0

	for scanner.Scan() {
		line := scanner.Text()
		trimmedLine := strings.TrimSpace(line)

		// Skip empty lines and comments
		if trimmedLine == "" || strings.HasPrefix(trimmedLine, "#") {
			continue
		}

		// Handle line continuation
		if strings.HasSuffix(trimmedLine, "\\") {
			lineBuffer.WriteString(strings.TrimSuffix(trimmedLine, "\\"))
			lineBuffer.WriteString(" ")
			continue
		}

		if lineBuffer.Len() > 0 {
			lineBuffer.WriteString(trimmedLine)
			trimmedLine = lineBuffer.String()
			lineBuffer.Reset()
		}

		// Track function definitions
		if matches := shFunctionPattern.FindStringSubmatch(trimmedLine); len(matches) > 1 {
			currentFunction = matches[1]
			functionLines = []string{}
			braceCount = 1
			continue
		}

		// Track function body
		if currentFunction != "" {
			braceCount += strings.Count(trimmedLine, "{") - strings.Count(trimmedLine, "}")
			functionLines = append(functionLines, trimmedLine)
			if braceCount <= 0 {
				analysis.Functions[currentFunction] = functionLines
				currentFunction = ""
				functionLines = nil
			}
			continue
		}

		// Parse variable assignments
		if matches := shVarAssignPattern.FindStringSubmatch(trimmedLine); len(matches) > 2 {
			varName := matches[1]
			varValue := strings.TrimSpace(matches[2])
			analysis.Variables[varName] = varValue
		}

		// Resolve variables in the line
		resolvedLine := resolveShellVariables(trimmedLine, analysis.Variables)

		// Parse source/. commands
		if matches := shSourcePattern.FindAllStringSubmatch(resolvedLine, -1); len(matches) > 0 {
			for _, match := range matches {
				sourcedScript := match[1]
				sourcedScript = strings.TrimPrefix(sourcedScript, "./")
				analysis.SubScripts = append(analysis.SubScripts, sourcedScript)

				// Recursively parse sourced scripts
				subAnalysis, err := parseShellScriptRecursive(repoPath, sourcedScript, visited, depth+1)
				if err == nil && subAnalysis != nil {
					mergeScriptAnalysis(analysis, subAnalysis)
				}
			}
		}

		// Parse sub-script calls
		if matches := shSubScriptPattern.FindAllStringSubmatch(resolvedLine, -1); len(matches) > 0 {
			for _, match := range matches {
				subScript := match[1]
				if !containsString(analysis.SubScripts, subScript) {
					analysis.SubScripts = append(analysis.SubScripts, subScript)
				}
			}
		}

		// Parse go build commands
		parseGoBuildFromLine(resolvedLine, analysis)

		// Parse make commands
		if matches := shMakePattern.FindAllStringSubmatch(resolvedLine, -1); len(matches) > 0 {
			for _, match := range matches {
				if match[1] != "" {
					analysis.MakeCommands = append(analysis.MakeCommands, "make -C "+match[1]+" "+match[2])
				} else if match[2] != "" {
					analysis.MakeCommands = append(analysis.MakeCommands, "make "+match[2])
				}
			}
		}

		// Check for go build ./...
		if shBuildAllPattern.MatchString(resolvedLine) {
			analysis.BuildsAll = true
		}

		// Parse for loops with go list
		if matches := shForPkgPattern.FindStringSubmatch(resolvedLine); len(matches) > 1 {
			pattern := strings.TrimSpace(matches[1])
			if pattern == "./..." {
				analysis.BuildsAll = true
			} else {
				analysis.Packages = append(analysis.Packages, pattern)
			}
		}
	}

	// Deduplicate results
	analysis.GoBuildCommands = deduplicateStrings(analysis.GoBuildCommands)
	analysis.MakeCommands = deduplicateStrings(analysis.MakeCommands)
	analysis.SubScripts = deduplicateStrings(analysis.SubScripts)
	analysis.Packages = deduplicateStrings(analysis.Packages)
	analysis.VendorPackages = deduplicateStrings(analysis.VendorPackages)
	analysis.LocalPackages = deduplicateStrings(analysis.LocalPackages)

	return analysis, scanner.Err()
}

// parseGoBuildFromLine extracts go build/install commands and packages from a line
func parseGoBuildFromLine(line string, analysis *ScriptAnalysis) {
	// Check for go build commands
	if matches := shGoBuildPattern.FindAllStringSubmatch(line, -1); len(matches) > 0 {
		for _, match := range matches {
			pkg := strings.Trim(match[1], "\"'")
			analysis.GoBuildCommands = append(analysis.GoBuildCommands, "go build "+pkg)
			categorizePackage(pkg, analysis)
		}
	}

	// Check for go install commands
	if matches := shGoInstallPattern.FindAllStringSubmatch(line, -1); len(matches) > 0 {
		for _, match := range matches {
			pkg := strings.Trim(match[1], "\"'")
			analysis.GoBuildCommands = append(analysis.GoBuildCommands, "go install "+pkg)
			categorizePackage(pkg, analysis)
		}
	}

	// Check for direct vendor paths
	if matches := shVendorBuildPattern.FindAllString(line, -1); len(matches) > 0 {
		for _, match := range matches {
			match = strings.Trim(match, "\"'")
			if !containsString(analysis.VendorPackages, match) {
				analysis.VendorPackages = append(analysis.VendorPackages, match)
			}
			if !containsString(analysis.Packages, match) {
				analysis.Packages = append(analysis.Packages, match)
			}
		}
	}

	// Check for local paths
	if matches := shLocalPathPattern.FindAllString(line, -1); len(matches) > 0 {
		for _, match := range matches {
			match = strings.Trim(match, "\"'")
			if !containsString(analysis.LocalPackages, match) {
				analysis.LocalPackages = append(analysis.LocalPackages, match)
			}
			if !containsString(analysis.Packages, match) {
				analysis.Packages = append(analysis.Packages, match)
			}
		}
	}
}

// categorizePackage adds a package to the appropriate category
func categorizePackage(pkg string, analysis *ScriptAnalysis) {
	pkg = strings.TrimPrefix(pkg, "./")

	if !containsString(analysis.Packages, pkg) && !containsString(analysis.Packages, "./"+pkg) {
		analysis.Packages = append(analysis.Packages, pkg)
	}

	if strings.HasPrefix(pkg, "vendor/") {
		if !containsString(analysis.VendorPackages, pkg) {
			analysis.VendorPackages = append(analysis.VendorPackages, pkg)
		}
	} else if strings.HasPrefix(pkg, "cmd/") || strings.HasPrefix(pkg, "pkg/") ||
		strings.HasPrefix(pkg, "internal/") || strings.HasPrefix(pkg, "api/") {
		if !containsString(analysis.LocalPackages, pkg) && !containsString(analysis.LocalPackages, "./"+pkg) {
			analysis.LocalPackages = append(analysis.LocalPackages, pkg)
		}
	}
}

// resolveShellVariables replaces shell variable references with values
func resolveShellVariables(line string, variables map[string]string) string {
	result := line

	// Limit iterations to prevent infinite loops
	for i := 0; i < 10; i++ {
		matches := shVarRefPattern.FindAllStringSubmatch(result, -1)
		if len(matches) == 0 {
			break
		}

		replaced := false
		for _, match := range matches {
			varName := match[1]
			if value, ok := variables[varName]; ok {
				result = strings.Replace(result, match[0], value, 1)
				replaced = true
			}
		}
		if !replaced {
			break
		}
	}

	return result
}

// mergeScriptAnalysis merges a child script analysis into a parent
func mergeScriptAnalysis(parent, child *ScriptAnalysis) {
	parent.GoBuildCommands = append(parent.GoBuildCommands, child.GoBuildCommands...)
	parent.MakeCommands = append(parent.MakeCommands, child.MakeCommands...)
	parent.Packages = append(parent.Packages, child.Packages...)
	parent.VendorPackages = append(parent.VendorPackages, child.VendorPackages...)
	parent.LocalPackages = append(parent.LocalPackages, child.LocalPackages...)

	// Merge variables (child can override but we keep parent values)
	for k, v := range child.Variables {
		if _, exists := parent.Variables[k]; !exists {
			parent.Variables[k] = v
		}
	}

	if child.BuildsAll {
		parent.BuildsAll = true
	}
}

// AnalyzeScriptsForPackages analyzes multiple scripts and returns combined package info
func AnalyzeScriptsForPackages(repoPath string, scripts []string) *BuildPackages {
	result := &BuildPackages{
		GoBuildPaths: []string{},
		VendorPaths:  []string{},
		LocalPaths:   []string{},
		ScriptCalls:  []string{},
	}

	for _, script := range scripts {
		analysis, err := ParseShellScript(repoPath, script)
		if err != nil || analysis == nil {
			continue
		}

		result.GoBuildPaths = append(result.GoBuildPaths, analysis.Packages...)
		result.VendorPaths = append(result.VendorPaths, analysis.VendorPackages...)
		result.LocalPaths = append(result.LocalPaths, analysis.LocalPackages...)
		result.ScriptCalls = append(result.ScriptCalls, analysis.SubScripts...)
	}

	// Deduplicate
	result.GoBuildPaths = deduplicateStrings(result.GoBuildPaths)
	result.VendorPaths = deduplicateStrings(result.VendorPaths)
	result.LocalPaths = deduplicateStrings(result.LocalPaths)
	result.ScriptCalls = deduplicateStrings(result.ScriptCalls)

	return result
}

// GetAllPackagesFromScript returns all packages found in a script and its dependencies
func GetAllPackagesFromScript(repoPath, scriptPath string) ([]string, []string, []string, error) {
	analysis, err := ParseShellScript(repoPath, scriptPath)
	if err != nil {
		return nil, nil, nil, err
	}

	return analysis.Packages, analysis.VendorPackages, analysis.LocalPackages, nil
}
