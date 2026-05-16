package services

// Parity validation — Plan 03 Carry-over 1 closure aid.
//
// ParityRunner runs the same scenario through both the legacy
// BrowserbaseService.ExecuteTestScenario and the new
// drivers.ScenarioRunner.ExecuteTestScenario, then produces a structured
// diff. Operators use it to validate that the registry runner can replace
// the legacy engine before they enable USE_REGISTRY_RUNNER on prod fleets.
//
// This is operational tooling, not an end-user feature. The intended use is:
//
//	pr := services.NewParityRunner(manager)
//	report, _ := pr.Compare(ctx, scenario)
//	json.NewEncoder(os.Stdout).Encode(report)
//
// or via the `assure parity-check` CLI sub-command which wraps it.

import (
	"context"
	"fmt"
	"time"

	"github.com/plate-platform/assure-api/drivers"
	"github.com/plate-platform/assure-api/models"
)

// ParityRunner compares legacy and registry execution paths.
type ParityRunner struct {
	legacy   *BrowserbaseService     // may be nil — registry-only deployments
	registry *drivers.ScenarioRunner // may be nil — legacy-only deployments
}

// NewParityRunner builds a parity runner from a configured Manager.
func NewParityRunner(m *Manager) *ParityRunner {
	if m == nil {
		return &ParityRunner{}
	}
	return &ParityRunner{
		legacy:   m.Browserbase,
		registry: m.ScenarioRunner,
	}
}

// ParityResult is a structured comparison of two test runs against the same
// scenario. It's designed to be JSON-marshalled and inspected by operators.
type ParityResult struct {
	ScenarioID   string             `json:"scenario_id"`
	ScenarioName string             `json:"scenario_name"`
	StepCount    int                `json:"step_count"`
	StepCoverage StepCoverageInfo   `json:"step_coverage"`
	Legacy       *PathOutcome       `json:"legacy,omitempty"`
	Registry     *PathOutcome       `json:"registry,omitempty"`
	Differences  []ParityDifference `json:"differences"`
	Verdict      string             `json:"verdict"`
}

// PathOutcome captures one execution-path's result so the two paths can be
// compared.
type PathOutcome struct {
	Status       string        `json:"status"`
	PassedSteps  int           `json:"passed_steps"`
	FailedSteps  int           `json:"failed_steps"`
	HealedSteps  int           `json:"healed_steps"`
	SkippedSteps int           `json:"skipped_steps"`
	DurationMs   int           `json:"duration_ms"`
	ErrorMessage string        `json:"error_message,omitempty"`
	StepStatuses []StepOutcome `json:"step_statuses"`
}

// StepOutcome is one step's result, narrowed to fields meaningful for diff.
type StepOutcome struct {
	Index       int    `json:"index"`
	Description string `json:"description"`
	Type        string `json:"type"`
	Status      string `json:"status"`
	Error       string `json:"error,omitempty"`
}

// StepCoverageInfo reports whether the registry runner *can* execute every
// step in the scenario at all. When SupportedByRegistry=false, the registry
// path is skipped and the parity verdict is "legacy_only".
type StepCoverageInfo struct {
	SupportedByRegistry bool     `json:"supported_by_registry"`
	UnsupportedTypes    []string `json:"unsupported_types,omitempty"`
}

// ParityDifference describes one observable difference between the two
// paths. Multiple differences may be reported per run.
type ParityDifference struct {
	Kind        string `json:"kind"` // status | passed_count | failed_count | per_step | duration_outlier
	StepIndex   int    `json:"step_index,omitempty"`
	Description string `json:"description,omitempty"`
	Legacy      string `json:"legacy,omitempty"`
	Registry    string `json:"registry,omitempty"`
}

// Compare runs the scenario through both paths and produces a ParityResult.
// When either path is unavailable (no legacy service, no registry runner,
// step types unsupported), the result reflects that asymmetry explicitly.
//
// The two runs execute SEQUENTIALLY, not in parallel — the goal is to compare
// outcomes against the same target system, and parallel runs would race on
// any state mutations (form submissions, DB writes).
func (p *ParityRunner) Compare(ctx context.Context, scenario *models.TestScenario) (*ParityResult, error) {
	if scenario == nil {
		return nil, fmt.Errorf("parity: scenario is nil")
	}

	steps := scenario.TestSteps
	if len(steps) == 0 {
		steps = scenario.GeneratedSteps
	}

	result := &ParityResult{
		ScenarioID:   scenario.ID,
		ScenarioName: scenario.Name,
		StepCount:    len(steps),
		StepCoverage: p.coverage(scenario),
	}

	if p.legacy != nil {
		fmt.Printf("[parity] running legacy path for scenario %s\n", scenario.ID)
		t0 := time.Now()
		run, err := p.legacy.ExecuteTestScenario(ctx, scenario, nil)
		result.Legacy = pathOutcomeFromRun(run, err, time.Since(t0))
	}

	if p.registry != nil && result.StepCoverage.SupportedByRegistry {
		fmt.Printf("[parity] running registry path for scenario %s\n", scenario.ID)
		t0 := time.Now()
		run, err := p.registry.ExecuteTestScenario(ctx, scenario, "", nil)
		result.Registry = pathOutcomeFromRun(run, err, time.Since(t0))
	}

	result.Differences = diffOutcomes(result.Legacy, result.Registry)
	result.Verdict = parityVerdict(result)
	return result, nil
}

// coverage probes the registry runner to determine if every step type in
// the scenario is supported.
func (p *ParityRunner) coverage(scenario *models.TestScenario) StepCoverageInfo {
	if p.registry == nil {
		return StepCoverageInfo{SupportedByRegistry: false}
	}
	steps := scenario.TestSteps
	if len(steps) == 0 {
		steps = scenario.GeneratedSteps
	}
	seen := map[string]bool{}
	var unsupported []string
	for i := range steps {
		if !p.registry.SupportsStep(steps[i].Type) {
			if !seen[steps[i].Type] {
				seen[steps[i].Type] = true
				unsupported = append(unsupported, steps[i].Type)
			}
		}
	}
	return StepCoverageInfo{
		SupportedByRegistry: len(unsupported) == 0,
		UnsupportedTypes:    unsupported,
	}
}

// pathOutcomeFromRun reshapes a TestRun + wall-clock duration into the
// comparable PathOutcome shape. A nil run with non-nil err means "the path
// failed to even start" — recorded with Status=execution_error.
func pathOutcomeFromRun(run *models.TestRun, runErr error, wall time.Duration) *PathOutcome {
	if run == nil {
		return &PathOutcome{
			Status:       "execution_error",
			ErrorMessage: errStr(runErr),
			DurationMs:   int(wall.Milliseconds()),
		}
	}
	out := &PathOutcome{
		Status:       run.Status,
		PassedSteps:  run.PassedTests,
		FailedSteps:  run.FailedTests,
		DurationMs:   run.DurationMs,
		ErrorMessage: run.ErrorMessage,
	}
	if out.DurationMs == 0 {
		out.DurationMs = int(wall.Milliseconds())
	}
	if rawSteps, ok := run.Results["steps"].([]map[string]interface{}); ok {
		for i, s := range rawSteps {
			status, _ := s["status"].(string)
			desc, _ := s["description"].(string)
			typ, _ := s["type"].(string)
			errStr, _ := s["error"].(string)
			if status == "healed" {
				out.HealedSteps++
			}
			if status == "skipped" {
				out.SkippedSteps++
			}
			out.StepStatuses = append(out.StepStatuses, StepOutcome{
				Index:       i,
				Description: desc,
				Type:        typ,
				Status:      status,
				Error:       errStr,
			})
		}
	}
	return out
}

// diffOutcomes produces a list of differences between two outcomes. Empty
// list means the runs agree on every observable field.
func diffOutcomes(a, b *PathOutcome) []ParityDifference {
	var diffs []ParityDifference
	if a == nil || b == nil {
		return diffs
	}
	if a.Status != b.Status {
		diffs = append(diffs, ParityDifference{
			Kind:        "status",
			Description: "overall run status differs",
			Legacy:      a.Status,
			Registry:    b.Status,
		})
	}
	if a.PassedSteps != b.PassedSteps {
		diffs = append(diffs, ParityDifference{
			Kind:        "passed_count",
			Description: "passed-step count differs",
			Legacy:      fmt.Sprintf("%d", a.PassedSteps),
			Registry:    fmt.Sprintf("%d", b.PassedSteps),
		})
	}
	if a.FailedSteps != b.FailedSteps {
		diffs = append(diffs, ParityDifference{
			Kind:        "failed_count",
			Description: "failed-step count differs",
			Legacy:      fmt.Sprintf("%d", a.FailedSteps),
			Registry:    fmt.Sprintf("%d", b.FailedSteps),
		})
	}
	n := len(a.StepStatuses)
	if len(b.StepStatuses) < n {
		n = len(b.StepStatuses)
	}
	for i := 0; i < n; i++ {
		if a.StepStatuses[i].Status != b.StepStatuses[i].Status {
			diffs = append(diffs, ParityDifference{
				Kind:        "per_step",
				StepIndex:   i,
				Description: a.StepStatuses[i].Description,
				Legacy:      a.StepStatuses[i].Status,
				Registry:    b.StepStatuses[i].Status,
			})
		}
	}
	// Duration outlier — flag when one path is >3× the other and >5s absolute.
	const outlierMin = 5000
	if a.DurationMs > outlierMin || b.DurationMs > outlierMin {
		if a.DurationMs*3 < b.DurationMs || b.DurationMs*3 < a.DurationMs {
			diffs = append(diffs, ParityDifference{
				Kind:        "duration_outlier",
				Description: ">3× duration difference",
				Legacy:      fmt.Sprintf("%dms", a.DurationMs),
				Registry:    fmt.Sprintf("%dms", b.DurationMs),
			})
		}
	}
	return diffs
}

// parityVerdict folds the comparison into a single status code.
func parityVerdict(r *ParityResult) string {
	switch {
	case r.Legacy == nil && r.Registry == nil:
		return "both_unavailable"
	case r.Legacy == nil:
		return "registry_only"
	case r.Registry == nil:
		return "legacy_only"
	case r.Legacy.Status == "execution_error" && r.Registry.Status == "execution_error":
		return "both_failed"
	case len(r.Differences) == 0:
		return "identical"
	default:
		return "drift"
	}
}

func errStr(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
