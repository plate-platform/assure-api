// Cost-attribution helpers for AIService.
//
// withSubmodule is the canonical way each high-level AIService method stamps
// its submodule onto the outgoing context. It preserves any project_id /
// run_id / event_id the caller already set with costreporter.NewContext —
// only the Submodule field is overwritten. That keeps the layering clean:
//
//   - Callers (handlers, scenario runner) own project_id / run_id.
//   - AIService methods own which submodule they represent.
//   - Neither side needs to know about the other.
//
// Plan §6.1 controlled submodule list (extended per Phase 7.5 review):
//
//	test_generation       — GenerateTestSteps, AnalyzeApp adjacent step generation
//	self_healing          — SelfHealStep, VerifyGoalCompletion, VerifyStepCompletion
//	import_analysis       — AnalyzeApp
//	failure_analysis      — (reserved for explicit failure post-mortems)
//	autonomous_testing    — DecideNextAction*, GenerateCoordinates
//	test_summary          — GenerateTestSummary, GenerateTestTitle
//	assistant             — Chat
package services

import (
	"context"

	"github.com/plate-platform/assure-api/internal/costreporter"
)

// Submodule constants — kept here so the allowlist lives next to the
// helper that stamps them. cost-api stores submodule as a free text field
// (no DB-level CHECK), but routing it through this constant set keeps the
// dashboard's by-submodule view from drifting into typos.
const (
	subTestGeneration    = "test_generation"
	subSelfHealing       = "self_healing"
	subImportAnalysis    = "import_analysis"
	subFailureAnalysis   = "failure_analysis"
	subAutonomousTesting = "autonomous_testing"
	subTestSummary       = "test_summary"
	subAssistant         = "assistant"
	subAgentQAJudge      = "agent_qa_judge"
	subAgentQAUserSim    = "agent_qa_user_sim"
)

// withSubmodule returns a child ctx that carries the same CostContext as
// the parent except Submodule is overridden. Use at the top of any
// AIService method that's going to call into the AI dispatcher.
//
// Idiom:
//
//	func (s *AIService) GenerateTestSteps(ctx context.Context, ...) {
//	    ctx = withSubmodule(ctx, subTestGeneration)
//	    ...
//	}
func withSubmodule(ctx context.Context, submodule string) context.Context {
	cc := costreporter.FromContext(ctx)
	cc.Submodule = submodule
	return costreporter.NewContext(ctx, cc)
}
