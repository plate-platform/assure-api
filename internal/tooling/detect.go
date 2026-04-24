package tooling

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Detect scans the workspace directory for tool requirements.
// It records repo facts only — no exec.LookPath or host-specific path resolution.
func Detect(workDir, projectID, framework string) (*DetectionManifest, error) {
	dm := &DetectionManifest{
		ProjectID:  projectID,
		DetectedAt: time.Now(),
		Framework:  framework,
	}

	// Build tool detection
	switch {
	case fileExists(filepath.Join(workDir, "pom.xml")):
		dm.BuildTool.Name = "maven"
		dm.BuildTool.Wrapper = fileExists(filepath.Join(workDir, "mvnw"))
	case fileExists(filepath.Join(workDir, "build.gradle")) ||
		fileExists(filepath.Join(workDir, "build.gradle.kts")):
		dm.BuildTool.Name = "gradle"
		dm.BuildTool.Wrapper = fileExists(filepath.Join(workDir, "gradlew"))
	case fileExists(filepath.Join(workDir, "requirements.txt")) ||
		fileExists(filepath.Join(workDir, "setup.py")) ||
		fileExists(filepath.Join(workDir, "pyproject.toml")):
		dm.BuildTool.Name = "pytest"
	}

	// Playwright detection — triggered by manifest framework, config file presence,
	// or @playwright/test in package.json (handles repos without a config file).
	playwrightConfigPresent := fileExists(filepath.Join(workDir, "playwright.config.ts")) ||
		fileExists(filepath.Join(workDir, "playwright.config.js"))
	playwrightInPkg := packageJSONContainsPlaywright(filepath.Join(workDir, "package.json"))
	if dm.Framework == "playwright" || playwrightConfigPresent || playwrightInPkg {
		dm.Framework = "playwright"
		detectPlaywright(workDir, dm)
	}

	// Runtime tool detection (browser driver) — Selenium projects only in MVP
	if framework == "selenium" {
		dm.RuntimeTool = detectSeleniumDriver(workDir, dm)
	}

	return dm, nil
}

// detectPlaywright populates Playwright-specific fields in dm.
// dm.BuildTool.Name is intentionally left empty — BuildTool is not meaningful for Node repos;
// PackageManager and Framework are the authoritative routing fields.
func detectPlaywright(workDir string, dm *DetectionManifest) {
	dm.RunnerFamily = "node"

	dm.Lockfiles = &LockfilePresence{
		PackageLock: fileExists(filepath.Join(workDir, "package-lock.json")),
		YarnLock:    fileExists(filepath.Join(workDir, "yarn.lock")),
		PnpmLock:    fileExists(filepath.Join(workDir, "pnpm-lock.yaml")),
	}
	switch {
	case dm.Lockfiles.PackageLock:
		dm.PackageManager = "npm"
	case dm.Lockfiles.YarnLock:
		dm.PackageManager = "yarn"
	case dm.Lockfiles.PnpmLock:
		dm.PackageManager = "pnpm"
	default:
		dm.PackageManager = "unknown"
	}

	dm.PlaywrightVersion = extractPlaywrightVersion(filepath.Join(workDir, "package.json"))
}

// packageJSONContainsPlaywright returns true when package.json lists @playwright/test
// or playwright in dependencies or devDependencies. Used to classify repos that have
// no playwright.config.ts/js but are still Playwright projects.
func packageJSONContainsPlaywright(pkgPath string) bool {
	data, err := os.ReadFile(pkgPath)
	if err != nil {
		return false
	}
	var pkg struct {
		Dependencies    map[string]string `json:"dependencies"`
		DevDependencies map[string]string `json:"devDependencies"`
	}
	if err := json.Unmarshal(data, &pkg); err != nil {
		return false
	}
	for _, m := range []map[string]string{pkg.DevDependencies, pkg.Dependencies} {
		if _, ok := m["@playwright/test"]; ok {
			return true
		}
		if _, ok := m["playwright"]; ok {
			return true
		}
	}
	return false
}

// extractPlaywrightVersion reads package.json and returns the raw version string for
// @playwright/test (checked first) or playwright. Returns "" if not found or on error.
func extractPlaywrightVersion(pkgPath string) string {
	data, err := os.ReadFile(pkgPath)
	if err != nil {
		return ""
	}
	var pkg struct {
		Dependencies    map[string]string `json:"dependencies"`
		DevDependencies map[string]string `json:"devDependencies"`
	}
	if err := json.Unmarshal(data, &pkg); err != nil {
		return ""
	}
	for _, key := range []string{"@playwright/test", "playwright"} {
		for _, m := range []map[string]string{pkg.DevDependencies, pkg.Dependencies} {
			if v, ok := m[key]; ok {
				return v
			}
		}
	}
	return ""
}

func detectSeleniumDriver(workDir string, dm *DetectionManifest) *RuntimeToolRequirement {
	rt := &RuntimeToolRequirement{
		Name:   "chromedriver",
		Needed: true,
	}

	switch dm.BuildTool.Name {
	case "maven":
		major, minor, found := parseSeleniumVersion(filepath.Join(workDir, "pom.xml"))
		if found {
			rt.Strategy = seleniumStrategy(major, minor)
		} else {
			rt.Strategy = "unknown"
			dm.Warnings = append(dm.Warnings,
				"Selenium version could not be determined from pom.xml "+
					"(may use ${property}, BOM, or parent POM); runtime tool strategy is unknown")
		}
	case "pytest":
		major, minor, found := parseSeleniumVersionFromRequirements(filepath.Join(workDir, "requirements.txt"))
		if found {
			rt.Strategy = seleniumStrategy(major, minor)
		} else {
			rt.Strategy = "unknown"
			dm.Warnings = append(dm.Warnings,
				"Selenium version could not be determined from requirements.txt "+
					"(no literal selenium==x.y or selenium>=x.y found); runtime tool strategy is unknown")
		}
	default:
		rt.Strategy = "unknown"
	}

	return rt
}

func seleniumStrategy(major, minor int) string {
	if major > 4 || (major == 4 && minor >= 6) {
		return "selenium_manager"
	}
	return "expect_on_path"
}

// parseSeleniumVersion extracts the Selenium major.minor version from pom.xml.
// Pass 1: finds the <dependency> block containing selenium-java and reads its <version>.
// Pass 2: resolves one level of <properties> for common selenium.*version patterns.
// Returns found=false if the version cannot be determined (property refs, BOM, parent POM).
func parseSeleniumVersion(pomPath string) (major, minor int, found bool) {
	data, err := os.ReadFile(pomPath)
	if err != nil {
		return 0, 0, false
	}
	content := string(data)

	// Pass 1: find <dependency> block containing selenium-java and extract <version>
	depRe := regexp.MustCompile(`(?s)<dependency>(.*?)</dependency>`)
	versionRe := regexp.MustCompile(`<version>([^<]+)</version>`)
	for _, dep := range depRe.FindAllString(content, -1) {
		if strings.Contains(dep, "selenium-java") {
			if vm := versionRe.FindStringSubmatch(dep); len(vm) >= 2 {
				ver := strings.TrimSpace(vm[1])
				if !strings.HasPrefix(ver, "${") {
					return parseMajorMinor(ver)
				}
			}
		}
	}

	// Pass 2: resolve common <properties> pattern for selenium.*version
	propRe := regexp.MustCompile(`(?i)<([^>]*selenium[^>]*version[^>]*)>([^<$][^<]*)</`)
	if m := propRe.FindStringSubmatch(content); len(m) >= 3 {
		ver := strings.TrimSpace(m[2])
		return parseMajorMinor(ver)
	}

	return 0, 0, false
}

// parseSeleniumVersionFromRequirements parses requirements.txt for literal selenium pins.
// Matches lines like: selenium==4.8.0 or selenium>=4.6 (case-insensitive, no extras).
func parseSeleniumVersionFromRequirements(reqPath string) (major, minor int, found bool) {
	f, err := os.Open(reqPath)
	if err != nil {
		return 0, 0, false
	}
	defer f.Close()

	re := regexp.MustCompile(`(?i)^selenium(?:==|>=)(\d+)\.(\d+)`)
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if m := re.FindStringSubmatch(line); len(m) >= 3 {
			maj, e1 := strconv.Atoi(m[1])
			min, e2 := strconv.Atoi(m[2])
			if e1 == nil && e2 == nil {
				return maj, min, true
			}
		}
	}
	return 0, 0, false
}

// extractLiteralTag finds the content of <tagName>...</tagName>, returning false
// if the value is a Maven property reference (${...}).
func extractLiteralTag(content, tagName string) (string, bool) {
	re := regexp.MustCompile(`(?s)<` + regexp.QuoteMeta(tagName) + `>\s*([^<]+)\s*</` + regexp.QuoteMeta(tagName) + `>`)
	if m := re.FindStringSubmatch(content); len(m) >= 2 {
		ver := strings.TrimSpace(m[1])
		if !strings.HasPrefix(ver, "${") {
			return ver, true
		}
	}
	return "", false
}

// ParseMavenCompilerLevel returns the effective Java source/target level declared in pom.xml.
// Checks <properties> in priority order: maven.compiler.release → maven.compiler.source →
// maven.compiler.target, then falls back to maven-compiler-plugin <configuration>.
// Returns the minimum value found (the binding constraint) so that source=8/target=6 returns 6.
// Returns found=false for property references (${...}) or when nothing is declared.
func ParseMavenCompilerLevel(pomPath string) (level int, found bool) {
	data, err := os.ReadFile(pomPath)
	if err != nil {
		return 0, false
	}
	content := string(data)

	// Pass 1: <properties> block — release > source > target; take minimum of all found
	candidates := []string{"maven.compiler.release", "maven.compiler.source", "maven.compiler.target"}
	min, anyFound := 0, false
	for _, prop := range candidates {
		if ver, ok := extractLiteralTag(content, prop); ok {
			if n, ok2 := normaliseMavenLevel(ver); ok2 {
				if !anyFound || n < min {
					min = n
					anyFound = true
				}
			}
		}
	}
	if anyFound {
		return min, true
	}

	// Pass 2: maven-compiler-plugin <configuration>
	pluginRe := regexp.MustCompile(`(?s)maven-compiler-plugin.*?<configuration>(.*?)</configuration>`)
	if m := pluginRe.FindStringSubmatch(content); len(m) >= 2 {
		cfg := m[1]
		if ver, ok := extractLiteralTag(cfg, "release"); ok {
			if n, ok2 := normaliseMavenLevel(ver); ok2 {
				return n, true
			}
		}
		min, anyFound = 0, false
		for _, tag := range []string{"source", "target"} {
			if ver, ok := extractLiteralTag(cfg, tag); ok {
				if n, ok2 := normaliseMavenLevel(ver); ok2 {
					if !anyFound || n < min {
						min = n
						anyFound = true
					}
				}
			}
		}
		if anyFound {
			return min, true
		}
	}

	return 0, false
}

// normaliseMavenLevel converts "1.6" → 6, "1.7" → 7, "8" → 8, "11" → 11.
func normaliseMavenLevel(s string) (int, bool) {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "1.") {
		s = s[2:]
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 {
		return 0, false
	}
	return n, true
}

func parseMajorMinor(ver string) (major, minor int, found bool) {
	parts := strings.SplitN(ver, ".", 3)
	if len(parts) < 2 {
		return 0, 0, false
	}
	maj, e1 := strconv.Atoi(strings.TrimSpace(parts[0]))
	min, e2 := strconv.Atoi(strings.TrimSpace(parts[1]))
	if e1 != nil || e2 != nil {
		return 0, 0, false
	}
	return maj, min, true
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
