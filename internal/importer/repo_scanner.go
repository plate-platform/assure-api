package importer

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// ─── Stage 1: Repo Scanner ─────────────────────────────────────
//
// Goal: Discover all relevant files in the repository and load their content.
// This stage is framework-aware — it knows which config files and test
// patterns to look for. Extend this to support Cypress, Selenium, etc.

// PlaywrightAdapterVersion is the canonical version string for the Playwright adapter.
// Increment this when the Playwright-specific import behavior changes in a breaking way.
const PlaywrightAdapterVersion = "playwright@1.0"

// ScanRepository walks a cloned repository and builds a FileIndex.
func ScanRepository(repoDir string) (*FileIndex, []string) {
	var warnings []string
	index := &FileIndex{
		Framework:      "playwright",
		Language:       "typescript",
		AdapterVersion: PlaywrightAdapterVersion,
	}

	// 1. Detect framework config files
	warnings = append(warnings, detectConfig(repoDir, index)...)

	// 2. Read package.json for framework and language hints
	detectPackageJSON(repoDir, index)

	// 3. Find test directories
	testDirs := findTestDirs(repoDir, index.TestDir)

	// 4. Discover spec files
	index.SpecFiles = discoverSpecFiles(repoDir, testDirs)
	for i := range index.SpecFiles {
		loadContent(&index.SpecFiles[i], &warnings)
	}

	// 5. Discover fixture, helper, data files
	index.FixtureFiles = discoverByDirPattern(repoDir, []string{
		"fixtures", "test-data", "data", "mock", "mocks", "__fixtures__",
	})
	index.HelperFiles = discoverByDirPattern(repoDir, []string{
		"helpers", "utils", "lib", "support", "common",
	})
	index.DataFiles = discoverByDirPattern(repoDir, []string{
		"test-data", "testdata", "seed",
	})
	// Load content for helpers and fixtures (needed by dependency resolver)
	for i := range index.FixtureFiles {
		loadContent(&index.FixtureFiles[i], &warnings)
	}
	for i := range index.HelperFiles {
		loadContent(&index.HelperFiles[i], &warnings)
	}

	// 6. Detect language from file extensions
	detectLanguageFromFiles(index)

	return index, warnings
}

// ─── Config Detection ──────────────────────────────────────────

func detectConfig(repoDir string, index *FileIndex) []string {
	var warnings []string
	configPaths := []string{
		"playwright.config.ts",
		"playwright.config.js",
		"playwright.config.mjs",
	}
	for _, cp := range configPaths {
		fullPath := filepath.Join(repoDir, cp)
		data, err := os.ReadFile(fullPath)
		if err != nil {
			continue
		}
		index.ConfigFound = true
		content := string(data)

		index.ConfigFiles = append(index.ConfigFiles, DiscoveredFile{
			Path:     fullPath,
			RelPath:  cp,
			Content:  content,
			Category: CategoryConfig,
		})

		parsePlaywrightConfig(content, repoDir, index)

		if strings.HasSuffix(cp, ".js") || strings.HasSuffix(cp, ".mjs") {
			index.Language = "javascript"
		}
		break
	}
	return warnings
}

var (
	baseURLLiteral = regexp.MustCompile(`baseURL\s*:\s*['"]([^'"]+)['"]`)
	baseURLEnvFB   = regexp.MustCompile(`baseURL\s*:\s*process\.env\.\w+\s*\|\|\s*['"]([^'"]+)['"]`)
	baseURLEnvOnly = regexp.MustCompile(`baseURL\s*:\s*process\.env\.(\w+)`)
	testIdRe       = regexp.MustCompile(`testIdAttribute\s*:\s*['"]([^'"]+)['"]`)
	testDirRe      = regexp.MustCompile(`testDir\s*:\s*['"]([^'"]+)['"]`)
	envRefRe       = regexp.MustCompile(`process\.env\.(\w+)`)
)

func parsePlaywrightConfig(content, repoDir string, index *FileIndex) {
	// baseURL: literal → env||fallback → env-only
	if m := baseURLLiteral.FindStringSubmatch(content); m != nil {
		index.BaseURL = m[1]
	} else if m := baseURLEnvFB.FindStringSubmatch(content); m != nil {
		index.BaseURL = m[1]
	} else if m := baseURLEnvOnly.FindStringSubmatch(content); m != nil {
		index.BaseURL = resolveEnvFromDotenv(repoDir, m[1])
	}

	if m := testIdRe.FindStringSubmatch(content); m != nil {
		index.TestIdAttribute = m[1]
	}
	if m := testDirRe.FindStringSubmatch(content); m != nil {
		index.TestDir = m[1]
	}

	// Collect process.env.* references (skip common Node builtins)
	skip := map[string]bool{"NODE_ENV": true, "CI": true, "HOME": true, "PATH": true}
	seen := make(map[string]bool)
	for _, m := range envRefRe.FindAllStringSubmatch(content, -1) {
		name := m[1]
		if !skip[name] && !seen[name] {
			seen[name] = true
			index.ConfigEnvVars = append(index.ConfigEnvVars, name)
		}
	}
}

func resolveEnvFromDotenv(repoDir, key string) string {
	for _, ef := range []string{".env", ".env.local", ".env.example"} {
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
			if strings.TrimSpace(parts[0]) == key && len(parts) == 2 {
				val := strings.TrimSpace(parts[1])
				if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
					val = val[1 : len(val)-1]
				}
				return val
			}
		}
	}
	return ""
}

// ─── Package.json ──────────────────────────────────────────────

func detectPackageJSON(repoDir string, index *FileIndex) {
	data, err := os.ReadFile(filepath.Join(repoDir, "package.json"))
	if err != nil {
		return
	}
	pkg := string(data)
	if strings.Contains(pkg, `"@playwright/test"`) || strings.Contains(pkg, `'@playwright/test'`) {
		index.Framework = "playwright"
	}
	if strings.Contains(pkg, `"typescript"`) || strings.Contains(pkg, `"ts-node"`) {
		index.Language = "typescript"
	}
}

// ─── Test Directory Discovery ──────────────────────────────────

var defaultTestDirs = []string{
	"tests", "test", "e2e", "e2e-tests",
	"playwright", "playwright-tests",
	"src/tests", "src/test", "src/e2e",
	"spec", "specs",
}

func findTestDirs(repoDir, configTestDir string) []string {
	var found []string

	// Prefer testDir from config
	if configTestDir != "" {
		dir := filepath.Join(repoDir, configTestDir)
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			found = append(found, dir)
			return found
		}
	}

	for _, c := range defaultTestDirs {
		dir := filepath.Join(repoDir, c)
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			found = append(found, dir)
		}
	}
	if len(found) == 0 {
		found = append(found, repoDir)
	}
	return found
}

// ─── Spec File Discovery ──────────────────────────────────────

var specExtensions = []string{".spec.ts", ".test.ts", ".spec.js", ".test.js", ".spec.mjs", ".test.mjs"}

var skipDirs = map[string]bool{
	"node_modules": true, ".git": true, "dist": true, "build": true,
	".next": true, "coverage": true, "test-results": true, "playwright-report": true,
}

func discoverSpecFiles(repoDir string, searchDirs []string) []DiscoveredFile {
	var files []DiscoveredFile
	seen := make(map[string]bool)

	for _, dir := range searchDirs {
		filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() {
				if info != nil && info.IsDir() && skipDirs[info.Name()] {
					return filepath.SkipDir
				}
				return nil
			}
			if seen[path] {
				return nil
			}
			for _, ext := range specExtensions {
				if strings.HasSuffix(info.Name(), ext) {
					relPath, _ := filepath.Rel(repoDir, path)
					files = append(files, DiscoveredFile{
						Path:     path,
						RelPath:  relPath,
						Category: CategorySpec,
					})
					seen[path] = true
					break
				}
			}
			return nil
		})
	}

	// Also check root-level test files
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
			for _, ext := range specExtensions {
				if strings.HasSuffix(e.Name(), ext) {
					full := filepath.Join(repoDir, e.Name())
					if !seen[full] {
						files = append(files, DiscoveredFile{
							Path:     full,
							RelPath:  e.Name(),
							Category: CategorySpec,
						})
					}
					break
				}
			}
		}
	}

	return files
}

// ─── Directory-based File Discovery ────────────────────────────

func discoverByDirPattern(repoDir string, patterns []string) []DiscoveredFile {
	var files []DiscoveredFile
	seen := make(map[string]bool)

	for _, pattern := range patterns {
		dir := filepath.Join(repoDir, pattern)
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			continue
		}
		filepath.Walk(dir, func(path string, fi os.FileInfo, err error) error {
			if err != nil || fi.IsDir() {
				if fi != nil && fi.IsDir() && skipDirs[fi.Name()] {
					return filepath.SkipDir
				}
				return nil
			}
			if seen[path] {
				return nil
			}
			// Only collect .ts, .js, .json, .yaml, .yml files
			ext := strings.ToLower(filepath.Ext(fi.Name()))
			if ext == ".ts" || ext == ".js" || ext == ".json" || ext == ".yaml" || ext == ".yml" || ext == ".mjs" {
				relPath, _ := filepath.Rel(repoDir, path)
				cat := categoriseFile(relPath)
				files = append(files, DiscoveredFile{
					Path:     path,
					RelPath:  relPath,
					Category: cat,
				})
				seen[path] = true
			}
			return nil
		})
	}
	return files
}

func categoriseFile(relPath string) FileCategory {
	lower := strings.ToLower(relPath)
	if strings.Contains(lower, "fixture") || strings.Contains(lower, "mock") {
		return CategoryFixture
	}
	if strings.Contains(lower, "helper") || strings.Contains(lower, "util") || strings.Contains(lower, "lib/") || strings.Contains(lower, "support") {
		return CategoryHelper
	}
	if strings.Contains(lower, "data") || strings.Contains(lower, "seed") {
		return CategoryData
	}
	return CategoryHelper
}

// ─── Helpers ───────────────────────────────────────────────────

func loadContent(f *DiscoveredFile, warnings *[]string) {
	if f.Content != "" {
		return
	}
	data, err := os.ReadFile(f.Path)
	if err != nil {
		*warnings = append(*warnings, fmt.Sprintf("failed to read %s: %v", f.RelPath, err))
		return
	}
	f.Content = string(data)
}

func detectLanguageFromFiles(index *FileIndex) {
	if len(index.SpecFiles) == 0 {
		return
	}
	tsCount, jsCount := 0, 0
	for _, f := range index.SpecFiles {
		if strings.HasSuffix(f.RelPath, ".ts") {
			tsCount++
		} else {
			jsCount++
		}
	}
	if jsCount > tsCount {
		index.Language = "javascript"
	}
}
