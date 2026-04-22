package importer

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// PlaywrightAdapter implements FrameworkAdapter for Playwright TypeScript/JavaScript repos.
type PlaywrightAdapter struct{}

func (a *PlaywrightAdapter) Name() string    { return "playwright" }
func (a *PlaywrightAdapter) Version() string { return PlaywrightAdapterVersion }

// Detect returns:
//   - 0.95 if playwright.config.ts/js/mts is present AND @playwright/test is in package.json
//   - 0.70 if only one of the two signals is present
//   - 0.50 if only .spec.ts/.spec.js files are found with no other signal
//   - 0.00 if none of the above match
func (a *PlaywrightAdapter) Detect(repoDir string) (float64, bool) {
	hasConfig := fileExists(filepath.Join(repoDir, "playwright.config.ts")) ||
		fileExists(filepath.Join(repoDir, "playwright.config.js")) ||
		fileExists(filepath.Join(repoDir, "playwright.config.mts"))
	hasPkg := hasDependency(repoDir, "@playwright/test")

	switch {
	case hasConfig && hasPkg:
		return 0.95, true
	case hasConfig || hasPkg:
		return 0.70, true
	case hasSpecFiles(repoDir, ".spec.ts") || hasSpecFiles(repoDir, ".spec.js"):
		return 0.50, true
	}
	return 0.0, false
}

// Scan calls the existing ScanRepository (which is Playwright-aware) and wraps its
// output with the adapter version and capabilities. FallbackRuntimeCmd is derived
// from what is found in the repo at scan time — not hardcoded.
func (a *PlaywrightAdapter) Scan(repoDir string) (*FileIndex, AdapterCapabilities, []string) {
	index, warnings := ScanRepository(repoDir)
	index.AdapterVersion = a.Version()
	caps := AdapterCapabilities{
		NativeDOMReplay:          true,
		FixtureLifecycle:         true,
		NetworkMockSupport:       true,
		MultiContextSupport:      true,
		FallbackRuntimeSupported: true,
		FallbackRuntimeCmd:       detectPlaywrightRunCmd(repoDir),
		PageObjectResolution:     true,
		WaitStrategyAwareness:    true,
	}
	return index, caps, warnings
}

// NetworkRouteActions returns the Playwright network interception API names.
// Moved here from the hardcoded map in workflow_builder.go.
func (a *PlaywrightAdapter) NetworkRouteActions() map[string]string {
	return map[string]string{
		"set_route_handler":    "page.route()",
		"route_from_har":       "page.routeFromHAR()",
		"remove_route_handler": "page.unroute()",
		"wait_for_response":    "page.waitForResponse()",
		"wait_for_request":     "page.waitForRequest()",
		"context_dispose":      "context.dispose()",
		"route_fulfill":        "route.fulfill()",
		"route_abort":          "route.abort()",
		"route_continue":       "route.continue()",
		"route_fetch":          "route.fetch()",
		"request_fetch":        "page.request.fetch()",
	}
}

// FrameworkRuntimeActions returns Playwright APIs that require the CLI to execute.
// Moved here from the hardcoded map in workflow_builder.go.
func (a *PlaywrightAdapter) FrameworkRuntimeActions() map[string]string {
	return map[string]string{
		"new_page_in_context":   "context.newPage() [multi-context]",
		"new_browser_context":   "browser.newContext() [browser context control]",
		"evaluate_complex":      "locator.evaluate() [complex fn or XPath selector]",
		"repo_runtime_required": "helper() [runs via Playwright CLI repo runtime]",
	}
}

// IsBrowserBuiltin returns true when the method name is a Playwright built-in
// (BrowserContext / Page / Locator) rather than a user-defined fixture.
func (a *PlaywrightAdapter) IsBrowserBuiltin(method string) bool {
	builtins := map[string]bool{
		"newPage":         true,
		"newContext":      true,
		"locator":         true,
		"evaluate":        true,
		"evaluateHandle":  true,
		"waitForSelector": true,
		"waitForResponse": true,
		"waitForRequest":  true,
		"waitForEvent":    true,
		"route":           true,
		"unroute":         true,
		"close":           true,
		"reload":          true,
	}
	return builtins[method]
}

// detectPlaywrightRunCmd returns the correct CLI invocation for this specific repo.
// It checks for a custom test script in package.json before falling back to the
// bare package-manager invocation.
//
// Examples:
//
//	package.json scripts.test == "playwright test"  → "npm test"
//	package.json scripts.e2e  == "playwright test"  → "npm run e2e"
//	yarn.lock present                               → "yarn playwright test"
//	pnpm-lock.yaml present                          → "pnpm exec playwright test"
//	fallback                                        → "npx playwright test"
func detectPlaywrightRunCmd(repoDir string) string {
	data, err := os.ReadFile(filepath.Join(repoDir, "package.json"))
	if err != nil {
		return "npx playwright test"
	}
	var pkg struct {
		Scripts map[string]string `json:"scripts"`
	}
	if err := json.Unmarshal(data, &pkg); err != nil {
		return "npx playwright test"
	}

	// Look for a named script whose command invokes playwright test.
	for _, scriptName := range []string{"test", "e2e", "e2e:test", "playwright"} {
		cmd, ok := pkg.Scripts[scriptName]
		if !ok {
			continue
		}
		if strings.Contains(strings.ToLower(cmd), "playwright") {
			if fileExists(filepath.Join(repoDir, "yarn.lock")) {
				if scriptName == "test" {
					return "yarn test"
				}
				return "yarn " + scriptName
			}
			if fileExists(filepath.Join(repoDir, "pnpm-lock.yaml")) {
				if scriptName == "test" {
					return "pnpm test"
				}
				return "pnpm run " + scriptName
			}
			if scriptName == "test" {
				return "npm test"
			}
			return "npm run " + scriptName
		}
	}

	// No custom script found — bare invocation via the repo's package manager.
	if fileExists(filepath.Join(repoDir, "yarn.lock")) {
		return "yarn playwright test"
	}
	if fileExists(filepath.Join(repoDir, "pnpm-lock.yaml")) {
		return "pnpm exec playwright test"
	}
	return "npx playwright test"
}

// ─── Shared detection helpers (used by both adapters) ──────────

// fileExists returns true if the path exists (file or directory).
func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// hasDependency checks package.json dependencies and devDependencies for pkg.
func hasDependency(repoDir, pkg string) bool {
	data, err := os.ReadFile(filepath.Join(repoDir, "package.json"))
	if err != nil {
		return false
	}
	var pkgJSON struct {
		Dependencies    map[string]string `json:"dependencies"`
		DevDependencies map[string]string `json:"devDependencies"`
	}
	if err := json.Unmarshal(data, &pkgJSON); err != nil {
		return false
	}
	_, inDeps := pkgJSON.Dependencies[pkg]
	_, inDev := pkgJSON.DevDependencies[pkg]
	return inDeps || inDev
}

// hasSpecFiles returns true if any file in the repo tree has the given suffix.
func hasSpecFiles(repoDir, suffix string) bool {
	found := false
	_ = filepath.Walk(repoDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || found {
			return nil
		}
		if !info.IsDir() && strings.HasSuffix(info.Name(), suffix) {
			found = true
		}
		return nil
	})
	return found
}
