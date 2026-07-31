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
	"strings"
	"sync"
	"time"

	"github.com/plate-platform/assure-api/drivers"
	"github.com/plate-platform/assure-api/models"
)

// AdapterContext carries everything an adapter needs from the runner. A
// struct (not positional args) so later transports can add dependencies
// without churning the factory seam.
type AdapterContext struct {
	Environment *models.AgentEnvironment
	Variables   map[string]string
	RunID       string
	Drivers     *drivers.Registry
}

// ClosableAdapter is the optional teardown hook for adapters that own
// stateful transports (browser sessions). The runner closes it on every exit
// path; implementations must be idempotent.
type ClosableAdapter interface {
	Close(ctx context.Context) error
}

// AgentQAService executes agent test cases and persists runs.
type AgentQAService struct {
	store   drivers.AgentQAStorage
	vars    drivers.Storage // for GetVariablesMap (auth resolution)
	judge   judgeLLM        // nil when no AI provider is configured
	sim     conversationSimulator // nil when no AI provider is configured
	probe   *StateProbeService
	drivers *drivers.Registry // browser drivers for browser_ui environments
	// adapterFactory is a seam for tests; production branches on env type.
	adapterFactory func(actx AdapterContext) AgentAdapter
	// activeRuns maps running run IDs to their cancel functions (stop path).
	activeMu   sync.Mutex
	activeRuns map[string]context.CancelFunc
	// interactive holds live human-driven chat sessions by run ID.
	interactiveMu sync.Mutex
	interactive   map[string]*interactiveSession
	// gen is the AI test-case generator; genJobs holds async generation jobs.
	gen    testGenerator
	genMu  sync.Mutex
	genJobs map[string]*genJobEntry
	// ai is the concrete AI service (for the QA assistant, which needs a
	// free-form completion path rather than the structured gen/judge methods).
	ai *AIService
	// policy provides ACTIVE Policy Hub rules for enforcement binding
	// (Increment 5); nil when the store doesn't support the Policy Hub.
	policy drivers.PolicyStorage
}

// NewAgentQAService wires the runner. db must also implement
// drivers.AgentQAStorage (the Postgres backend does); otherwise the feature
// is unavailable and Enabled() returns false.
func NewAgentQAService(db drivers.Storage, ai *AIService) *AgentQAService {
	s := &AgentQAService{
		probe:       NewStateProbeService(),
		vars:        db,
		activeRuns:  map[string]context.CancelFunc{},
		interactive: map[string]*interactiveSession{},
	}
	s.startInteractiveReaper()
	if qa, ok := db.(drivers.AgentQAStorage); ok {
		s.store = qa
	}
	if p, ok := db.(drivers.PolicyStorage); ok {
		s.policy = p
	}
	if ai != nil {
		s.judge = ai
		s.sim = ai
		s.gen = ai
		s.ai = ai
	}
	s.adapterFactory = func(actx AdapterContext) AgentAdapter {
		env := actx.Environment
		if env.Type == models.EnvTypeBrowserUI {
			return NewBrowserAgentAdapter(env, actx.Variables, actx.RunID, actx.Drivers)
		}
		timeout := time.Duration(env.MaxTurnTimeoutMs) * time.Millisecond
		authValue := resolveAuthValue(env.Connection.AuthValueSource, env.Connection.AuthValueKey, actx.Variables)
		return NewHTTPAgentAdapter(env.Connection.Endpoint, env.Connection.AuthHeader, authValue, actx.RunID, timeout)
	}
	return s
}

// SetDrivers injects the browser-driver registry (browser_ui environments).
func (s *AgentQAService) SetDrivers(r *drivers.Registry) { s.drivers = r }

// StopRun cancels an in-flight run. Returns false when the run isn't active.
func (s *AgentQAService) StopRun(runID string) bool {
	s.activeMu.Lock()
	cancel, ok := s.activeRuns[runID]
	s.activeMu.Unlock()
	if ok {
		cancel()
	}
	return ok
}

func (s *AgentQAService) trackRun(runID string, cancel context.CancelFunc) {
	s.activeMu.Lock()
	s.activeRuns[runID] = cancel
	s.activeMu.Unlock()
}

func (s *AgentQAService) untrackRun(runID string) {
	s.activeMu.Lock()
	delete(s.activeRuns, runID)
	s.activeMu.Unlock()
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
	// Only active cases execute. Generated drafts (and archived cases) are
	// refused here — the single choke point for single runs, suites, AND
	// interactive chat — which is the teeth behind "human review before a
	// generated test can affect a gate".
	if tc.Status != "" && tc.Status != models.AgentTestCaseActive {
		return nil, nil, nil, fmt.Errorf("test case is %q, not active — approve it before running", tc.Status)
	}
	// A case runs from scripted turns, a simulation persona, or interactive
	// (human-driven) chat.
	if len(tc.Turns) == 0 && !tc.Interactive && (tc.Simulation == nil || strings.TrimSpace(tc.Simulation.Persona) == "") {
		return nil, nil, nil, fmt.Errorf("test case has no scripted turns, simulation persona, or interactive flag")
	}
	if tc.Simulation != nil && s.sim == nil {
		return nil, nil, nil, fmt.Errorf("simulated conversations require an AI provider, which is not configured")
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
// outcomes (including infra errors) land on the run record. The run is
// cancellable via StopRun while executing. A panicking adapter must never
// take the service down — it becomes a status=error run instead.
func (s *AgentQAService) finish(ctx context.Context, p *preparedRun) (run *models.AgentRun, err error) {
	defer func() {
		if r := recover(); r != nil {
			p.run.Status = models.AgentRunError
			p.run.ErrorMessage = fmt.Sprintf("internal error during run: %v", r)
			now := time.Now().UTC()
			p.run.CompletedAt = &now
			_ = s.store.UpdateAgentRun(p.run.ID, p.run)
			run, err = p.run, fmt.Errorf("agent run panicked: %v", r)
		}
	}()

	runCtx, cancel := context.WithCancel(ctx)
	s.trackRun(p.run.ID, cancel)
	defer func() {
		s.untrackRun(p.run.ID)
		cancel()
	}()

	s.execute(runCtx, p.run, p.tc, p.agent, p.env)

	if runCtx.Err() != nil {
		p.run.Status = models.AgentRunError
		p.run.ErrorMessage = "run stopped before completion"
	}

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
	var probeAuthHeader, probeAuth string
	if env.StateProbe != nil {
		probeAuthHeader = env.StateProbe.AuthHeader
		probeAuth = resolveAuthValue(env.StateProbe.AuthValueSource, env.StateProbe.AuthValueKey, varsMap)
	}

	// 0. Reset ground-truth state before capturing the baseline, so a prior
	// run's mutations can't corrupt this run's before/after diff. Matches the
	// group runner's per-sample reset. No-op when env.Reset is unset; a
	// configured reset that fails is fatal — we must never evaluate a run
	// against stale state.
	if err := s.resetEnvironment(ctx, env); err != nil {
		run.Status = models.AgentRunError
		run.ErrorMessage = fmt.Sprintf("environment reset before run: %v", err)
		return
	}

	// 1. Ground-truth state before the agent acts.
	before := s.probe.Capture(ctx, env.StateProbe, tc.InitialState, probeAuthHeader, probeAuth)

	// 2. Conversation, turn-gated.
	adapter := s.adapterFactory(AdapterContext{
		Environment: env,
		Variables:   varsMap,
		RunID:       run.ID,
		Drivers:     s.drivers,
	})
	// Stateful transports (browser sessions) tear down on every exit path.
	if c, ok := adapter.(ClosableAdapter); ok {
		defer func() {
			if err := c.Close(context.Background()); err != nil {
				fmt.Printf("agent QA run %s: adapter close: %v\n", run.ID, err)
			}
		}()
	}
	trace := &models.AgentTrace{}
	var history []AgentMessage
	var evalResults []models.AgentEvalResult

	// Point the run at the growing trace and persist it after each turn so the
	// UI can stream a simulated/scripted conversation live (mirrors the manual
	// interactive path). Errors are ignored — this is best-effort progress.
	run.Trace = trace
	persistProgress := func() { _ = s.store.UpdateAgentRun(run.ID, run) }

	if tc.Simulation != nil && s.sim != nil {
		// Simulated: an AI plays the user and drives the conversation. No
		// per-turn expectations (nothing authored); run-level evals + the
		// goal judge + the State Probe still apply below.
		s.runSimulatedConversation(ctx, tc, adapter, trace, &history, persistProgress)
	} else {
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
			persistProgress()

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
	}
	run.Trace = trace

	// 3. Ground-truth state after, diffed under the probe's rules.
	after := s.probe.Capture(ctx, env.StateProbe, tc.InitialState, probeAuthHeader, probeAuth)
	run.StateDelta = s.probe.Diff(env.StateProbe, before, after)
	evalResults = append(evalResults, s.probe.EvaluateRules(env.StateProbe, run.StateDelta)...)

	// 4. Run-level evals over the executed turns — the test's own checks plus
	// any ACTIVE policy rules bound to it (Increment 5).
	for _, ec := range s.effectiveEvals(tc) {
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
	// A policy rule that doesn't govern this scenario is reported, not run:
	// inconclusive never counts toward the gate, but the skip stays visible.
	if reason, ok := cfg.Config[policySkipKey].(string); ok && reason != "" {
		return inconclusiveResult(cfg, scope.TurnIndex, reason)
	}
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
