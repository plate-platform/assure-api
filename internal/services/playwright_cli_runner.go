package services

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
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

	// Resolve specFile to a path relative to repoDir if it is absolute.
	relSpec := specFile
	if filepath.IsAbs(specFile) {
		rel, err := filepath.Rel(repoDir, specFile)
		if err == nil && !strings.HasPrefix(rel, "..") {
			relSpec = rel
		}
	}

	args := []string{
		"playwright", "test",
		"--reporter", "list",
		"--timeout", "60000",
	}
	if relSpec != "" {
		args = append(args, relSpec)
	}
	if testTitle != "" {
		args = append(args, "--grep", testTitle)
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
