package importer

// ─── Stage 7: Execution Model Generator ────────────────────────
//
// Goal: Split tests by execution type so the correct runner is used.
//   - UI tests   → browser runner
//   - API tests  → HTTP client
//   - Hybrid     → browser + HTTP client
//
// Input:  []Workflow
// Output: *ExecutionPlan

// GenerateExecutionModel categorises every test by execution type
// based on the concrete step types in each workflow.
func GenerateExecutionModel(workflows []Workflow) *ExecutionPlan {
	plan := &ExecutionPlan{}

	for _, wf := range workflows {
		for _, tw := range wf.Tests {
			hasUI := false
			hasAPI := false
			for _, step := range tw.Steps {
				switch step.Type {
				case "api":
					hasAPI = true
				case "navigate", "click", "fill", "check", "hover", "selectOption",
					"dblclick", "press", "type", "focus", "clear", "screenshot":
					hasUI = true
				}
			}

			ref := TestExecRef{
				SuiteName: wf.SuiteName,
				TestName:  tw.Name,
			}

			switch {
			case hasAPI && !hasUI:
				ref.ExecType = ExecAPI
				ref.Runner = "http_client"
				plan.APITests = append(plan.APITests, ref)
			case hasUI && !hasAPI:
				ref.ExecType = ExecUI
				ref.Runner = "browser"
				plan.UITests = append(plan.UITests, ref)
			case hasUI && hasAPI:
				ref.ExecType = ExecHybrid
				ref.Runner = "hybrid"
				plan.HybridTests = append(plan.HybridTests, ref)
			default:
				// Tests with only assertions, waits, etc. → default UI runner
				ref.ExecType = ExecUI
				ref.Runner = "browser"
				plan.UITests = append(plan.UITests, ref)
			}
		}
	}

	return plan
}
