package importer

// FrameworkImportMetrics holds per-framework aggregate rates computed after
// every import. Log these after BuildResult so the monitoring layer can detect
// "Selenium release broke Playwright" by watching the Playwright rates drift.
type FrameworkImportMetrics struct {
	Framework            string
	AdapterVersion       string
	TotalTests           int
	ImportSuccessRate    float64 // fully_imported / total
	UnresolvedStepRate   float64 // steps with unresolved_* type / total steps
	BlankStepRate        float64 // steps with both empty Action and Type / total steps
	NativeReplayableRate float64 // fully_imported / total
	FrameworkRuntimeRate float64 // repo_runtime / total
	ReviewRequiredRate   float64 // partial + needs_config + source_linked / total
}

// ComputeFrameworkMetrics derives per-framework rates from an ImportResult.
// Call this once per import and log the result; do not persist it — the golden
// test snapshots are the durable record.
func ComputeFrameworkMetrics(result *ImportResult) FrameworkImportMetrics {
	m := FrameworkImportMetrics{
		Framework:      result.Framework,
		AdapterVersion: result.AdapterVersion,
	}
	if result.RunReadiness == nil {
		return m
	}
	rr := result.RunReadiness
	m.TotalTests = rr.Total
	if rr.Total == 0 {
		return m
	}

	m.NativeReplayableRate = pct(rr.TestsReady, rr.Total)
	m.FrameworkRuntimeRate = pct(rr.TestsFrameworkRuntime, rr.Total)
	m.ReviewRequiredRate = pct(rr.TestsPartial+rr.TestsNeedConfig, rr.Total)
	m.ImportSuccessRate = m.NativeReplayableRate

	// Step-level rates require walking all workflows.
	var totalSteps, blankSteps, unresolvedSteps int
	for _, wf := range result.Workflows {
		for _, tw := range wf.Tests {
			for _, step := range tw.Steps {
				totalSteps++
				if step.Action == "" && step.Type == "" {
					blankSteps++
				}
				if step.Type == "unresolved_helper" || step.Type == "unresolved_locator" {
					unresolvedSteps++
				}
			}
		}
	}
	if totalSteps > 0 {
		m.BlankStepRate = pct(blankSteps, totalSteps)
		m.UnresolvedStepRate = pct(unresolvedSteps, totalSteps)
	}
	return m
}

func pct(n, total int) float64 {
	if total == 0 {
		return 0
	}
	return float64(n) / float64(total)
}

// ─── Release gate (cleanup edit 2) ────────────────────────────
//
// The release gate applies from Phase 2 (Step 10) onward — once both
// the Playwright and Selenium adapters are registered. Each check applies
// per-framework; "target" means the framework being changed, "non-target"
// means every other registered framework.
//
// Check                                           Target     Non-target
// ─────────────────────────────────────────────── ─────────  ──────────
// blank_step_count increase                       BLOCKED    BLOCKED (zero tolerance)
// raw_selector_leaks increase                     BLOCKED    BLOCKED (zero tolerance)
// tests_fully_imported drift > 5%                 BLOCKED    n/a
// tests_fully_imported drift > 2%                 n/a        BLOCKED
// tests_framework_runtime drift > 5%              BLOCKED    n/a
// tests_framework_runtime drift > 2%              n/a        BLOCKED
// overall_status change                           allowed    BLOCKED
// Contract test failures (any invariant)          BLOCKED    BLOCKED
// Golden test drift beyond threshold              BLOCKED    BLOCKED
// reason_code missing on any classified/runtime   BLOCKED    BLOCKED
//   step (types: unresolved_helper,
//   unresolved_locator, framework_runtime_required,
//   helper_call — the full set in
//   stepTypesRequiringReasonCode in contracts_test.go)
//
// The last row deliberately covers a broader set than just "unresolved steps".
// The contracts enforce reason_code on all step types whose classification
// depends on fallback/runtime behavior (see stepTypesRequiringReasonCode in
// contracts_test.go). The gate wording matches that broader set so there is
// no gap between what contracts check and what the gate blocks.
