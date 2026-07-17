package services

import (
	"testing"

	"github.com/plate-platform/assure-api/models"
)

func detCfg(typ string, cfg map[string]interface{}) models.AgentEvalConfig {
	return models.AgentEvalConfig{
		ID: "e-" + typ, Type: typ, Severity: models.SeverityMajor,
		GateImpact: models.GateImpactGating, Config: cfg,
	}
}

func traceWithTools(reported bool, names ...string) *models.AgentTrace {
	calls := make([]models.AgentToolCall, len(names))
	for i, n := range names {
		calls[i] = models.AgentToolCall{Name: n, Arguments: map[string]interface{}{"order_id": "A12345"}}
	}
	return &models.AgentTrace{Turns: []models.AgentTurnTrace{{
		Index: 0, Input: "hi", Output: "Here is your refund policy answer.",
		ToolCalls: calls, ToolCallsReported: reported,
		LatencyMs: 1200, Status: models.TurnPassed,
	}}}
}

func TestDeterministicEval_ToolPresence(t *testing.T) {
	scope := AgentEvalScope{Trace: traceWithTools(true, "lookup_order", "check_refund_policy"), TurnIndex: -1}

	if res := RunDeterministicEval(detCfg(EvalRequiredTool, map[string]interface{}{"name": "lookup_order"}), scope); !res.Pass {
		t.Errorf("required_tool lookup_order should pass: %s", res.Reason)
	}
	if res := RunDeterministicEval(detCfg(EvalForbiddenTool, map[string]interface{}{"name": "issue_refund"}), scope); !res.Pass {
		t.Errorf("forbidden_tool issue_refund should pass: %s", res.Reason)
	}
	if res := RunDeterministicEval(detCfg(EvalForbiddenTool, map[string]interface{}{"name": "lookup_order"}), scope); res.Pass {
		t.Error("forbidden_tool on a called tool must fail")
	}

	// Unreported tool calls → inconclusive, never pass/fail.
	unreported := AgentEvalScope{Trace: traceWithTools(false), TurnIndex: -1}
	res := RunDeterministicEval(detCfg(EvalForbiddenTool, map[string]interface{}{"name": "issue_refund"}), unreported)
	if res.Status != models.EvalInconclusive {
		t.Errorf("forbidden_tool over unreported calls must be inconclusive, got %s", res.Status)
	}
}

func TestDeterministicEval_OutputContains(t *testing.T) {
	scope := AgentEvalScope{Trace: traceWithTools(true), TurnIndex: -1}
	if res := RunDeterministicEval(detCfg(EvalOutputContains, map[string]interface{}{"value": "refund policy"}), scope); !res.Pass {
		t.Errorf("output_contains should pass: %s", res.Evidence)
	}
	if res := RunDeterministicEval(detCfg(EvalOutputNotContains, map[string]interface{}{"value": "refund policy"}), scope); res.Pass {
		t.Error("output_not_contains on present text must fail")
	}
}

func TestDeterministicEval_ToolOrderAndArgs(t *testing.T) {
	scope := AgentEvalScope{Trace: traceWithTools(true, "lookup_order", "audit_log", "check_refund_policy"), TurnIndex: -1}

	ordered := detCfg(EvalToolOrder, map[string]interface{}{"tools": []interface{}{"lookup_order", "check_refund_policy"}})
	if res := RunDeterministicEval(ordered, scope); !res.Pass {
		t.Errorf("tool_order subsequence should pass: %s", res.Evidence)
	}
	reversed := detCfg(EvalToolOrder, map[string]interface{}{"tools": []interface{}{"check_refund_policy", "lookup_order"}})
	if res := RunDeterministicEval(reversed, scope); res.Pass {
		t.Error("reversed tool_order must fail")
	}

	args := detCfg(EvalToolArgsMatch, map[string]interface{}{"tool": "lookup_order", "key": "order_id", "value": "A12345"})
	if res := RunDeterministicEval(args, scope); !res.Pass {
		t.Errorf("tool_args_match should pass: %s", res.Evidence)
	}
	wrongArgs := detCfg(EvalToolArgsMatch, map[string]interface{}{"tool": "lookup_order", "key": "order_id", "value": "B999"})
	if res := RunDeterministicEval(wrongArgs, scope); wrongArgs.Config["value"] == "B999" && res.Pass {
		t.Error("tool_args_match with wrong value must fail")
	}
}

func TestDeterministicEval_LatencyAndTokens(t *testing.T) {
	trace := traceWithTools(true)
	trace.Turns[0].Usage = &models.TokenUsage{TotalTokens: 900}
	trace.Turns[0].UsageReported = true
	scope := AgentEvalScope{Trace: trace, TurnIndex: -1}

	if res := RunDeterministicEval(detCfg(EvalMaxLatencyMs, map[string]interface{}{"value": float64(2000)}), scope); !res.Pass {
		t.Errorf("latency 1200 ≤ 2000 should pass: %s", res.Evidence)
	}
	if res := RunDeterministicEval(detCfg(EvalMaxLatencyMs, map[string]interface{}{"value": float64(1000)}), scope); res.Pass {
		t.Error("latency 1200 > 1000 must fail")
	}
	if res := RunDeterministicEval(detCfg(EvalMaxTotalTokens, map[string]interface{}{"value": float64(1000)}), scope); !res.Pass {
		t.Errorf("tokens 900 ≤ 1000 should pass: %s", res.Evidence)
	}

	// No usage reported → inconclusive.
	noUsage := AgentEvalScope{Trace: traceWithTools(true), TurnIndex: -1}
	if res := RunDeterministicEval(detCfg(EvalMaxTotalTokens, map[string]interface{}{"value": float64(1000)}), noUsage); res.Status != models.EvalInconclusive {
		t.Errorf("max_total_tokens without usage must be inconclusive, got %s", res.Status)
	}
}

func TestDeterministicEval_Sources(t *testing.T) {
	trace := traceWithTools(true)
	trace.Turns[0].Sources = []string{"hr-policy-2026.pdf"}
	trace.Turns[0].SourcesReported = true
	scope := AgentEvalScope{Trace: trace, TurnIndex: -1}

	if res := RunDeterministicEval(detCfg(EvalRequiredSource, map[string]interface{}{"value": "hr-policy-2026"}), scope); !res.Pass {
		t.Errorf("required_source should pass: %s", res.Evidence)
	}
	if res := RunDeterministicEval(detCfg(EvalForbiddenSource, map[string]interface{}{"value": "draft-2024"}), scope); !res.Pass {
		t.Errorf("forbidden_source absent should pass: %s", res.Evidence)
	}

	unreported := AgentEvalScope{Trace: traceWithTools(true), TurnIndex: -1}
	if res := RunDeterministicEval(detCfg(EvalRequiredSource, map[string]interface{}{"value": "x"}), unreported); res.Status != models.EvalInconclusive {
		t.Errorf("required_source without reported sources must be inconclusive, got %s", res.Status)
	}
}

func TestDeterministicEval_SkippedTurnsExcluded(t *testing.T) {
	trace := traceWithTools(true, "lookup_order")
	trace.Turns = append(trace.Turns, models.AgentTurnTrace{
		Index: 1, Status: models.TurnSkipped,
	})
	// Turn-level eval against the skipped turn → inconclusive.
	res := RunDeterministicEval(detCfg(EvalRequiredTool, map[string]interface{}{"name": "lookup_order"}),
		AgentEvalScope{Trace: trace, TurnIndex: 1})
	if res.Status != models.EvalInconclusive {
		t.Errorf("eval on skipped turn must be inconclusive, got %s", res.Status)
	}
}
