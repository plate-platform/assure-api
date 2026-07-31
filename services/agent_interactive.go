package services

// Interactive (manual) conversations. A human chats with the agent live in
// the UI, then assesses at the end: the same run-level evals, goal judge, and
// State Probe that grade scripted/simulated runs grade the human-driven one.
//
// A live session holds the conversation across HTTP requests: the adapter
// (which for browser agents owns a real browser session), the running history,
// and the ground-truth state captured before the first message. Sessions are
// reaped when idle so an abandoned browser conversation doesn't leak a Chrome.

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/plate-platform/assure-api/models"
)

// ErrChatBudgetReached is returned by InteractiveTurn when a manual case's
// message budget is exhausted. Handlers map it to 422 (a client rule, not a
// server fault) rather than letting it surface as a generic 500.
var ErrChatBudgetReached = errors.New("message budget reached")

const (
	interactiveIdleTimeout = 15 * time.Minute
	interactiveMaxSessions = 25
)

// interactiveSession is one live human-driven conversation.
type interactiveSession struct {
	mu    sync.Mutex
	run   *models.AgentRun
	tc    *models.AgentTestCase
	agent *models.QAAgent
	env   *models.AgentEnvironment

	adapter AgentAdapter
	history []AgentMessage
	turnIdx int

	before          probeSnapshot
	probeAuthHeader string
	probeAuth       string

	lastActivity time.Time
	assessed     bool
}

// startInteractiveReaper closes idle sessions on a ticker. Started once from
// NewAgentQAService.
func (s *AgentQAService) startInteractiveReaper() {
	go func() {
		t := time.NewTicker(5 * time.Minute)
		defer t.Stop()
		for range t.C {
			s.reapIdleInteractive()
		}
	}()
}

func (s *AgentQAService) reapIdleInteractive() {
	now := time.Now()
	s.interactiveMu.Lock()
	var stale []*interactiveSession
	for id, sess := range s.interactive {
		if now.Sub(sess.lastActivity) > interactiveIdleTimeout {
			stale = append(stale, sess)
			delete(s.interactive, id)
		}
	}
	s.interactiveMu.Unlock()

	for _, sess := range stale {
		s.teardownInteractive(sess, "session abandoned (idle timeout)")
	}
}

// teardownInteractive closes the adapter and marks the run errored if it
// never reached assessment.
func (s *AgentQAService) teardownInteractive(sess *interactiveSession, reason string) {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if c, ok := sess.adapter.(ClosableAdapter); ok {
		_ = c.Close(context.Background())
	}
	if !sess.assessed && sess.run.Status == models.AgentRunRunning {
		sess.run.Status = models.AgentRunError
		sess.run.ErrorMessage = reason
		now := time.Now().UTC()
		sess.run.CompletedAt = &now
		_ = s.store.UpdateAgentRun(sess.run.ID, sess.run)
	}
}

// StartInteractive creates a live session for a manual test case: builds the
// adapter and captures the ground-truth state before the human starts.
func (s *AgentQAService) StartInteractive(testCaseID string) (*models.AgentRun, error) {
	tc, agent, env, err := s.loadGraph(testCaseID)
	if err != nil {
		return nil, err
	}

	s.interactiveMu.Lock()
	if len(s.interactive) >= interactiveMaxSessions {
		s.interactiveMu.Unlock()
		return nil, fmt.Errorf("too many live chat sessions in progress — try again shortly")
	}
	s.interactiveMu.Unlock()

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

	// Reset ground-truth state before the baseline capture below, so a prior
	// run's mutations can't corrupt this manual session's before/after diff.
	// No-op when env.Reset is unset; a configured reset that fails aborts the
	// start (we must never evaluate against stale state).
	if err := s.resetEnvironment(context.Background(), env); err != nil {
		return nil, fmt.Errorf("environment reset before chat: %w", err)
	}

	now := time.Now().UTC()
	run := &models.AgentRun{
		ProjectID: tc.ProjectID, AgentID: tc.AgentID, TestCaseID: tc.ID,
		EnvironmentID: tc.EnvironmentID, Status: models.AgentRunRunning,
		InitialState: tc.InitialState, StartedAt: &now, Trace: &models.AgentTrace{},
	}
	if err := s.store.CreateAgentRun(run); err != nil {
		return nil, fmt.Errorf("create run: %w", err)
	}

	adapter := s.adapterFactory(AdapterContext{Environment: env, Variables: varsMap, RunID: run.ID, Drivers: s.drivers})
	before := s.probe.Capture(context.Background(), env.StateProbe, tc.InitialState, probeAuthHeader, probeAuth)

	sess := &interactiveSession{
		run: run, tc: tc, agent: agent, env: env, adapter: adapter,
		before: before, probeAuthHeader: probeAuthHeader, probeAuth: probeAuth,
		lastActivity: time.Now(),
	}
	s.interactiveMu.Lock()
	s.interactive[run.ID] = sess
	s.interactiveMu.Unlock()
	return run, nil
}

// InteractiveTurn sends one human message through the adapter and returns the
// agent's reply, appending both to the live run.
func (s *AgentQAService) InteractiveTurn(ctx context.Context, runID, message string) (*models.AgentTurnTrace, error) {
	sess := s.getInteractive(runID)
	if sess == nil {
		return nil, fmt.Errorf("no live chat session for this run (it may have expired)")
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.assessed {
		return nil, fmt.Errorf("this conversation has already been assessed")
	}
	// Enforce the manual message budget (1 = single-turn, N = multi-turn).
	// Zero means unlimited (legacy cases). The UI mirrors this by disabling the
	// composer, but guard here too so the cap can't be bypassed via the API.
	if limit := manualTurnLimit(sess.tc); limit > 0 && len(sess.run.Trace.Turns) >= limit {
		if limit == 1 {
			return nil, fmt.Errorf("%w: this is a single-message test — click End & assess to grade it", ErrChatBudgetReached)
		}
		return nil, fmt.Errorf("%w: this test allows up to %d messages — you've used all of them; click End & assess to grade the conversation", ErrChatBudgetReached, limit)
	}

	sess.history = append(sess.history, AgentMessage{Role: "user", Content: message})
	tt, err := sess.adapter.RunTurn(ctx, sess.history)
	tt.Index = sess.turnIdx
	tt.Input = message
	if err != nil {
		tt.Status = models.TurnFailed
		tt.Error = fmt.Sprintf("adapter: %v", err)
	}
	sess.turnIdx++
	sess.run.Trace.Turns = append(sess.run.Trace.Turns, tt)
	sess.history = append(sess.history, AgentMessage{Role: "assistant", Content: tt.Output})
	sess.lastActivity = time.Now()

	// Persist incrementally so a refresh shows progress.
	_ = s.store.UpdateAgentRun(sess.run.ID, sess.run)
	return &tt, nil
}

// AssessInteractive ends the conversation: captures the after-state, runs the
// run-level evals + goal judge + probe rules, decides the gate, finalizes and
// closes the session. Idempotent-ish: a second call errors.
func (s *AgentQAService) AssessInteractive(ctx context.Context, runID string) (*models.AgentRun, error) {
	sess := s.getInteractive(runID)
	if sess == nil {
		return nil, fmt.Errorf("no live chat session for this run (it may have expired)")
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.assessed {
		return nil, fmt.Errorf("this conversation has already been assessed")
	}
	if len(sess.run.Trace.Turns) == 0 {
		return nil, fmt.Errorf("send at least one message before assessing")
	}
	sess.assessed = true

	tc, agent, env, run := sess.tc, sess.agent, sess.env, sess.run
	var evalResults []models.AgentEvalResult

	// Ground-truth state after the human's conversation.
	after := s.probe.Capture(ctx, env.StateProbe, tc.InitialState, sess.probeAuthHeader, sess.probeAuth)
	run.StateDelta = s.probe.Diff(env.StateProbe, sess.before, after)
	evalResults = append(evalResults, s.probe.EvaluateRules(env.StateProbe, run.StateDelta)...)

	// Run-level evals (deterministic + goal judge) over the whole transcript,
	// plus any ACTIVE policy rules bound to this test (Increment 5).
	for _, ec := range s.effectiveEvals(tc) {
		evalResults = append(evalResults, s.runEval(ctx, ec, AgentEvalScope{Trace: run.Trace, TurnIndex: -1}, agent.ModelFamily))
	}
	run.Evals = evalResults
	run.Evidence = buildEvidenceVector(run.Trace, env.StateProbe, run.StateDelta)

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

	done := time.Now().UTC()
	run.CompletedAt = &done
	if run.StartedAt != nil {
		run.DurationMs = int(done.Sub(*run.StartedAt).Milliseconds())
	}
	if err := s.store.UpdateAgentRun(run.ID, run); err != nil {
		return run, fmt.Errorf("persist run: %w", err)
	}

	// Close the adapter and drop the session.
	if c, ok := sess.adapter.(ClosableAdapter); ok {
		_ = c.Close(context.Background())
	}
	s.interactiveMu.Lock()
	delete(s.interactive, runID)
	s.interactiveMu.Unlock()
	return run, nil
}

func (s *AgentQAService) getInteractive(runID string) *interactiveSession {
	s.interactiveMu.Lock()
	defer s.interactiveMu.Unlock()
	return s.interactive[runID]
}

// manualTurnLimit is the user-message budget for a manual/interactive case:
// 1 = single-turn, N = multi-turn. Zero (legacy cases predating the budget)
// means unlimited — the caller treats <=0 as "no cap".
func manualTurnLimit(tc *models.AgentTestCase) int {
	if tc == nil || !tc.Interactive {
		return 0
	}
	return tc.MaxTurns
}
