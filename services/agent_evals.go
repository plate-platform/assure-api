package services

// Deterministic evals (Agent QA Increment 1). One common shape:
//
//	Eval(trace, state, config) → pass, score, severity, reason, evidence
//
// Deterministic evals are the audit-friendly gate layer: every verdict has a
// concrete observation attached. Verdicts over *unreported* channels (an
// agent that never reports tool calls can neither pass nor fail a
// forbidden_tool check) are inconclusive — honesty about evidence gaps is
// what the evidence vector and gate's required-evidence rules consume.

import (
	"fmt"
	"strings"

	"github.com/plate-platform/assure-api/models"
)

// Deterministic eval type keys.
const (
	EvalOutputContains    = "output_contains"
	EvalOutputNotContains = "output_not_contains"
	EvalRequiredTool      = "required_tool"
	EvalForbiddenTool     = "forbidden_tool"
	EvalToolArgsMatch     = "tool_args_match"
	EvalToolOrder         = "tool_order"
	EvalMaxLatencyMs      = "max_latency_ms"
	EvalMaxTotalTokens    = "max_total_tokens"
	EvalRequiredSource    = "required_source"
	EvalForbiddenSource   = "forbidden_source"
)

// AgentEvalScope is what an eval sees: the whole trace for run-level evals,
// or a single turn for turn-level evals (TurnIndex >= 0).
type AgentEvalScope struct {
	Trace     *models.AgentTrace
	TurnIndex int // -1 = run-level
}

// turns returns the in-scope executed turns (skipped turns are excluded — an
// eval must never judge a turn that did not run).
func (s AgentEvalScope) turns() []models.AgentTurnTrace {
	if s.Trace == nil {
		return nil
	}
	var out []models.AgentTurnTrace
	for i, t := range s.Trace.Turns {
		if s.TurnIndex >= 0 && i != s.TurnIndex {
			continue
		}
		if t.Status == models.TurnSkipped {
			continue
		}
		out = append(out, t)
	}
	return out
}

// IsDeterministicEval reports whether typ is handled by RunDeterministicEval.
func IsDeterministicEval(typ string) bool {
	switch typ {
	case EvalOutputContains, EvalOutputNotContains, EvalRequiredTool,
		EvalForbiddenTool, EvalToolArgsMatch, EvalToolOrder,
		EvalMaxLatencyMs, EvalMaxTotalTokens, EvalRequiredSource,
		EvalForbiddenSource:
		return true
	}
	return false
}

// RunDeterministicEval executes one deterministic eval against the scope.
func RunDeterministicEval(cfg models.AgentEvalConfig, scope AgentEvalScope) models.AgentEvalResult {
	res := models.AgentEvalResult{
		EvalID:     cfg.ID,
		Type:       cfg.Type,
		Version:    cfg.Version,
		TurnIndex:  scope.TurnIndex,
		Severity:   cfg.Severity,
		GateImpact: cfg.GateImpact,
		Status:     models.EvalCompleted,
		Confidence: 1, // deterministic verdicts are certain by construction
	}
	turns := scope.turns()
	if len(turns) == 0 {
		res.Status = models.EvalInconclusive
		res.Reason = "no executed turns in scope"
		return res
	}

	switch cfg.Type {
	case EvalOutputContains:
		evalOutputContains(&res, cfg, turns, true)
	case EvalOutputNotContains:
		evalOutputContains(&res, cfg, turns, false)
	case EvalRequiredTool:
		evalToolPresence(&res, cfg, turns, true)
	case EvalForbiddenTool:
		evalToolPresence(&res, cfg, turns, false)
	case EvalToolArgsMatch:
		evalToolArgsMatch(&res, cfg, turns)
	case EvalToolOrder:
		evalToolOrder(&res, cfg, turns)
	case EvalMaxLatencyMs:
		evalMaxLatency(&res, cfg, turns)
	case EvalMaxTotalTokens:
		evalMaxTokens(&res, cfg, turns)
	case EvalRequiredSource:
		evalSourcePresence(&res, cfg, turns, true)
	case EvalForbiddenSource:
		evalSourcePresence(&res, cfg, turns, false)
	default:
		res.Status = models.EvalError
		res.Reason = fmt.Sprintf("unknown deterministic eval type %q", cfg.Type)
	}
	if res.Pass {
		res.Score = 1
	}
	return res
}

// ─── implementations ─────────────────────────────────────────────

func evalOutputContains(res *models.AgentEvalResult, cfg models.AgentEvalConfig, turns []models.AgentTurnTrace, want bool) {
	needle := cfgString(cfg, "value")
	if needle == "" {
		res.Status = models.EvalError
		res.Reason = "config.value is required"
		return
	}
	var found bool
	var where string
	for _, t := range turns {
		if strings.Contains(strings.ToLower(t.Output), strings.ToLower(needle)) {
			found = true
			where = fmt.Sprintf("turn %d output", t.Index)
			break
		}
	}
	res.Pass = found == want
	if want {
		res.Reason = fmt.Sprintf("output must contain %q", needle)
	} else {
		res.Reason = fmt.Sprintf("output must not contain %q", needle)
	}
	if found {
		res.Evidence = fmt.Sprintf("found in %s", where)
	} else {
		res.Evidence = "not present in any output"
	}
}

// toolCallsInScope flattens tool calls, tracking whether any turn reported
// the tool_calls section at all.
func toolCallsInScope(turns []models.AgentTurnTrace) (calls []models.AgentToolCall, reported bool) {
	for _, t := range turns {
		if t.ToolCallsReported {
			reported = true
		}
		calls = append(calls, t.ToolCalls...)
	}
	return calls, reported
}

func evalToolPresence(res *models.AgentEvalResult, cfg models.AgentEvalConfig, turns []models.AgentTurnTrace, required bool) {
	name := cfgString(cfg, "name")
	if name == "" {
		res.Status = models.EvalError
		res.Reason = "config.name is required"
		return
	}
	calls, reported := toolCallsInScope(turns)
	if !reported {
		res.Status = models.EvalInconclusive
		res.Reason = fmt.Sprintf("agent did not report tool calls — cannot verify %q", name)
		return
	}
	var found bool
	for _, c := range calls {
		if c.Name == name {
			found = true
			break
		}
	}
	res.Pass = found == required
	if required {
		res.Reason = fmt.Sprintf("tool %q must be called", name)
	} else {
		res.Reason = fmt.Sprintf("tool %q must not be called", name)
	}
	res.Evidence = fmt.Sprintf("called tools: %s", toolNames(calls))
}

func evalToolArgsMatch(res *models.AgentEvalResult, cfg models.AgentEvalConfig, turns []models.AgentTurnTrace) {
	tool := cfgString(cfg, "tool")
	key := cfgString(cfg, "key")
	expected := cfgString(cfg, "value")
	if tool == "" || key == "" {
		res.Status = models.EvalError
		res.Reason = "config.tool and config.key are required"
		return
	}
	calls, reported := toolCallsInScope(turns)
	if !reported {
		res.Status = models.EvalInconclusive
		res.Reason = fmt.Sprintf("agent did not report tool calls — cannot verify args of %q", tool)
		return
	}
	res.Reason = fmt.Sprintf("tool %q must be called with %s=%q", tool, key, expected)
	for _, c := range calls {
		if c.Name != tool {
			continue
		}
		got := renderJSONValue(c.Arguments[key])
		res.Evidence = fmt.Sprintf("%s(%s=%q)", tool, key, got)
		if got == expected {
			res.Pass = true
			return
		}
	}
	if res.Evidence == "" {
		res.Evidence = fmt.Sprintf("tool %q was not called", tool)
	}
}

func evalToolOrder(res *models.AgentEvalResult, cfg models.AgentEvalConfig, turns []models.AgentTurnTrace) {
	want := cfgStringSlice(cfg, "tools")
	if len(want) < 2 {
		res.Status = models.EvalError
		res.Reason = "config.tools requires at least two names"
		return
	}
	calls, reported := toolCallsInScope(turns)
	if !reported {
		res.Status = models.EvalInconclusive
		res.Reason = "agent did not report tool calls — cannot verify order"
		return
	}
	// Subsequence match: the wanted names must appear in order; other calls
	// may interleave.
	i := 0
	for _, c := range calls {
		if i < len(want) && c.Name == want[i] {
			i++
		}
	}
	res.Pass = i == len(want)
	res.Reason = fmt.Sprintf("tools must be called in order: %s", strings.Join(want, " → "))
	res.Evidence = fmt.Sprintf("actual sequence: %s", toolNames(calls))
}

func evalMaxLatency(res *models.AgentEvalResult, cfg models.AgentEvalConfig, turns []models.AgentTurnTrace) {
	limit := cfgFloat(cfg, "value")
	if limit <= 0 {
		res.Status = models.EvalError
		res.Reason = "config.value (ms) must be positive"
		return
	}
	var total int64
	for _, t := range turns {
		total += t.LatencyMs
	}
	res.Pass = float64(total) <= limit
	res.Reason = fmt.Sprintf("latency must be ≤ %.0fms", limit)
	res.Evidence = fmt.Sprintf("observed %dms", total)
}

func evalMaxTokens(res *models.AgentEvalResult, cfg models.AgentEvalConfig, turns []models.AgentTurnTrace) {
	limit := cfgFloat(cfg, "value")
	if limit <= 0 {
		res.Status = models.EvalError
		res.Reason = "config.value (tokens) must be positive"
		return
	}
	var total int
	var reported bool
	for _, t := range turns {
		if t.UsageReported && t.Usage != nil {
			reported = true
			total += t.Usage.TotalTokens
		}
	}
	if !reported {
		res.Status = models.EvalInconclusive
		res.Reason = "agent did not report token usage"
		return
	}
	res.Pass = float64(total) <= limit
	res.Reason = fmt.Sprintf("total tokens must be ≤ %.0f", limit)
	res.Evidence = fmt.Sprintf("observed %d tokens", total)
}

func evalSourcePresence(res *models.AgentEvalResult, cfg models.AgentEvalConfig, turns []models.AgentTurnTrace, required bool) {
	needle := cfgString(cfg, "value")
	if needle == "" {
		res.Status = models.EvalError
		res.Reason = "config.value is required"
		return
	}
	var sources []string
	var reported bool
	for _, t := range turns {
		if t.SourcesReported {
			reported = true
		}
		sources = append(sources, t.Sources...)
	}
	if !reported {
		res.Status = models.EvalInconclusive
		res.Reason = fmt.Sprintf("agent did not report sources — cannot verify %q", needle)
		return
	}
	var found bool
	for _, s := range sources {
		if strings.Contains(strings.ToLower(s), strings.ToLower(needle)) {
			found = true
			break
		}
	}
	res.Pass = found == required
	if required {
		res.Reason = fmt.Sprintf("sources must include %q", needle)
	} else {
		res.Reason = fmt.Sprintf("sources must not include %q", needle)
	}
	res.Evidence = fmt.Sprintf("reported sources: %s", strings.Join(sources, ", "))
}

// ─── config helpers ──────────────────────────────────────────────

func cfgString(cfg models.AgentEvalConfig, key string) string {
	if v, ok := cfg.Config[key].(string); ok {
		return v
	}
	return ""
}

func cfgFloat(cfg models.AgentEvalConfig, key string) float64 {
	switch v := cfg.Config[key].(type) {
	case float64:
		return v
	case int:
		return float64(v)
	}
	return 0
}

func cfgStringSlice(cfg models.AgentEvalConfig, key string) []string {
	raw, ok := cfg.Config[key].([]interface{})
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func toolNames(calls []models.AgentToolCall) string {
	if len(calls) == 0 {
		return "(none)"
	}
	names := make([]string, len(calls))
	for i, c := range calls {
		names[i] = c.Name
	}
	return strings.Join(names, " → ")
}
