package services

// Browser adapter (Agent QA Increment 3a) — tests UI-only agents by driving
// their web UI through the existing browser engine (local chromedp / cloud
// Browserbase via drivers.Registry).
//
// Lifecycle: session + login + InitSteps happen lazily on the first RunTurn
// (the factory stays synchronous; failures land in trace.Error per the
// adapter contract). Each turn: rate-limit → input + verify → submit →
// response-START detection (new assistant message via capture_count, or an
// explicit start selector) → response-COMPLETION (done selector, else text
// stability) → capture last reply text / sources / screenshot.
//
// Failures carry stage-based ErrorCodes (models.BrowserErr*) so a browser
// configuration/transport failure is never mistaken for an agent-quality
// failure. Partial replies keep the last observed text in Output with
// OutputStatus=partial AND trace.Error set — the runner's existing
// turn-failure semantics apply unchanged; partial text is for humans, never
// silently evaluated as a completed reply.
//
// Browser specialization ends at AgentTurnTrace normalization: tool calls and
// usage are honestly unreported, and nothing downstream knows the transport.

import (
	"context"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/plate-platform/assure-api/drivers"
	"github.com/plate-platform/assure-api/models"
)

// BrowserAgentAdapter drives one browser conversation per run.
type BrowserAgentAdapter struct {
	env      *models.AgentEnvironment
	cfg      *models.BrowserUIConfig
	vars     map[string]string
	runID    string
	registry *drivers.Registry
	// poll is the start/completion polling cadence (tests shrink it).
	poll time.Duration

	mu        sync.Mutex
	session   drivers.BrowserSession
	initDone  bool
	initFail  *browserFailure // sticky: init failures repeat on every turn
	turnCount int
	closeOnce sync.Once
}

// browserFailure pairs the stage-based code with the human-readable message.
type browserFailure struct {
	code string
	msg  string
}

// NewBrowserAgentAdapter builds the adapter for one run.
func NewBrowserAgentAdapter(env *models.AgentEnvironment, vars map[string]string, runID string, registry *drivers.Registry) *BrowserAgentAdapter {
	return &BrowserAgentAdapter{
		env: env, cfg: env.BrowserUI, vars: vars, runID: runID, registry: registry,
		poll: 500 * time.Millisecond,
	}
}

var _ AgentAdapter = (*BrowserAgentAdapter)(nil)
var _ ClosableAdapter = (*BrowserAgentAdapter)(nil)

// ─── config defaults ─────────────────────────────────────────────

func (a *BrowserAgentAdapter) startTimeout() time.Duration {
	return msOr(a.cfg.ResponseStartTimeoutMs, 30000)
}
func (a *BrowserAgentAdapter) respTimeout() time.Duration {
	return msOr(a.cfg.ResponseTimeoutMs, 120000)
}
func (a *BrowserAgentAdapter) settle() time.Duration { return msOr(a.cfg.SettleMs, 1500) }
func (a *BrowserAgentAdapter) turnDelay() time.Duration { return msOr(a.cfg.TurnDelayMs, 2000) }
func (a *BrowserAgentAdapter) screenshotPolicy() string {
	if a.cfg.ScreenshotPolicy == "" {
		return models.ScreenshotAll
	}
	return a.cfg.ScreenshotPolicy
}

func msOr(ms, def int) time.Duration {
	if ms <= 0 {
		ms = def
	}
	return time.Duration(ms) * time.Millisecond
}

// ─── AgentAdapter ────────────────────────────────────────────────

func (a *BrowserAgentAdapter) RunTurn(ctx context.Context, history []AgentMessage) (models.AgentTurnTrace, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	trace := models.AgentTurnTrace{
		Status:       models.TurnFailed,
		OutputStatus: models.OutputNone,
	}
	if len(history) > 0 {
		trace.Input = history[len(history)-1].Content
	}
	if a.cfg == nil {
		trace.Error = "environment has no browser_ui configuration"
		trace.ErrorCode = models.BrowserErrExecution
		return trace, nil
	}

	// §12.2 rate limit between turns.
	if a.turnCount > 0 {
		select {
		case <-ctx.Done():
			trace.Error = "run cancelled"
			trace.ErrorCode = models.BrowserErrExecution
			return trace, nil
		case <-time.After(a.turnDelay()):
		}
	}
	a.turnCount++

	if fail := a.ensureStarted(ctx); fail != nil {
		a.failTurn(ctx, &trace, fail, "")
		return trace, nil
	}

	a.executeTurn(ctx, &trace)
	return trace, nil
}

// Close shuts the browser session down exactly once (fresh shutdown ctx, per
// the ScenarioRunner pattern).
func (a *BrowserAgentAdapter) Close(ctx context.Context) error {
	var err error
	a.closeOnce.Do(func() {
		if a.session != nil {
			closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			err = a.session.Close(closeCtx)
		}
	})
	return err
}

// ─── initialization: session → login → InitSteps ─────────────────

func (a *BrowserAgentAdapter) ensureStarted(ctx context.Context) *browserFailure {
	if a.initFail != nil {
		return a.initFail
	}
	if a.initDone {
		return nil
	}

	fail := a.doStart(ctx)
	if fail != nil {
		a.initFail = fail // sticky — don't re-login on every turn after a hard failure
		return fail
	}
	a.initDone = true
	return nil
}

func (a *BrowserAgentAdapter) doStart(ctx context.Context) *browserFailure {
	name := a.cfg.Browser
	if name == "" {
		name = "local" // explicit default — never silently burn cloud minutes
	}
	driver, err := a.registry.Browser(name)
	if err != nil {
		return &browserFailure{models.BrowserErrSessionStart, fmt.Sprintf("browser driver %q unavailable: %v", name, err)}
	}
	session, err := driver.StartSession(ctx, drivers.SessionOpts{
		ProjectID: a.env.ProjectID,
		BaseURL:   a.cfg.StartURL,
		Headless:  true,
		Metadata:  map[string]any{"agent_qa_run": a.runID},
	})
	if err != nil {
		return &browserFailure{models.BrowserErrSessionStart, fmt.Sprintf("start browser session: %v", err)}
	}
	a.session = session

	// Login (optional). Failure codes reuse the AuthResult vocabulary with
	// the AUTH_ stage prefix so MFA/CAPTCHA/etc. stay precise.
	if a.cfg.Login != nil && a.cfg.Login.Type == models.AuthTypeLoginSteps {
		if fail := a.runAuthSteps(ctx, a.cfg.Login.LoginSteps, models.BrowserErrAuthPrefix); fail != nil {
			return fail
		}
		if sel := a.cfg.Login.SuccessSelector; sel != "" {
			timeout := a.cfg.Login.AuthTimeoutSeconds
			if timeout <= 0 {
				timeout = models.AuthTimeoutDefaultSeconds
			}
			if err := a.execStep(ctx, models.TestStep{
				Type: models.StepWait, Selector: sel, Timeout: timeout * 1000,
			}); err != nil {
				return &browserFailure{
					models.BrowserErrAuthPrefix + strings.ToUpper(models.AuthFailSuccessSelectorMiss),
					fmt.Sprintf("login success selector %q not found: %v", sel, err),
				}
			}
		}
	}

	// InitSteps: open the copilot, start a fresh conversation.
	if fail := a.runAuthSteps(ctx, a.cfg.InitSteps, ""); fail != nil {
		return &browserFailure{models.BrowserErrInit, fail.msg}
	}
	return nil
}

// runAuthSteps executes AuthSteps through the driver session, resolving
// credential variables and mapping wait_for_visible → wait (the local driver
// has no wait_for_visible verb).
func (a *BrowserAgentAdapter) runAuthSteps(ctx context.Context, steps []models.AuthStep, codePrefix string) *browserFailure {
	stageCode := func(authFail string) string {
		if codePrefix == "" {
			return models.BrowserErrInit
		}
		return codePrefix + strings.ToUpper(authFail)
	}
	for i, as := range steps {
		ts, err := as.ToTestStep(a.vars)
		if err != nil {
			return &browserFailure{stageCode(models.AuthFailMissingVariable),
				fmt.Sprintf("step %d (%s): %v", i+1, as.Action, err)}
		}
		if ts.Type == models.StepWaitForVisible {
			ts.Type = models.StepWait
		}
		if ts.Timeout <= 0 {
			ts.Timeout = 15000
		}
		if err := a.execStep(ctx, ts); err != nil {
			if as.Optional {
				continue
			}
			// Never echo ts.Value — it may be a resolved credential.
			return &browserFailure{stageCode(models.AuthFailStepFailed),
				fmt.Sprintf("step %d (%s on %q) failed: %v", i+1, as.Action, as.Selector, err)}
		}
	}
	return nil
}

// ─── turn state machine ──────────────────────────────────────────

func (a *BrowserAgentAdapter) executeTurn(ctx context.Context, trace *models.AgentTurnTrace) {
	message := trace.Input

	// Baseline: how many assistant messages exist before this turn.
	baselineCount, err := a.captureCount(ctx, a.cfg.ResponseSelector)
	if err != nil {
		a.failTurn(ctx, trace, &browserFailure{models.BrowserErrExecution,
			fmt.Sprintf("read response baseline (%q): %v", a.cfg.ResponseSelector, err)}, "")
		return
	}

	// Input.
	if err := a.execStep(ctx, models.TestStep{
		Type: models.StepFill, Selector: a.cfg.InputSelector, Value: message, Timeout: 15000,
	}); err != nil {
		a.failTurn(ctx, trace, &browserFailure{models.BrowserErrInput,
			fmt.Sprintf("enter message into %q: %v", a.cfg.InputSelector, err)}, "")
		return
	}

	// Mandatory verification: the composer must actually contain the message.
	// A browser step reporting success does not prove the app accepted it.
	if got, ok := a.verifyInput(ctx, message); !ok {
		a.failTurn(ctx, trace, &browserFailure{models.BrowserErrInputVerify,
			fmt.Sprintf("composer does not contain the intended message (saw %q) — not submitting", truncateText(got, 120))}, "")
		return
	}

	// Submit. Latency measurement starts here.
	submitAt := time.Now()
	var submitErr error
	if a.cfg.SubmitSelector != "" {
		submitErr = a.execStep(ctx, models.TestStep{Type: models.StepClick, Selector: a.cfg.SubmitSelector, Timeout: 10000})
	} else {
		submitErr = a.execStep(ctx, models.TestStep{Type: models.StepPressKey, Selector: a.cfg.InputSelector, Value: "Enter", Timeout: 10000})
	}
	if submitErr != nil {
		a.failTurn(ctx, trace, &browserFailure{models.BrowserErrSubmit, fmt.Sprintf("submit failed: %v", submitErr)}, "")
		return
	}

	// Response START: a new assistant message appears (count increase), or
	// the explicit start selector shows up. Distinct from completion — "never
	// started" and "started but stalled" are different failures.
	started, lastText := a.awaitResponseStart(ctx, baselineCount)
	if !started {
		trace.LatencyMs = time.Since(submitAt).Milliseconds()
		a.failTurn(ctx, trace, &browserFailure{models.BrowserErrNoReply,
			fmt.Sprintf("no reply detected within %s", a.startTimeout())}, "")
		return
	}

	// Response COMPLETION: explicit done selector when configured, else
	// bounded text stabilization.
	finalText, complete := a.awaitResponseComplete(ctx, lastText)
	trace.LatencyMs = time.Since(submitAt).Milliseconds()

	if !complete {
		// Partial: keep the last observed text for humans; Error stays set so
		// the runner's turn-failure semantics apply.
		trace.Output = finalText
		a.failTurn(ctx, trace, &browserFailure{models.BrowserErrPartialReply,
			fmt.Sprintf("reply started but did not complete within %s", a.respTimeout())}, models.OutputPartial)
		return
	}

	trace.Output = finalText
	trace.OutputStatus = models.OutputComplete
	trace.Status = models.TurnPassed
	a.captureSources(ctx, trace)
	if a.screenshotPolicy() == models.ScreenshotAll {
		trace.ScreenshotB64 = a.screenshotB64(ctx)
	}
}

// awaitResponseStart polls until a new assistant message exists (or the start
// selector appears). Returns the latest observed reply text alongside.
func (a *BrowserAgentAdapter) awaitResponseStart(ctx context.Context, baselineCount int) (bool, string) {
	deadline := time.Now().Add(a.startTimeout())
	for {
		if count, err := a.captureCount(ctx, a.cfg.ResponseSelector); err == nil && count > baselineCount {
			text, _ := a.captureTextLast(ctx, a.cfg.ResponseSelector)
			return true, text
		}
		if sel := a.cfg.ResponseStartSelector; sel != "" {
			if n, err := a.captureCount(ctx, sel); err == nil && n > 0 {
				text, _ := a.captureTextLast(ctx, a.cfg.ResponseSelector)
				return true, text
			}
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return false, ""
		}
		if !sleepCtx(ctx, a.poll) {
			return false, ""
		}
	}
}

// awaitResponseComplete returns the final text and whether generation
// finished (done selector, or text stable for SettleMs) before the timeout.
func (a *BrowserAgentAdapter) awaitResponseComplete(ctx context.Context, lastText string) (string, bool) {
	deadline := time.Now().Add(a.respTimeout())
	stableSince := time.Now()

	for {
		if time.Now().After(deadline) || ctx.Err() != nil {
			return lastText, false
		}
		if !sleepCtx(ctx, a.poll) {
			return lastText, false
		}

		text, err := a.captureTextLast(ctx, a.cfg.ResponseSelector)
		if err == nil && text != lastText {
			lastText = text
			stableSince = time.Now()
		}

		if sel := a.cfg.ResponseDoneSelector; sel != "" {
			// Explicit completion signal — the strongest mechanism; stability
			// is irrelevant while it's configured (streaming pauses must not
			// end the turn early).
			if n, err := a.captureCount(ctx, sel); err == nil && n > 0 {
				if text, err := a.captureTextLast(ctx, a.cfg.ResponseSelector); err == nil {
					lastText = text
				}
				return lastText, true
			}
			continue
		}

		// Fallback: text stability.
		if lastText != "" && time.Since(stableSince) >= a.settle() {
			return lastText, true
		}
	}
}

// verifyInput reads the composer back and compares (whitespace-normalized).
func (a *BrowserAgentAdapter) verifyInput(ctx context.Context, message string) (string, bool) {
	sel := a.cfg.InputVerificationSelector
	if sel == "" {
		sel = a.cfg.InputSelector
	}
	// Form fields expose .value; contenteditable exposes text. Try both.
	got, err := a.captureOne(ctx, models.StepCaptureValue, sel)
	if err != nil || strings.TrimSpace(got) == "" {
		got, _ = a.captureOne(ctx, models.StepCaptureText, sel)
	}
	norm := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	return got, norm(got) == norm(message)
}

func (a *BrowserAgentAdapter) captureSources(ctx context.Context, trace *models.AgentTurnTrace) {
	if a.cfg.SourceSelector == "" {
		return
	}
	trace.SourcesReported = true
	raw, err := a.captureTextLast(ctx, a.cfg.SourceSelector)
	if err != nil {
		return
	}
	seen := map[string]bool{}
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || seen[line] {
			continue
		}
		seen[line] = true
		trace.Sources = append(trace.Sources, line)
	}
}

// failTurn stamps the failure and attempts a diagnostic screenshot (which
// must never replace the original error).
func (a *BrowserAgentAdapter) failTurn(ctx context.Context, trace *models.AgentTurnTrace, fail *browserFailure, outputStatus string) {
	trace.Status = models.TurnFailed
	trace.Error = fail.msg
	trace.ErrorCode = fail.code
	if outputStatus == "" {
		outputStatus = models.OutputNone
	}
	trace.OutputStatus = outputStatus
	if a.screenshotPolicy() != models.ScreenshotOff {
		trace.ScreenshotB64 = a.screenshotB64(ctx)
	}
}

// ─── driver helpers ──────────────────────────────────────────────

func (a *BrowserAgentAdapter) execStep(ctx context.Context, step models.TestStep) error {
	if a.session == nil {
		return fmt.Errorf("no browser session")
	}
	res, err := a.session.Execute(ctx, &step)
	if err != nil {
		return err
	}
	if res != nil && res.Status == "failed" {
		return fmt.Errorf("%s", res.Error)
	}
	return nil
}

// captureOne executes a capture step and returns its single captured value.
func (a *BrowserAgentAdapter) captureOne(ctx context.Context, verb, selector string) (string, error) {
	if a.session == nil {
		return "", fmt.Errorf("no browser session")
	}
	step := models.TestStep{Type: verb, Selector: selector, Description: "v", Timeout: 10000}
	res, err := a.session.Execute(ctx, &step)
	if err != nil {
		return "", err
	}
	if res == nil || res.Captured == nil {
		return "", fmt.Errorf("%s returned no captured value", verb)
	}
	return res.Captured["v"], nil
}

func (a *BrowserAgentAdapter) captureCount(ctx context.Context, selector string) (int, error) {
	v, err := a.captureOne(ctx, models.StepCaptureCount, selector)
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return 0, fmt.Errorf("capture_count returned %q", v)
	}
	return n, nil
}

func (a *BrowserAgentAdapter) captureTextLast(ctx context.Context, selector string) (string, error) {
	return a.captureOne(ctx, models.StepCaptureTextLast, selector)
}

func (a *BrowserAgentAdapter) screenshotB64(ctx context.Context) string {
	if a.session == nil {
		return ""
	}
	shotCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	buf, err := a.session.Screenshot(shotCtx)
	if err != nil || len(buf) == 0 {
		return ""
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf)
}

// sleepCtx sleeps d or returns false when ctx is done.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

func truncateText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
