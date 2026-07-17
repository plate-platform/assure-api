package services

// Agent QA runner (Increment 1) — orchestrates one AgentTestCase execution:
//
//	probe(before) → turns (turn-gated) → probe(after) → diff rules
//	→ deterministic + model-graded evals → evidence vector → gate → persist
//
// Turn gating: when a turn fails (transport error, or a turn-level eval above
// info severity fails), later turns are recorded as skipped and their evals
// as inconclusive — an early miss must not cascade into a wall of false
// failures. Run-level evals still execute over the turns that actually ran.

import (
	"context"
	"fmt"
	"time"

	"github.com/plate-platform/assure-api/drivers"
	"github.com/plate-platform/assure-api/models"
)

// AgentQAService executes agent test cases and persists runs.
type AgentQAService struct {
	store  drivers.AgentQAStorage
	vars   drivers.Storage // for GetVariablesMap (auth resolution)
	judge  judgeLLM        // nil when no AI provider is configured
	probe  *StateProbeService
	// adapterFactory is a seam for tests; production uses the HTTP adapter.
	adapterFactory func(env *models.AgentEnvironment, authValue, runID string) AgentAdapter
}

// NewAgentQAService wires the runner. db must also implement
// drivers.AgentQAStorage (the Postgres backend does); otherwise the feature
// is unavailable and Enabled() returns false.
func NewAgentQAService(db drivers.Storage, ai *AIService) *AgentQAService {
	s := &AgentQAService{probe: NewStateProbeService(), vars: db}
	if qa, ok := db.(drivers.AgentQAStorage); ok {
		s.store = qa
	}
	if ai != nil {
		s.judge = ai
	}
	s.adapterFactory = func(env *models.AgentEnvironment, authValue, runID string) AgentAdapter {
		timeout := time.Duration(env.MaxTurnTimeoutMs) * time.Millisecond
		return NewHTTPAgentAdapter(env.Connection.Endpoint, env.Connection.AuthHeader, authValue, runID, timeout)
	}
	return s
}

// Enabled reports whether the backing store supports agent QA.
func (s *AgentQAService) Enabled() bool { return s.store != nil }

// Store exposes the storage seam for the API layer.
func (s *AgentQAService) Store() drivers.AgentQAStorage { return s.store }

// preparedRun bundles everything loaded/created before execution starts.
type preparedRun struct {
	run   *models.AgentRun
	tc    *models.AgentTestCase
	agent *models.QAAgent
	env   *models.AgentEnvironment
}

// loadGraph fetches the test case with its agent + environment and validates
// it is runnable.
func (s *AgentQAService) loadGraph(testCaseID string) (*models.AgentTestCase, *models.QAAgent, *models.AgentEnvironment, error) {
	if s.store == nil {
		return nil, nil, nil, fmt.Errorf("agent QA requires the Postgres storage backend")
	}
	tc, err := s.store.GetAgentTestCase(testCaseID)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("load test case: %w", err)
	}
	agent, err := s.store.GetQAAgent(tc.AgentID)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("load agent: %w", err)
	}
	env, err := s.store.GetAgentEnvironment(tc.EnvironmentID)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("load environment: %w", err)
	}
	if len(tc.Turns) == 0 {
		return nil, nil, nil, fmt.Errorf("test case has no turns")
	}
	return tc, agent, env, nil
}

// newRunRow creates the persisted run record (status=running).
func (s *AgentQAService) newRunRow(tc *models.AgentTestCase, groupID string) (*models.AgentRun, error) {
	now := time.Now().UTC()
	run := &models.AgentRun{
		ProjectID:     tc.ProjectID,
		AgentID:       tc.AgentID,
		TestCaseID:    tc.ID,
		EnvironmentID: tc.EnvironmentID,
		GroupID:       groupID,
		Status:        models.AgentRunRunning,
		InitialState:  tc.InitialState,
		StartedAt:     &now,
	}
	if err := s.store.CreateAgentRun(run); err != nil {
		return nil, fmt.Errorf("create run: %w", err)
	}
	return run, nil
}

// prepare validates the test case, loads its graph, and creates the run row
// (status=running). Errors here mean no run was started.
func (s *AgentQAService) prepare(testCaseID string) (*preparedRun, error) {
	tc, agent, env, err := s.loadGraph(testCaseID)
	if err != nil {
		return nil, err
	}
	run, err := s.newRunRow(tc, "")
	if err != nil {
		return nil, err
	}
	return &preparedRun{run: run, tc: tc, agent: agent, env: env}, nil
}

// finish executes the prepared run and persists the result. All execution
// outcomes (including infra errors) land on the run record.
func (s *AgentQAService) finish(ctx context.Context, p *preparedRun) (*models.AgentRun, error) {
	s.execute(ctx, p.run, p.tc, p.agent, p.env)

	done := time.Now().UTC()
	p.run.CompletedAt = &done
	if p.run.StartedAt != nil {
		p.run.DurationMs = int(done.Sub(*p.run.StartedAt).Milliseconds())
	}
	if err := s.store.UpdateAgentRun(p.run.ID, p.run); err != nil {
		return p.run, fmt.Errorf("persist run: %w", err)
	}
	return p.run, nil
}

// ExecuteTestCase runs one test case synchronously and returns the persisted
// run.
func (s *AgentQAService) ExecuteTestCase(ctx context.Context, testCaseID string) (*models.AgentRun, error) {
	p, err := s.prepare(testCaseID)
	if err != nil {
		return nil, err
	}
	return s.finish(ctx, p)
}

// StartTestCase creates the run row and continues execution in the
// background, returning the pending run immediately. Callers poll
// GetAgentRun for completion. The background context deliberately detaches
// from the HTTP request.
func (s *AgentQAService) StartTestCase(testCaseID string) (*models.AgentRun, error) {
	p, err := s.prepare(testCaseID)
	if err != nil {
		return nil, err
	}
	go func() {
		if _, err := s.finish(context.Background(), p); err != nil {
			fmt.Printf("agent QA run %s: %v\n", p.run.ID, err)
		}
	}()
	return p.run, nil
}

// execute fills the run in place; all outcomes (including infra errors) land
// on the run record.
func (s *AgentQAService) execute(ctx context.Context, run *models.AgentRun, tc *models.AgentTestCase, agent *models.QAAgent, env *models.AgentEnvironment) {
	// Resolve auth secrets from project variables — values are used for the
	// outbound calls and never persisted on the run.
	varsMap := map[string]string{}
	if s.vars != nil {
		if m, err := s.vars.GetVariablesMap(tc.ProjectID, ""); err == nil && m != nil {
			varsMap = m
		}
	}
	agentAuth := resolveAuthValue(env.Connection.AuthValueSource, env.Connection.AuthValueKey, varsMap)
	var probeAuthHeader, probeAuth string
	if env.StateProbe != nil {
		probeAuthHeader = env.StateProbe.AuthHeader
		probeAuth = resolveAuthValue(env.StateProbe.AuthValueSource, env.StateProbe.AuthValueKey, varsMap)
	}

	// 1. Ground-truth state before the agent acts.
	before := s.probe.Capture(ctx, env.StateProbe, tc.InitialState, probeAuthHeader, probeAuth)

	// 2. Conversation, turn-gated.
	adapter := s.adapterFactory(env, agentAuth, run.ID)
	trace := &models.AgentTrace{}
	var history []AgentMessage
	var evalResults []models.AgentEvalResult
	gated := false // a turn failed; the rest are skipped
	for i, turn := range tc.Turns {
		if gated {
			trace.Turns = append(trace.Turns, models.AgentTurnTrace{
				Index: i, Input: turn.Input, Status: models.TurnSkipped,
			})
			for _, ec := range turn.Evals {
				evalResults = append(evalResults, inconclusiveResult(ec, i,
					"turn skipped after an earlier turn failed"))
			}
			continue
		}

		history = append(history, AgentMessage{Role: "user", Content: turn.Input})
		tt, err := adapter.RunTurn(ctx, history)
		tt.Index = i
		if err != nil {
			tt.Status = models.TurnFailed
			tt.Error = fmt.Sprintf("adapter: %v", err)
		}
		trace.Turns = append(trace.Turns, tt)
		history = append(history, AgentMessage{Role: "assistant", Content: tt.Output})

		if tt.Error != "" {
			gated = true
			for _, ec := range turn.Evals {
				evalResults = append(evalResults, inconclusiveResult(ec, i,
					fmt.Sprintf("turn errored: %s", tt.Error)))
			}
			continue
		}

		// Turn-level evals gate progression.
		turnFailed := false
		for _, ec := range turn.Evals {
			res := s.runEval(ctx, ec, AgentEvalScope{Trace: trace, TurnIndex: i}, agent.ModelFamily)
			evalResults = append(evalResults, res)
			if res.Status == models.EvalCompleted && !res.Pass && res.Severity != models.SeverityInfo {
				turnFailed = true
			}
		}
		if turnFailed {
			trace.Turns[i].Status = models.TurnFailed
			gated = true
		}
	}
	run.Trace = trace

	// 3. Ground-truth state after, diffed under the probe's rules.
	after := s.probe.Capture(ctx, env.StateProbe, tc.InitialState, probeAuthHeader, probeAuth)
	run.StateDelta = s.probe.Diff(env.StateProbe, before, after)
	evalResults = append(evalResults, s.probe.EvaluateRules(env.StateProbe, run.StateDelta)...)

	// 4. Run-level evals over the executed turns.
	for _, ec := range tc.Evals {
		evalResults = append(evalResults, s.runEval(ctx, ec, AgentEvalScope{Trace: trace, TurnIndex: -1}, agent.ModelFamily))
	}
	run.Evals = evalResults

	// 5. Evidence completeness, then the gate.
	run.Evidence = buildEvidenceVector(trace, env.StateProbe, run.StateDelta)
	gate := DecideGate(ResolveGateConfig(tc, agent), evalResults, run.Evidence)
	run.Gate = &gate

	switch gate.Decision {
	case models.GatePass:
		run.Status = models.AgentRunPassed
	case models.GateBlocked:
		run.Status = models.AgentRunBlocked
	default:
		run.Status = models.AgentRunNeedsReview
	}

	// A run where no turn produced output is an execution failure, not a
	// gate outcome.
	if allTurnsErrored(trace) {
		run.Status = models.AgentRunError
		run.ErrorMessage = trace.Turns[0].Error
	}
}

// runEval dispatches one eval config to the right engine.
func (s *AgentQAService) runEval(ctx context.Context, cfg models.AgentEvalConfig, scope AgentEvalScope, agentFamily string) models.AgentEvalResult {
	switch {
	case IsDeterministicEval(cfg.Type):
		return RunDeterministicEval(cfg, scope)
	case IsModelGradedEval(cfg.Type):
		return RunModelGradedEval(ctx, s.judge, cfg, scope, agentFamily)
	default:
		return models.AgentEvalResult{
			EvalID: cfg.ID, Type: cfg.Type, TurnIndex: scope.TurnIndex,
			Severity: cfg.Severity, GateImpact: cfg.GateImpact,
			Status: models.EvalError,
			Reason: fmt.Sprintf("unknown eval type %q", cfg.Type),
		}
	}
}

func inconclusiveResult(cfg models.AgentEvalConfig, turnIndex int, reason string) models.AgentEvalResult {
	return models.AgentEvalResult{
		EvalID: cfg.ID, Type: cfg.Type, Version: cfg.Version,
		TurnIndex: turnIndex, Severity: cfg.Severity, GateImpact: cfg.GateImpact,
		Status: models.EvalInconclusive, Reason: reason,
	}
}

func resolveAuthValue(source, key string, vars map[string]string) string {
	switch source {
	case "variable":
		return vars[key]
	case "literal":
		return key
	}
	return ""
}

func allTurnsErrored(trace *models.AgentTrace) bool {
	if trace == nil || len(trace.Turns) == 0 {
		return true
	}
	for _, t := range trace.Turns {
		if t.Status != models.TurnSkipped && t.Error == "" {
			return false
		}
	}
	return true
}

// ─── evidence vector ─────────────────────────────────────────────

// buildEvidenceVector derives the capability checklist from what the run
// actually captured. Categorical by design: gates reference named signals.
func buildEvidenceVector(trace *models.AgentTrace, probeCfg *models.StateProbeConfig, deltas []models.ProbeDelta) *models.EvidenceVector {
	var executed []models.AgentTurnTrace
	for _, t := range trace.Turns {
		if t.Status != models.TurnSkipped {
			executed = append(executed, t)
		}
	}

	count := func(pred func(models.AgentTurnTrace) bool) int {
		n := 0
		for _, t := range executed {
			if pred(t) {
				n++
			}
		}
		return n
	}
	tri := func(n int) string {
		switch {
		case len(executed) == 0 || n == 0:
			return models.EvidenceNo
		case n == len(executed):
			return models.EvidenceYes
		default:
			return models.EvidencePartial
		}
	}

	inputOutput := tri(count(func(t models.AgentTurnTrace) bool { return t.Output != "" && t.Error == "" }))
	toolCalls := tri(count(func(t models.AgentTurnTrace) bool { return t.ToolCallsReported }))
	sources := tri(count(func(t models.AgentTurnTrace) bool { return t.SourcesReported }))
	usage := count(func(t models.AgentTurnTrace) bool { return t.UsageReported })

	// Latency is always measured by the adapter; usage yes/no decides
	// whether cost_latency is full or partial evidence.
	costLatency := models.EvidencePartial
	if len(executed) > 0 && usage == len(executed) {
		costLatency = models.EvidenceYes
	}

	stateDelta := models.EvidenceNA
	if probeCfg != nil && len(probeCfg.Reads) > 0 {
		clean, errored := 0, 0
		for _, d := range deltas {
			if d.BeforeErr == "" && d.AfterErr == "" {
				clean++
			} else {
				errored++
			}
		}
		switch {
		case clean == len(deltas) && clean > 0:
			stateDelta = models.EvidenceYes
		case clean > 0:
			stateDelta = models.EvidencePartial
		default:
			stateDelta = models.EvidenceNo
		}
	}

	vec := &models.EvidenceVector{
		Signals: []models.EvidenceSignal{
			{Name: models.EvidenceInputOutput, Status: inputOutput},
			{Name: models.EvidenceToolCalls, Status: toolCalls},
			{Name: models.EvidenceToolArgs, Status: toolCalls}, // args ride the tool_calls report
			{Name: models.EvidenceSources, Status: sources},
			{Name: models.EvidenceStateDelta, Status: stateDelta},
			{Name: models.EvidenceCostLatency, Status: costLatency},
			{Name: models.EvidenceErrors, Status: models.EvidenceYes}, // adapter always captures errors
		},
	}
	vec.Rating = summarizeEvidence(inputOutput, toolCalls, sources, stateDelta)
	return vec
}

// summarizeEvidence produces the display-only rating label. Gates never read
// this — they read the signals.
func summarizeEvidence(inputOutput, toolCalls, sources, stateDelta string) string {
	if inputOutput == models.EvidenceNo {
		return "unknown"
	}
	full := func(s string) bool { return s == models.EvidenceYes || s == models.EvidenceNA }
	some := func(s string) bool { return s != models.EvidenceNo }
	switch {
	case inputOutput == models.EvidenceYes && full(toolCalls) && full(stateDelta):
		return "high"
	case some(toolCalls) || some(sources) || some(stateDelta):
		return "medium"
	default:
		return "low"
	}
}
