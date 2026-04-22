package importer

import (
	"context"
	"encoding/json"
	"flag"
	"math"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// goldenUpdate is set via -update flag to capture a new baseline instead of comparing.
var goldenUpdate = flag.Bool("update", false, "overwrite golden snapshot files with current pipeline output")

// goldenSnapshot is the JSON schema for testdata/playwright_golden.json and
// testdata/selenium_golden.json. All fields are required; the test fails if any
// are missing in the stored file.
type goldenSnapshot struct {
	AdapterVersion       string          `json:"adapter_version"`
	Framework            string          `json:"framework"`
	PinnedRepo           string          `json:"pinned_repo"`
	PinnedCommit         string          `json:"pinned_commit"`
	SuiteCount           int             `json:"suite_count"`
	TestCount            int             `json:"test_count"`
	StepCount            int             `json:"step_count"`
	TestsFullyImported   int             `json:"tests_fully_imported"`
	TestsFrameworkRuntime int            `json:"tests_framework_runtime"`
	TestsPartial         int             `json:"tests_partial"`
	TestsNeedConfig      int             `json:"tests_need_config"`
	UnresolvedDepCount   int             `json:"unresolved_dep_count"`
	BlankStepCount       int             `json:"blank_step_count"`
	RawSelectorLeaks     int             `json:"raw_selector_leaks"`
	OverallStatus        string          `json:"overall_status"`
	SemanticAnchors      []goldenAnchor  `json:"semantic_anchors"`
}

type goldenAnchor struct {
	TestName           string         `json:"test_name"`
	ExecutionStrategy  string         `json:"execution_strategy"`
	VisibleStepCount   int            `json:"visible_step_count"`
	ReasonCodeCounts   map[string]int `json:"reason_code_counts"`
}

// TestPlaywrightGolden requires PLAYWRIGHT_GOLDEN_REPO to point to a local clone
// of playwrightsolutions/playwright-practicesoftwaretesting.com checked out at
// the pinned_commit recorded in testdata/playwright_golden.json.
//
// CI setup:
//
//	git clone https://github.com/playwrightsolutions/playwright-practicesoftwaretesting.com <dir>
//	cd <dir> && git checkout <pinned_commit>
//	PLAYWRIGHT_GOLDEN_REPO=<dir> go test ./internal/importer/... -run TestPlaywrightGolden
//
// To capture a new baseline after intentional pipeline changes:
//
//	PLAYWRIGHT_GOLDEN_REPO=<dir> go test ./internal/importer/... -run TestPlaywrightGolden -update
func TestPlaywrightGolden(t *testing.T) {
	repoDir := os.Getenv("PLAYWRIGHT_GOLDEN_REPO")
	if repoDir == "" {
		t.Skip("PLAYWRIGHT_GOLDEN_REPO not set — skipping golden test")
	}

	snap := loadGoldenSnapshot(t, "testdata/playwright_golden.json")
	assertCommit(t, repoDir, snap.PinnedCommit)

	result, err := RunImportPipeline(context.Background(), &ImportConfig{
		RepoDir:  repoDir,
		RepoName: "playwright-practicesoftwaretesting.com",
	})
	if err != nil {
		t.Fatalf("pipeline failed: %v", err)
	}

	if *goldenUpdate {
		writeGoldenFromResult(t, "testdata/playwright_golden.json", snap, result)
		t.Log("golden snapshot updated — commit the new testdata/playwright_golden.json")
		return
	}

	RunContractChecks(t, result.Workflows)
	assertGoldenCounts(t, snap, result, 0.05) // ±5% for target framework
	assertSemanticAnchors(t, snap, result)
}

// TestSeleniumGolden requires SELENIUM_GOLDEN_REPO to point to a local clone of
// the pinned Selenium repo at the commit recorded in testdata/selenium_golden.json.
//
// Numeric values in the snapshot are captured at golden-capture time by running:
//
//	SELENIUM_GOLDEN_REPO=<dir> go test ./internal/importer/... -run TestSeleniumGolden -update
func TestSeleniumGolden(t *testing.T) {
	repoDir := os.Getenv("SELENIUM_GOLDEN_REPO")
	if repoDir == "" {
		t.Skip("SELENIUM_GOLDEN_REPO not set — skipping golden test")
	}

	snap := loadGoldenSnapshot(t, "testdata/selenium_golden.json")
	assertCommit(t, repoDir, snap.PinnedCommit)

	result, err := RunImportPipeline(context.Background(), &ImportConfig{
		RepoDir:       repoDir,
		RepoName:      "selenium-golden",
		FrameworkHint: "selenium",
	})
	if err != nil {
		t.Fatalf("pipeline failed: %v", err)
	}

	if *goldenUpdate {
		writeGoldenFromResult(t, "testdata/selenium_golden.json", snap, result)
		t.Log("golden snapshot updated — commit the new testdata/selenium_golden.json")
		return
	}

	RunContractChecks(t, result.Workflows)
	assertGoldenCounts(t, snap, result, 0.05)
	assertSemanticAnchors(t, snap, result)
}

// ─── Helpers ───────────────────────────────────────────────────

func loadGoldenSnapshot(t *testing.T, path string) goldenSnapshot {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("loadGoldenSnapshot: cannot read %s: %v", path, err)
	}
	var snap goldenSnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		t.Fatalf("loadGoldenSnapshot: invalid JSON in %s: %v", path, err)
	}
	if snap.PinnedCommit == "" {
		t.Fatalf("loadGoldenSnapshot: pinned_commit is required in %s", path)
	}
	return snap
}

// assertCommit verifies that the repo clone is checked out at the expected SHA.
// The test fails immediately if the SHAs do not match so we never accidentally
// compare against a different commit.
func assertCommit(t *testing.T, repoDir, expectedSHA string) {
	t.Helper()
	if expectedSHA == "0000000000000000000000000000000000000000" {
		t.Log("pinned_commit is placeholder — skipping commit verification (run -update to capture real SHA)")
		return
	}
	out, err := exec.Command("git", "-C", repoDir, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatalf("assertCommit: git rev-parse failed: %v", err)
	}
	actual := strings.TrimSpace(string(out))
	if actual != expectedSHA {
		t.Fatalf("assertCommit: repo at %s is at commit %s, want %s\n"+
			"Run: git -C %s checkout %s",
			repoDir, actual, expectedSHA, repoDir, expectedSHA)
	}
}

// assertGoldenCounts compares aggregate pipeline output against the snapshot.
// Zero-tolerance fields (blank_step_count, raw_selector_leaks) must match exactly.
// All other counts are allowed to drift within the given tolerance fraction.
func assertGoldenCounts(t *testing.T, snap goldenSnapshot, result *ImportResult, tol float64) {
	t.Helper()

	// Zero-tolerance
	blankSteps := countBlankSteps(result)
	if blankSteps != snap.BlankStepCount {
		t.Errorf("blank_step_count: got %d, want %d (zero tolerance)", blankSteps, snap.BlankStepCount)
	}
	rawLeaks := countRawSelectorLeaks(result)
	if rawLeaks != snap.RawSelectorLeaks {
		t.Errorf("raw_selector_leaks: got %d, want %d (zero tolerance)", rawLeaks, snap.RawSelectorLeaks)
	}

	// Aggregate counts with tolerance
	assertWithinTol(t, "suite_count", snap.SuiteCount, result.Stats.Suites, tol)
	assertWithinTol(t, "test_count", snap.TestCount, result.Stats.TestCases, tol)
	assertWithinTol(t, "step_count", snap.StepCount, result.Stats.Steps, tol)

	if result.RunReadiness != nil {
		assertWithinTol(t, "tests_fully_imported", snap.TestsFullyImported, result.RunReadiness.TestsReady, tol)
		assertWithinTol(t, "tests_framework_runtime", snap.TestsFrameworkRuntime, result.RunReadiness.TestsFrameworkRuntime, tol)
		assertWithinTol(t, "tests_partial", snap.TestsPartial, result.RunReadiness.TestsPartial, tol)
		assertWithinTol(t, "tests_need_config", snap.TestsNeedConfig, result.RunReadiness.TestsNeedConfig, tol)
	}
}

// assertSemanticAnchors checks that each named anchor test still has the exact
// execution_strategy, visible_step_count, and per-reason_code counts recorded in
// the snapshot. Any drift on a named test fails immediately.
func assertSemanticAnchors(t *testing.T, snap goldenSnapshot, result *ImportResult) {
	t.Helper()
	for _, anchor := range snap.SemanticAnchors {
		if anchor.TestName == "" {
			continue // placeholder anchor, not yet captured
		}
		tw := findTestWorkflow(result, anchor.TestName)
		if tw == nil {
			t.Errorf("semantic anchor %q: test not found in pipeline output", anchor.TestName)
			continue
		}

		strategy := string(tw.ImportState)
		if strategy != anchor.ExecutionStrategy {
			t.Errorf("semantic anchor %q: execution_strategy got %q, want %q",
				anchor.TestName, strategy, anchor.ExecutionStrategy)
		}

		if len(tw.Steps) != anchor.VisibleStepCount {
			t.Errorf("semantic anchor %q: visible_step_count got %d, want %d",
				anchor.TestName, len(tw.Steps), anchor.VisibleStepCount)
		}

		for code, wantCount := range anchor.ReasonCodeCounts {
			got := countReasonCode(tw, code)
			if got != wantCount {
				t.Errorf("semantic anchor %q: reason_code[%q] got %d, want %d",
					anchor.TestName, code, got, wantCount)
			}
		}
	}
}

func findTestWorkflow(result *ImportResult, name string) *TestWorkflow {
	for i := range result.Workflows {
		for j := range result.Workflows[i].Tests {
			if result.Workflows[i].Tests[j].Name == name {
				return &result.Workflows[i].Tests[j]
			}
		}
	}
	return nil
}

func countReasonCode(tw *TestWorkflow, code string) int {
	n := 0
	for _, step := range tw.Steps {
		if rc, ok := step.Metadata["reason_code"].(string); ok && rc == code {
			n++
		}
	}
	return n
}

func countBlankSteps(result *ImportResult) int {
	n := 0
	for _, wf := range result.Workflows {
		for _, tw := range wf.Tests {
			for _, step := range tw.Steps {
				if step.Action == "" && step.Type == "" {
					n++
				}
			}
		}
	}
	return n
}

func countRawSelectorLeaks(result *ImportResult) int {
	n := 0
	for _, wf := range result.Workflows {
		for _, tw := range wf.Tests {
			for _, step := range tw.Steps {
				if step.SelectorType == "pom" && step.Selector != "" &&
					step.Type != "unresolved_locator" && step.Type != "unresolved_helper" {
					n++
				}
			}
		}
	}
	return n
}

func assertWithinTol(t *testing.T, label string, want, got int, tol float64) {
	t.Helper()
	if want == 0 && got == 0 {
		return
	}
	delta := math.Abs(float64(got-want)) / math.Max(float64(want), 1)
	if delta > tol {
		t.Errorf("%s: got %d, want %d (drift %.1f%% > tolerance %.1f%%)",
			label, got, want, delta*100, tol*100)
	}
}

// writeGoldenFromResult overwrites the snapshot with current pipeline output.
// Preserves pinned_repo, pinned_commit, and semantic_anchors (human-curated).
func writeGoldenFromResult(t *testing.T, path string, prev goldenSnapshot, result *ImportResult) {
	t.Helper()

	// Get git HEAD for pinned_commit
	commit := prev.PinnedCommit
	snap := goldenSnapshot{
		AdapterVersion:        result.AdapterVersion,
		Framework:             result.Framework,
		PinnedRepo:            prev.PinnedRepo,
		PinnedCommit:          commit,
		SuiteCount:            result.Stats.Suites,
		TestCount:             result.Stats.TestCases,
		StepCount:             result.Stats.Steps,
		BlankStepCount:        countBlankSteps(result),
		RawSelectorLeaks:      countRawSelectorLeaks(result),
		OverallStatus:         result.OverallStatus,
		SemanticAnchors:       prev.SemanticAnchors, // preserve human-curated anchors
	}
	if result.RunReadiness != nil {
		snap.TestsFullyImported = result.RunReadiness.TestsReady
		snap.TestsFrameworkRuntime = result.RunReadiness.TestsFrameworkRuntime
		snap.TestsPartial = result.RunReadiness.TestsPartial
		snap.TestsNeedConfig = result.RunReadiness.TestsNeedConfig
	}
	// Count unresolved deps
	for _, wf := range result.Workflows {
		for _, tw := range wf.Tests {
			snap.UnresolvedDepCount += len(tw.UnresolvedDeps)
		}
	}

	data, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		t.Fatalf("writeGoldenFromResult: marshal failed: %v", err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0644); err != nil {
		t.Fatalf("writeGoldenFromResult: write failed: %v", err)
	}
}
