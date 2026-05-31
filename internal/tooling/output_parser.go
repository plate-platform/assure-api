package tooling

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ─── Playwright JSON Report ─────────────────────────────────────────────────

type pwReport struct {
	Suites []pwSuite `json:"suites"`
}

type pwSuite struct {
	Title  string    `json:"title"`
	File   string    `json:"file"`
	Suites []pwSuite `json:"suites"`
	Specs  []pwSpec  `json:"specs"`
}

type pwSpec struct {
	Title  string   `json:"title"`
	Ok     bool     `json:"ok"`
	File   string   `json:"file"`
	Line   int      `json:"line"`
	Tests  []pwTest `json:"tests"`
}

type pwTest struct {
	Status  string     `json:"status"` // "expected" | "unexpected" | "skipped" | "flaky"
	Results []pwResult `json:"results"`
}

type pwResult struct {
	Status string   `json:"status"` // "passed" | "failed" | "timedOut" | "skipped" | "interrupted"
	Error  *pwError `json:"error"`
	Retry  int      `json:"retry"`
}

type pwError struct {
	Message string `json:"message"`
}

// ParsePlaywrightReport reads a Playwright JSON report file and returns step entries
// in the format expected by the UI step table (run.results.steps).
func ParsePlaywrightReport(reportPath string) ([]map[string]interface{}, error) {
	data, err := os.ReadFile(reportPath)
	if err != nil {
		return nil, err
	}
	var report pwReport
	if err := json.Unmarshal(data, &report); err != nil {
		return nil, err
	}

	var steps []map[string]interface{}
	stepNum := 1
	walkPWSuites(report.Suites, "", &steps, &stepNum)
	return steps, nil
}

// ─── Assure per-action step report ──────────────────────────────────────────
//
// Written by the bundled assure-steps-reporter.cjs in generated workspaces. It
// captures the test.step() wrappers the generator emits around each native
// action, giving per-action status instead of one row per spec.

type assureStepsReport struct {
	Tests []assureStepsTest `json:"tests"`
}

type assureStepsTest struct {
	Title  string            `json:"title"`
	File   string            `json:"file"`
	Status string            `json:"status"` // playwright result status: passed|failed|timedOut|skipped|interrupted
	Error  string            `json:"error"`
	Steps  []assureStepEntry `json:"steps"`
}

type assureStepEntry struct {
	Title    string `json:"title"`
	Status   string `json:"status"` // passed | failed
	Duration int    `json:"duration"`
	Error    string `json:"error"`
}

// ParsePlaywrightStepsReport reads the assure step reporter's output and returns
// one UI step per native action (flat), in the same map shape as
// ParsePlaywrightReport. When a test failed but no individual step captured the
// failure (e.g. a hung action whose step never ended), a synthetic failed row is
// appended so the failure stays visible.
func ParsePlaywrightStepsReport(reportPath string) ([]map[string]interface{}, error) {
	data, err := os.ReadFile(reportPath)
	if err != nil {
		return nil, err
	}
	var rep assureStepsReport
	if err := json.Unmarshal(data, &rep); err != nil {
		return nil, err
	}

	var steps []map[string]interface{}
	n := 0
	for _, t := range rep.Tests {
		anyFailed := false
		for _, s := range t.Steps {
			n++
			status := s.Status
			if status == "" {
				status = "passed"
			}
			if status == "failed" {
				anyFailed = true
			}
			desc := s.Title
			if t.Title != "" {
				desc = t.Title + " › " + s.Title
			}
			step := map[string]interface{}{
				"step_number": n,
				"type":        "step",
				"action":      "step",
				"description": desc,
				"status":      status,
				"metadata":    map[string]interface{}{"source_file": t.File},
			}
			if s.Error != "" {
				step["error"] = s.Error
			}
			steps = append(steps, step)
		}

		testFailed := t.Status == "failed" || t.Status == "timedOut" || t.Status == "interrupted"
		if testFailed && !anyFailed {
			n++
			msg := t.Error
			if msg == "" {
				msg = "Test " + t.Status
			}
			steps = append(steps, map[string]interface{}{
				"step_number": n,
				"type":        "step",
				"action":      "step",
				"description": t.Title + " › (test " + t.Status + ")",
				"status":      "failed",
				"metadata":    map[string]interface{}{"source_file": t.File},
				"error":       msg,
			})
		}
	}
	return steps, nil
}

func walkPWSuites(suites []pwSuite, parentTitle string, steps *[]map[string]interface{}, stepNum *int) {
	for _, suite := range suites {
		// Build display title for this suite level.
		title := suite.Title
		// Non-file suites (describe blocks) extend the parent breadcrumb.
		if parentTitle != "" && suite.File == "" {
			title = parentTitle + " › " + suite.Title
		}
		walkPWSuites(suite.Suites, title, steps, stepNum)
		for _, spec := range suite.Specs {
			step := buildPWStep(spec, title, stepNum)
			*steps = append(*steps, step)
			(*stepNum)++
		}
	}
}

func buildPWStep(spec pwSpec, suiteTitle string, stepNum *int) map[string]interface{} {
	status := "passed"
	errorMsg := ""

	if !spec.Ok {
		status = "failed"
	}

	// Check skipped: all tests are skipped.
	if len(spec.Tests) > 0 {
		allSkipped := true
		for _, t := range spec.Tests {
			if t.Status != "skipped" {
				allSkipped = false
			}
		}
		if allSkipped {
			status = "skipped"
		}

		// Grab error from the last result of any test (after retries).
		for _, t := range spec.Tests {
			if len(t.Results) > 0 {
				last := t.Results[len(t.Results)-1]
				if last.Error != nil && last.Error.Message != "" {
					errorMsg = last.Error.Message
					if len(errorMsg) > 800 {
						errorMsg = errorMsg[:800] + "…"
					}
				}
			}
		}
	}

	sourceFile := spec.File
	if spec.Line > 0 {
		sourceFile = fmt.Sprintf("%s:%d", sourceFile, spec.Line)
	}

	// Full description: "Suite › test name"
	description := spec.Title
	if suiteTitle != "" && !strings.HasSuffix(suiteTitle, spec.Title) {
		description = suiteTitle + " › " + spec.Title
	}

	step := map[string]interface{}{
		"step_number": *stepNum,
		"type":        "test",
		"action":      "test",
		"description": description,
		"status":      status,
		"metadata": map[string]interface{}{
			"source_file": sourceFile,
		},
	}
	if errorMsg != "" {
		step["error"] = errorMsg
	}
	return step
}

// ─── Maven Surefire / Gradle JUnit XML ─────────────────────────────────────

type surefireTestSuite struct {
	XMLName   xml.Name           `xml:"testsuite"`
	Name      string             `xml:"name,attr"`
	TestCases []surefireTestCase `xml:"testcase"`
}

type surefireTestCase struct {
	Name      string  `xml:"name,attr"`
	ClassName string  `xml:"classname,attr"`
	Time      float64 `xml:"time,attr"`
	Failure   *struct {
		Message string `xml:"message,attr"`
		Content string `xml:",chardata"`
	} `xml:"failure"`
	Error *struct {
		Message string `xml:"message,attr"`
		Content string `xml:",chardata"`
	} `xml:"error"`
	Skipped *struct{} `xml:"skipped"`
}

// ParseMavenSurefireReports reads JUnit XML reports from target/surefire-reports/.
func ParseMavenSurefireReports(workDir string) ([]map[string]interface{}, error) {
	return parseJUnitXMLDir(filepath.Join(workDir, "target", "surefire-reports"), "TEST-")
}

// ParseGradleTestResults reads JUnit XML reports from build/test-results/test/.
func ParseGradleTestResults(workDir string) ([]map[string]interface{}, error) {
	return parseJUnitXMLDir(filepath.Join(workDir, "build", "test-results", "test"), "")
}

func parseJUnitXMLDir(dir, prefix string) ([]map[string]interface{}, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}

	var steps []map[string]interface{}
	stepNum := 1

	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".xml" {
			continue
		}
		if prefix != "" && !strings.HasPrefix(entry.Name(), prefix) {
			continue
		}

		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			continue
		}

		var suite surefireTestSuite
		if err := xml.Unmarshal(data, &suite); err != nil {
			continue
		}

		for _, tc := range suite.TestCases {
			status := "passed"
			errorMsg := ""

			switch {
			case tc.Skipped != nil:
				status = "skipped"
			case tc.Failure != nil:
				status = "failed"
				errorMsg = tc.Failure.Message
				if errorMsg == "" {
					errorMsg = strings.TrimSpace(tc.Failure.Content)
				}
			case tc.Error != nil:
				status = "failed"
				errorMsg = tc.Error.Message
				if errorMsg == "" {
					errorMsg = strings.TrimSpace(tc.Error.Content)
				}
			}

			if len(errorMsg) > 800 {
				errorMsg = errorMsg[:800] + "…"
			}

			// Use class simple name as source_file
			sourceFile := tc.ClassName
			if parts := strings.Split(sourceFile, "."); len(parts) > 0 {
				sourceFile = parts[len(parts)-1]
			}

			step := map[string]interface{}{
				"step_number": stepNum,
				"type":        "test",
				"action":      "test",
				"description": tc.Name,
				"status":      status,
				"metadata": map[string]interface{}{
					"source_file": sourceFile,
					"suite":       suite.Name,
				},
			}
			if errorMsg != "" {
				step["error"] = errorMsg
			}
			steps = append(steps, step)
			stepNum++
		}
	}

	return steps, nil
}

// ─── Playwright text-output fallback ───────────────────────────────────────

// ParsePlaywrightTextOutput parses the raw terminal output lines as a fallback
// when the JSON report file is not available. Extracts ✓/✗ lines and the
// summary section at the end.
func ParsePlaywrightTextOutput(lines []string) []map[string]interface{} {
	var steps []map[string]interface{}
	stepNum := 1

	// Pass 1: scan for ✓/✗ per-test lines
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		var status string
		if strings.HasPrefix(trimmed, "✓") || strings.HasPrefix(trimmed, "✔") {
			status = "passed"
		} else if strings.HasPrefix(trimmed, "✗") || strings.HasPrefix(trimmed, "✘") || strings.HasPrefix(trimmed, "×") {
			status = "failed"
		} else {
			continue
		}

		// Strip the checkmark and leading number
		rest := strings.TrimLeft(trimmed[3:], " ")
		// rest looks like: "1 [chromium] › tests/home.spec.ts:10:5 › Suite › Test Name (1.2s)"
		// Remove trailing duration like "(1.2s)"
		if idx := strings.LastIndex(rest, "("); idx > 0 {
			rest = strings.TrimSpace(rest[:idx])
		}
		// Remove the numeric index at the start
		parts := strings.SplitN(rest, " ", 2)
		if len(parts) == 2 {
			rest = parts[1]
		}
		// Extract source file + test name from › separated segments
		segs := strings.Split(rest, "›")
		sourceFile := ""
		testName := rest
		if len(segs) >= 2 {
			// First segment after optional [browser] is usually the file:line
			fileSeg := strings.TrimSpace(segs[0])
			// Strip [browser] prefix
			if idx := strings.Index(fileSeg, "]"); idx >= 0 {
				fileSeg = strings.TrimSpace(fileSeg[idx+1:])
			}
			sourceFile = fileSeg
			testName = strings.TrimSpace(segs[len(segs)-1])
		}

		step := map[string]interface{}{
			"step_number": stepNum,
			"type":        "test",
			"action":      "test",
			"description": testName,
			"status":      status,
			"metadata":    map[string]interface{}{"source_file": sourceFile},
		}
		steps = append(steps, step)
		stepNum++
	}

	// If no ✓/✗ lines found, parse summary section (last-N-lines fallback)
	if len(steps) == 0 {
		steps = parsePlaywrightSummaryFallback(lines, &stepNum)
	}

	return steps
}

// parsePlaywrightSummaryFallback extracts test names from the Playwright summary
// block that appears at the end of output:
//
//	N failed
//	  [browser] › file:line › Suite › Test name ────
//	M passed (duration)
func parsePlaywrightSummaryFallback(lines []string, stepNum *int) []map[string]interface{} {
	var steps []map[string]interface{}

	inFailed := false
	var failedNames []string
	passedCount := 0

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)

		if strings.HasSuffix(trimmed, "failed") && len(strings.Fields(trimmed)) == 2 {
			inFailed = true
			continue
		}
		if strings.Contains(trimmed, "passed") {
			inFailed = false
			// "31 passed (2.0m)"
			fields := strings.Fields(trimmed)
			if len(fields) >= 2 {
				fmt.Sscanf(fields[0], "%d", &passedCount)
			}
			continue
		}

		if inFailed && strings.Contains(trimmed, "›") {
			// Strip trailing ──── chars and parse the test path
			name := strings.TrimRight(trimmed, " ─")
			segs := strings.Split(name, "›")
			if len(segs) >= 2 {
				failedNames = append(failedNames, strings.TrimSpace(segs[len(segs)-1]))
			}
		}
	}

	for _, name := range failedNames {
		steps = append(steps, map[string]interface{}{
			"step_number": *stepNum,
			"type":        "test",
			"action":      "test",
			"description": name,
			"status":      "failed",
			"metadata":    map[string]interface{}{},
		})
		(*stepNum)++
	}

	if passedCount > 0 {
		steps = append(steps, map[string]interface{}{
			"step_number": *stepNum,
			"type":        "setup_info",
			"action":      "test",
			"description": fmt.Sprintf("%d test(s) passed", passedCount),
			"status":      "passed",
			"metadata":    map[string]interface{}{},
		})
		(*stepNum)++
	}

	return steps
}
