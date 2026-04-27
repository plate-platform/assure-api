package services

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/plate-platform/assure-api/internal/models"
)

// PlaywrightCLIRunner executes Playwright tests by delegating to the original
// repo's Playwright CLI. Used when native translation is incomplete — this is
// the "repo runtime mode" that gives full parity with `npx playwright test`.
//
// Contract: if a test can run with npx playwright test in VS Code, it can run
// here. No custom step extraction needed — we just run the original test.
type PlaywrightCLIRunner struct {
	// npxCmd is the command to invoke npx (defaults to "npx").
	npxCmd string
}

// NewPlaywrightCLIRunner creates a runner that uses npx to invoke Playwright.
func NewPlaywrightCLIRunner() *PlaywrightCLIRunner {
	return &PlaywrightCLIRunner{npxCmd: "npx"}
}

// PlaywrightCLIResult holds the outcome of a CLI test run.
type PlaywrightCLIResult struct {
	Passed bool
	Output string // combined stdout+stderr from the Playwright run
}

// RunTest runs a single Playwright test by its title using the repo's own
// playwright.config.ts. repoDir must be the Playwright project root (where
// playwright.config.ts lives). specFile is the path to the spec (absolute or
// relative to repoDir). testTitle is passed to --grep to select the test.
//
// The command issued is equivalent to:
//
//	npx playwright test <specFile> --grep "<testTitle>" --reporter list
func (r *PlaywrightCLIRunner) RunTest(ctx context.Context, repoDir, specFile, testTitle string) (*PlaywrightCLIResult, error) {
	if repoDir == "" {
		return nil, fmt.Errorf("playwright_cli: repo_dir not set — cannot run test via Playwright CLI")
	}

	// 1. Install npm dependencies if @playwright/test is not present.
	pwModDir := filepath.Join(repoDir, "node_modules", "@playwright", "test")
	if _, statErr := os.Stat(pwModDir); statErr != nil {
		fmt.Printf("🎭 Playwright CLI: running npm install in %s\n", repoDir)
		npmInstall := exec.CommandContext(ctx, "npm", "install", "--prefer-offline")
		npmInstall.Dir = repoDir
		var installBuf bytes.Buffer
		npmInstall.Stdout = &installBuf
		npmInstall.Stderr = &installBuf
		if installErr := npmInstall.Run(); installErr != nil {
			return nil, fmt.Errorf("npm install failed in %s: %w\n%s", repoDir, installErr, installBuf.String())
		}
		fmt.Printf("🎭 npm install complete\n")

		// @playwright/test may not be in the project's package.json (e.g. the project
		// inherits it from a monorepo root). Install it explicitly if still absent.
		if _, statErr2 := os.Stat(pwModDir); statErr2 != nil {
			fmt.Printf("🎭 Playwright CLI: @playwright/test not in package.json — installing explicitly\n")
			npmAddPW := exec.CommandContext(ctx, "npm", "install", "--save-dev", "@playwright/test")
			npmAddPW.Dir = repoDir
			var addBuf bytes.Buffer
			npmAddPW.Stdout = &addBuf
			npmAddPW.Stderr = &addBuf
			if addErr := npmAddPW.Run(); addErr != nil {
				return nil, fmt.Errorf("npm install @playwright/test failed in %s: %w\n%s", repoDir, addErr, addBuf.String())
			}
			fmt.Printf("🎭 @playwright/test installed\n")
		}
	}

	// 2. Ensure Chromium browser binaries are installed.
	// Browser binaries live in the shared Playwright cache (~/.cache/ms-playwright),
	// not inside node_modules. We track installation with a version-aware marker so
	// it re-runs automatically after Playwright upgrades.
	//
	// The marker name encodes a hash of package-lock.json (or package.json as
	// fallback) so that upgrading @playwright/test invalidates the old marker.
	markerVersion := playwrightLockHash(repoDir)
	markerPath := filepath.Join(repoDir, ".assure", "browsers_ready_"+markerVersion)
	if _, statErr := os.Stat(markerPath); statErr != nil {
		fmt.Printf("🎭 Playwright CLI: installing Chromium browser binaries (lock hash %s)\n", markerVersion)
		pwInstall := exec.CommandContext(ctx, r.npxCmd, "playwright", "install", "chromium")
		pwInstall.Dir = repoDir
		var pwBuf bytes.Buffer
		pwInstall.Stdout = &pwBuf
		pwInstall.Stderr = &pwBuf
		if pwErr := pwInstall.Run(); pwErr != nil {
			return nil, fmt.Errorf("playwright install chromium failed: %w\n%s", pwErr, pwBuf.String())
		}
		_ = os.MkdirAll(filepath.Dir(markerPath), 0755)
		_ = os.WriteFile(markerPath, []byte("ok"), 0644)
		fmt.Printf("🎭 Chromium installed\n")
	}

	// 3. Resolve specFile to a path relative to repoDir if it is absolute.
	relSpec := specFile
	if filepath.IsAbs(specFile) {
		rel, err := filepath.Rel(repoDir, specFile)
		if err == nil && !strings.HasPrefix(rel, "..") {
			relSpec = rel
		}
	}

	// 4. Run the test. Restrict to Chromium only (--project=chromium) and
	// disable project dependencies/teardown (--no-deps) so we only execute
	// exactly the selected test without side-effects from config setup projects.
	// The --grep pattern is anchored so partial title matches are excluded.
	args := []string{
		"playwright", "test",
		"--project", "chromium",
		"--no-deps",
		"--reporter", "list",
		"--timeout", "60000",
	}
	if relSpec != "" {
		args = append(args, relSpec)
	}
	if testTitle != "" {
		// QuoteMeta escapes special regex chars for a literal substring match.
		// No ^ anchor — Playwright matches against the full title including
		// the describe block prefix (e.g. "Item › should allow me to edit an item").
		// Anchor only the end so "foo bar" doesn't match "foo bar baz".
		args = append(args, "--grep", regexp.QuoteMeta(testTitle)+"$")
	}

	cmd := exec.CommandContext(ctx, r.npxCmd, args...)
	cmd.Dir = repoDir

	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf

	err := cmd.Run()
	output := buf.String()

	if err != nil {
		// Non-zero exit = test failure (not a runner error).
		return &PlaywrightCLIResult{Passed: false, Output: output}, nil
	}
	return &PlaywrightCLIResult{Passed: true, Output: output}, nil
}

// playwrightLockHash returns an 8-char hex hash of package-lock.json (or
// package.json as fallback). Used to version-stamp the browser bootstrap
// marker so upgrades to @playwright/test trigger a fresh browser install.
func playwrightLockHash(repoDir string) string {
	for _, name := range []string{"package-lock.json", "pnpm-lock.yaml", "yarn.lock", "package.json"} {
		data, err := os.ReadFile(filepath.Join(repoDir, name))
		if err == nil {
			sum := sha256.Sum256(data)
			return hex.EncodeToString(sum[:])[:8]
		}
	}
	return "default"
}

// IsAvailable checks whether npx and @playwright/test are accessible in the
// given repoDir. Returns nil if available, an error with a hint otherwise.
func (r *PlaywrightCLIRunner) IsAvailable(repoDir string) error {
	cmd := exec.Command(r.npxCmd, "playwright", "--version")
	cmd.Dir = repoDir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("playwright_cli: npx playwright not available in %s: %w (output: %s)", repoDir, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// extractCLIFailureReason pulls the most useful failure lines from Playwright CLI
// output — error messages, assertion failures, and the final summary line.
// Falls back to the last 20 lines if no known patterns are found.
func extractCLIFailureReason(output string) string {
	if output == "" {
		return "Playwright CLI returned no output"
	}
	lines := strings.Split(output, "\n")
	var relevant []string
	for _, l := range lines {
		tl := strings.TrimSpace(l)
		if strings.HasPrefix(tl, "Error:") ||
			strings.HasPrefix(tl, "expect(") ||
			strings.HasPrefix(tl, "✘") ||
			strings.HasPrefix(tl, "×") ||
			strings.HasPrefix(tl, "FAILED") ||
			strings.Contains(tl, "Expected") ||
			strings.Contains(tl, "Received") ||
			strings.Contains(tl, "TimeoutError") ||
			strings.Contains(tl, "failed") && strings.Contains(tl, "test") {
			relevant = append(relevant, l)
		}
	}
	if len(relevant) > 0 {
		// Cap to 30 lines to avoid overwhelming the UI
		if len(relevant) > 30 {
			relevant = relevant[:30]
		}
		return strings.Join(relevant, "\n")
	}
	// Fallback: last 20 lines
	if len(lines) > 20 {
		lines = lines[len(lines)-20:]
	}
	return strings.Join(lines, "\n")
}

// repoRuntimeProvenance scans steps for the first framework_runtime_required step
// that has both repo_dir and spec_file metadata, and returns (repoDir, specFile, true).
// Matches all framework_runtime_required capabilities (repo_runtime_required,
// complex_assertion, context_dependent) — all need the full Playwright runtime.
// Used by ExecuteTestCase to decide whether to delegate the whole test to the CLI.
func repoRuntimeProvenance(steps []models.TestStep) (repoDir, specFile string, found bool) {
	for _, s := range steps {
		if s.Type != "framework_runtime_required" {
			continue
		}
		rd, _ := s.Metadata["repo_dir"].(string)
		sf, _ := s.Metadata["spec_file"].(string)
		if rd != "" && sf != "" {
			return rd, sf, true
		}
	}
	return "", "", false
}
