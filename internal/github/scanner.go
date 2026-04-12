package github

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/plate-platform/assure-api/internal/models"
	"github.com/plate-platform/assure-api/internal/parser"
)

// ScanResult represents the result of scanning a GitHub repository
type ScanResult struct {
	RepoName        string                          `json:"repo_name"`
	RepoURL         string                          `json:"repo_url"`
	BaseURL         string                          `json:"base_url"`
	Framework       string                          `json:"framework"`
	Language        string                          `json:"language"`
	ConfigFound     bool                            `json:"config_found"`
	TestDir         string                          `json:"test_dir"`
	TestIdAttribute string                          `json:"test_id_attribute"` // Custom testIdAttribute from config (default: data-testid)
	ConfigEnvVars   []string                        `json:"-"`                 // process.env.* references found in config
	TestFiles       []ScannedFile                   `json:"test_files"`
	ParsedSuites    []parser.ParsedSuite            `json:"-"`
	ASTResults      []*parser.ASTParseResult        `json:"-"` // AST parse results per file
	DetectedData    *models.TestDataDetectionResult `json:"detected_data,omitempty"`
	Errors          []string                        `json:"errors,omitempty"`
}

// ScannedFile represents a test file found in the repository
type ScannedFile struct {
	Path       string `json:"path"`
	SuiteCount int    `json:"suite_count"`
	TestCount  int    `json:"test_count"`
	StepCount  int    `json:"step_count"`
}

// ParseRepoURL extracts owner, repo name, and clone URL from a GitHub URL.
func ParseRepoURL(rawURL string) (owner, repo, cloneURL string, err error) {
	rawURL = strings.TrimSpace(rawURL)
	rawURL = strings.TrimSuffix(rawURL, "/")

	// Handle SSH format: git@github.com:user/repo.git
	sshRe := regexp.MustCompile(`^git@github\.com:([^/]+)/(.+?)(?:\.git)?$`)
	if m := sshRe.FindStringSubmatch(rawURL); m != nil {
		return m[1], m[2], fmt.Sprintf("https://github.com/%s/%s.git", m[1], m[2]), nil
	}

	// Handle HTTPS format: https://github.com/user/repo[.git]
	httpsRe := regexp.MustCompile(`^https?://github\.com/([^/]+)/([^/]+?)(?:\.git)?(?:/.*)?$`)
	if m := httpsRe.FindStringSubmatch(rawURL); m != nil {
		return m[1], m[2], fmt.Sprintf("https://github.com/%s/%s.git", m[1], m[2]), nil
	}

	return "", "", "", fmt.Errorf("invalid GitHub URL: %s", rawURL)
}

// CloneRepo clones a GitHub repository into a temporary directory.
// Returns the path to the cloned repo. Caller is responsible for cleanup.
func CloneRepo(ctx context.Context, cloneURL string) (string, error) {
	tmpDir, err := os.MkdirTemp("", "assure-import-*")
	if err != nil {
		return "", fmt.Errorf("failed to create temp directory: %w", err)
	}

	// Shallow clone with depth 1 for speed
	cmd := exec.CommandContext(ctx, "git", "clone", "--depth", "1", "--single-branch", cloneURL, tmpDir)
	cmd.Env = append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0", // Disable interactive prompts
	)

	output, err := cmd.CombinedOutput()
	if err != nil {
		os.RemoveAll(tmpDir)
		return "", fmt.Errorf("git clone failed: %s: %w", strings.TrimSpace(string(output)), err)
	}

	return tmpDir, nil
}

// ScanRepo scans a cloned repository for Playwright test structure.
func ScanRepo(repoDir string) (*ScanResult, error) {
	result := &ScanResult{
		Framework: "playwright",
		Language:  "typescript",
	}

	// 1. Detect Playwright config
	configPaths := []string{
		"playwright.config.ts",
		"playwright.config.js",
		"playwright.config.mjs",
	}
	for _, cp := range configPaths {
		fullPath := filepath.Join(repoDir, cp)
		if data, err := os.ReadFile(fullPath); err == nil {
			result.ConfigFound = true
			parsePlaywrightConfig(string(data), repoDir, result)
			if strings.HasSuffix(cp, ".js") || strings.HasSuffix(cp, ".mjs") {
				result.Language = "javascript"
			}
			break
		}
	}

	// 2. Detect language from package.json
	if pkgData, err := os.ReadFile(filepath.Join(repoDir, "package.json")); err == nil {
		pkg := string(pkgData)
		if strings.Contains(pkg, "\"@playwright/test\"") || strings.Contains(pkg, "'@playwright/test'") {
			result.Framework = "playwright"
		}
		if strings.Contains(pkg, "\"typescript\"") || strings.Contains(pkg, "\"ts-node\"") {
			result.Language = "typescript"
		}
	}

	// 3. Find test directories
	testDirs := findTestDirectories(repoDir)
	if len(testDirs) > 0 {
		rel, _ := filepath.Rel(repoDir, testDirs[0])
		result.TestDir = rel
	}

	// 4. Find and parse all test files
	testFiles := findTestFiles(repoDir, testDirs)
	for _, tf := range testFiles {
		content, err := os.ReadFile(tf)
		if err != nil {
			result.Errors = append(result.Errors, fmt.Sprintf("failed to read %s: %v", tf, err))
			continue
		}

		relPath, _ := filepath.Rel(repoDir, tf)
		filename := filepath.Base(tf)

		suites, err := parser.ParsePlaywrightScript(string(content), filename)
		if err != nil {
			result.Errors = append(result.Errors, fmt.Sprintf("failed to parse %s: %v", relPath, err))
			continue
		}

		// Run AST parser for enriched variable/dynamic pattern extraction
		astResult, astErr := parser.RunASTParser(string(content), filename)
		if astErr != nil {
			// AST parser is optional — log error but don't fail
			fmt.Printf("AST parser warning for %s: %v\n", relPath, astErr)
		}

		// If AST parser produced suites and the regex parser didn't, use AST suites
		if len(suites) == 0 && astResult != nil && len(astResult.Suites) > 0 {
			suites = parser.ConvertASTToSuites(astResult)
		}

		if astResult != nil {
			result.ASTResults = append(result.ASTResults, astResult)
		}

		// Set the relative path as source file for all suites and test cases
		for si := range suites {
			suites[si].SourceFile = relPath
			for ti := range suites[si].TestCases {
				suites[si].TestCases[ti].SourceFile = relPath
			}
		}

		// Rewrite testid selectors if a custom testIdAttribute is configured
		// e.g., testIdAttribute: "data-test" → [data-testid="x"] becomes [data-test="x"]
		if result.TestIdAttribute != "" && result.TestIdAttribute != "data-testid" {
			for si := range suites {
				for ti := range suites[si].TestCases {
					for stpi := range suites[si].TestCases[ti].Steps {
						step := &suites[si].TestCases[ti].Steps[stpi]
						step.Selector = strings.ReplaceAll(step.Selector, "data-testid", result.TestIdAttribute)
					}
				}
			}
		}

		scanned := ScannedFile{
			Path:       relPath,
			SuiteCount: len(suites),
		}
		for _, s := range suites {
			scanned.TestCount += len(s.TestCases)
			for _, tc := range s.TestCases {
				scanned.StepCount += len(tc.Steps)
			}
		}

		result.TestFiles = append(result.TestFiles, scanned)
		result.ParsedSuites = append(result.ParsedSuites, suites...)
	}

	// 5. Aggregate detected test data across all parsed suites
	if len(result.ParsedSuites) > 0 {
		var allSuiteData [][]models.DetectedTestData
		for _, ps := range result.ParsedSuites {
			allSuiteData = append(allSuiteData, ps.DetectedData)
		}
		result.DetectedData = parser.AggregateTestData(allSuiteData, result.ParsedSuites)
	}

	// 6. Detect language from file extensions
	if len(testFiles) > 0 {
		tsCount, jsCount := 0, 0
		for _, tf := range testFiles {
			if strings.HasSuffix(tf, ".ts") {
				tsCount++
			} else {
				jsCount++
			}
		}
		if jsCount > tsCount {
			result.Language = "javascript"
		}
	}

	return result, nil
}

// parsePlaywrightConfig extracts useful info from playwright config content.
func parsePlaywrightConfig(content string, repoDir string, result *ScanResult) {
	// Extract baseURL: try literal first, then process.env with fallback, then process.env only
	baseURLPatterns := []struct {
		re      *regexp.Regexp
		envOnly bool // if true, the captured group is an env var name, not a URL
	}{
		{regexp.MustCompile(`baseURL\s*:\s*['"]([^'"]+)['"]`), false},
		{regexp.MustCompile(`baseURL\s*:\s*process\.env\.\w+\s*\|\|\s*['"]([^'"]+)['"]`), false},
		{regexp.MustCompile(`baseURL\s*:\s*process\.env\.(\w+)`), true},
	}
	for _, p := range baseURLPatterns {
		if m := p.re.FindStringSubmatch(content); m != nil {
			if p.envOnly {
				// Resolve the env var from .env files in the repo
				result.BaseURL = resolveEnvFromDotenv(repoDir, m[1])
			} else {
				result.BaseURL = m[1]
			}
			if result.BaseURL != "" {
				break
			}
		}
	}

	// Extract testIdAttribute (e.g., testIdAttribute: "data-test")
	testIdRe := regexp.MustCompile(`testIdAttribute\s*:\s*['"]([^'"]+)['"]`)
	if m := testIdRe.FindStringSubmatch(content); m != nil {
		result.TestIdAttribute = m[1]
	}

	// Extract testDir
	testDirRe := regexp.MustCompile(`testDir\s*:\s*['"]([^'"]+)['"]`)
	if m := testDirRe.FindStringSubmatch(content); m != nil {
		result.TestDir = m[1]
	}

	// Extract all process.env.* references from config as needing configuration
	envRe := regexp.MustCompile(`process\.env\.(\w+)`)
	seen := make(map[string]bool)
	for _, m := range envRe.FindAllStringSubmatch(content, -1) {
		name := m[1]
		// Skip common Node.js built-ins
		if name == "NODE_ENV" || name == "CI" || name == "HOME" || name == "PATH" {
			continue
		}
		if !seen[name] {
			seen[name] = true
			result.ConfigEnvVars = append(result.ConfigEnvVars, name)
		}
	}
}

// resolveEnvFromDotenv reads .env files in the repo directory and returns the value for the given key.
func resolveEnvFromDotenv(repoDir string, envKey string) string {
	envFiles := []string{".env", ".env.local", ".env.example"}
	for _, ef := range envFiles {
		data, err := os.ReadFile(filepath.Join(repoDir, ef))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "#") || !strings.Contains(line, "=") {
				continue
			}
			parts := strings.SplitN(line, "=", 2)
			if strings.TrimSpace(parts[0]) == envKey && len(parts) == 2 {
				val := strings.TrimSpace(parts[1])
				// Strip surrounding quotes
				if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
					val = val[1 : len(val)-1]
				}
				return val
			}
		}
	}
	return ""
}

// findTestDirectories looks for common Playwright test directories.
func findTestDirectories(repoDir string) []string {
	candidates := []string{
		"tests",
		"test",
		"e2e",
		"e2e-tests",
		"playwright",
		"playwright-tests",
		"src/tests",
		"src/test",
		"src/e2e",
		"spec",
		"specs",
	}

	var found []string
	for _, c := range candidates {
		dir := filepath.Join(repoDir, c)
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			found = append(found, dir)
		}
	}

	// If no standard test dirs found, check the root
	if len(found) == 0 {
		found = append(found, repoDir)
	}

	return found
}

// findTestFiles recursively finds Playwright test files in the given directories.
func findTestFiles(repoDir string, searchDirs []string) []string {
	extensions := []string{".spec.ts", ".test.ts", ".spec.js", ".test.js", ".spec.mjs", ".test.mjs"}
	skipDirs := map[string]bool{
		"node_modules":      true,
		".git":              true,
		"dist":              true,
		"build":             true,
		".next":             true,
		"coverage":          true,
		"test-results":      true,
		"playwright-report": true,
	}

	var files []string
	seen := make(map[string]bool)

	for _, dir := range searchDirs {
		filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return nil
			}
			if info.IsDir() {
				if skipDirs[info.Name()] {
					return filepath.SkipDir
				}
				return nil
			}
			if seen[path] {
				return nil
			}
			for _, ext := range extensions {
				if strings.HasSuffix(info.Name(), ext) {
					files = append(files, path)
					seen[path] = true
					break
				}
			}
			return nil
		})
	}

	// Also check root-level test files if searchDirs didn't include root
	rootIncluded := false
	for _, d := range searchDirs {
		if d == repoDir {
			rootIncluded = true
			break
		}
	}
	if !rootIncluded {
		entries, _ := os.ReadDir(repoDir)
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			for _, ext := range extensions {
				if strings.HasSuffix(e.Name(), ext) {
					fullPath := filepath.Join(repoDir, e.Name())
					if !seen[fullPath] {
						files = append(files, fullPath)
					}
					break
				}
			}
		}
	}

	return files
}
