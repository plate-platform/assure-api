package importer

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// seleniumDriverGetRe matches driver.get("url") — any method, including setUp
var seleniumDriverGetRe = regexp.MustCompile(`driver\.get\s*\(\s*["']([^"']+)["']\s*\)`)

// seleniumNavigateToRe matches driver.navigate().to("url")
var seleniumNavigateToRe = regexp.MustCompile(`driver\.navigate\s*\(\s*\)\.to\s*\(\s*["']([^"']+)["']\s*\)`)

// seleniumStringFieldRe matches: String baseUrl = "https://..."; or private String baseUrl = "...";
var seleniumStringFieldRe = regexp.MustCompile(`(?m)(?:private\s+|protected\s+|public\s+|static\s+|final\s+)*String\s+\w*[Uu][Rr][Ll]\w*\s*=\s*["']([^"']+)["']`)

// SeleniumAdapterVersion is the canonical version string for the Selenium adapter.
const SeleniumAdapterVersion = "selenium@1.0"

// SeleniumAdapter implements FrameworkAdapter for Selenium Java and Python repos.
type SeleniumAdapter struct{}

func (a *SeleniumAdapter) Name() string    { return "selenium" }
func (a *SeleniumAdapter) Version() string { return SeleniumAdapterVersion }

// Detect returns:
//   - 0.95 if pom.xml contains selenium-java dependency
//   - 0.90 if build.gradle contains selenium dependency
//   - 0.85 if requirements.txt contains selenium
//   - 0.50 if any .java file imports org.openqa.selenium
//   - 0.00 otherwise
func (a *SeleniumAdapter) Detect(repoDir string) (float64, bool) {
	pomPath := filepath.Join(repoDir, "pom.xml")
	if fileExists(pomPath) {
		content, err := os.ReadFile(pomPath)
		if err == nil && strings.Contains(string(content), "selenium-java") {
			return 0.95, true
		}
	}

	gradlePath := filepath.Join(repoDir, "build.gradle")
	if fileExists(gradlePath) {
		content, err := os.ReadFile(gradlePath)
		if err == nil && strings.Contains(strings.ToLower(string(content)), "selenium") {
			return 0.90, true
		}
	}

	reqPath := filepath.Join(repoDir, "requirements.txt")
	if fileExists(reqPath) {
		content, err := os.ReadFile(reqPath)
		if err == nil && strings.Contains(strings.ToLower(string(content)), "selenium") {
			return 0.85, true
		}
	}

	if hasJavaSeleniumImport(repoDir) {
		return 0.50, true
	}
	return 0.0, false
}

// Scan detects whether the repo is Java or Python, picks the right build tool,
// discovers spec files, and returns capabilities. FallbackRuntimeCmd is derived
// here from what Scan finds — not hardcoded on the adapter.
func (a *SeleniumAdapter) Scan(repoDir string) (*FileIndex, AdapterCapabilities, []string) {
	lang, fallbackCmd := detectSeleniumBuildTool(repoDir)
	index := &FileIndex{
		Framework:      "selenium",
		Language:       lang,
		AdapterVersion: SeleniumAdapterVersion,
	}
	var warnings []string

	var specDirs, helperDirs []string
	if lang == "java" {
		specDirs = []string{"src/test/java", "test", "tests"}
		helperDirs = []string{"src/main/java", "src/test/java/utils", "src/test/java/helpers", "src/test/java/base"}
	} else {
		specDirs = []string{"tests", "test", "e2e"}
		helperDirs = []string{"helpers", "utils", "pages"}
	}

	rawSpecs := discoverSeleniumFiles(repoDir, specDirs, lang)
	index.SpecFiles = rawSpecs
	index.HelperFiles = discoverSeleniumFiles(repoDir, helperDirs, lang)

	for i := range index.SpecFiles {
		loadContent(&index.SpecFiles[i], &warnings)
	}
	for i := range index.HelperFiles {
		loadContent(&index.HelperFiles[i], &warnings)
	}

	if len(index.SpecFiles) == 0 {
		warnings = append(warnings, "no Selenium test files found in standard test directories")
	}

	// Extract BaseURL from driver.get("url") / driver.navigate().to("url") calls in any method,
	// including @BeforeMethod setUp() which is excluded from step extraction.
	// Also look for String baseUrl = "https://..." field declarations as a fallback.
	if index.BaseURL == "" {
		index.BaseURL = extractSeleniumBaseURL(append(index.SpecFiles, index.HelperFiles...))
	}

	caps := AdapterCapabilities{
		NativeDOMReplay:          false,
		FallbackRuntimeSupported: true,
		FallbackRuntimeCmd:       fallbackCmd,
		PageObjectResolution:     true,
		WaitStrategyAwareness:    true,
	}
	return index, caps, warnings
}

// NetworkRouteActions returns an empty map — Selenium has no native network
// interception equivalent to Playwright's page.route().
func (a *SeleniumAdapter) NetworkRouteActions() map[string]string {
	return map[string]string{}
}

// FrameworkRuntimeActions returns Selenium APIs that require the CLI to execute.
func (a *SeleniumAdapter) FrameworkRuntimeActions() map[string]string {
	return map[string]string{
		"executeScript": "driver.executeScript() [JS execution]",
		"webDriverWait": "WebDriverWait [explicit wait]",
		"fluentWait":    "FluentWait [fluent wait]",
	}
}

// IsBrowserBuiltin returns true when the method name is a Selenium WebDriver built-in.
func (a *SeleniumAdapter) IsBrowserBuiltin(method string) bool {
	builtins := map[string]bool{
		"findElement":   true,
		"findElements":  true,
		"get":           true,
		"navigate":      true,
		"quit":          true,
		"close":         true,
		"switchTo":      true,
		"manage":        true,
		"executeScript": true,
		"getTitle":      true,
		"getCurrentUrl": true,
	}
	return builtins[method]
}

// ─── Selenium detection helpers ────────────────────────────────

// detectSeleniumBuildTool inspects the repo root and returns the language
// and the CLI command for running tests.
func detectSeleniumBuildTool(repoDir string) (lang, cmd string) {
	if fileExists(filepath.Join(repoDir, "pom.xml")) {
		return "java", "mvn test"
	}
	if fileExists(filepath.Join(repoDir, "build.gradle")) ||
		fileExists(filepath.Join(repoDir, "build.gradle.kts")) {
		return "java", "gradle test"
	}
	if fileExists(filepath.Join(repoDir, "requirements.txt")) ||
		fileExists(filepath.Join(repoDir, "setup.py")) ||
		fileExists(filepath.Join(repoDir, "pyproject.toml")) {
		return "python", "pytest"
	}
	return "java", "mvn test"
}

// hasJavaSeleniumImport scans for any .java file that imports org.openqa.selenium.
func hasJavaSeleniumImport(repoDir string) bool {
	found := false
	_ = filepath.Walk(repoDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || found {
			return nil
		}
		if !info.IsDir() && strings.HasSuffix(info.Name(), ".java") {
			content, err := os.ReadFile(path)
			if err == nil && strings.Contains(string(content), "import org.openqa.selenium") {
				found = true
			}
		}
		return nil
	})
	return found
}

// discoverSeleniumFiles walks the given subdirectories under repoDir and
// collects .java (lang=="java") or .py (lang=="python") files. It is
// intentionally separate from discoverByDirPattern, which only handles JS/TS.
func discoverSeleniumFiles(repoDir string, dirs []string, lang string) []DiscoveredFile {
	var ext string
	if lang == "python" {
		ext = ".py"
	} else {
		ext = ".java"
	}
	var files []DiscoveredFile
	seen := make(map[string]bool)
	for _, d := range dirs {
		dir := filepath.Join(repoDir, d)
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			continue
		}
		_ = filepath.Walk(dir, func(path string, fi os.FileInfo, err error) error {
			if err != nil || fi.IsDir() || seen[path] {
				return nil
			}
			if strings.HasSuffix(strings.ToLower(fi.Name()), ext) {
				relPath, _ := filepath.Rel(repoDir, path)
				files = append(files, DiscoveredFile{
					Path:    path,
					RelPath: relPath,
				})
				seen[path] = true
			}
			return nil
		})
	}
	return files
}

// filterSeleniumTestFiles narrows a file list to the extension that matches lang.
func filterSeleniumTestFiles(files []DiscoveredFile, lang string) []DiscoveredFile {
	var result []DiscoveredFile
	for _, f := range files {
		if lang == "java" && strings.HasSuffix(f.Path, ".java") {
			result = append(result, f)
		} else if lang == "python" && strings.HasSuffix(f.Path, ".py") {
			result = append(result, f)
		}
	}
	return result
}

// extractSeleniumBaseURL scans all discovered files for driver.get("url"),
// driver.navigate().to("url"), and String baseUrl = "url" patterns — in ANY
// method, including @BeforeMethod setUp() which is excluded from step extraction.
// Returns the first https:// URL found, then the first http:// URL, then any URL.
func extractSeleniumBaseURL(files []DiscoveredFile) string {
	var firstHTTP, firstAny string
	for _, f := range files {
		content := f.Content
		if content == "" {
			data, err := os.ReadFile(f.Path)
			if err != nil {
				continue
			}
			content = string(data)
		}

		for _, re := range []*regexp.Regexp{seleniumDriverGetRe, seleniumNavigateToRe, seleniumStringFieldRe} {
			for _, m := range re.FindAllStringSubmatch(content, -1) {
				u := strings.TrimSpace(m[1])
				if strings.HasPrefix(u, "https://") {
					return u // prefer https, return immediately
				}
				if strings.HasPrefix(u, "http://") && firstHTTP == "" {
					firstHTTP = u
				}
				if firstAny == "" {
					firstAny = u
				}
			}
		}
	}
	if firstHTTP != "" {
		return firstHTTP
	}
	return firstAny
}
