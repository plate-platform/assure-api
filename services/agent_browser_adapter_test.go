package services

// Browser adapter tests against a scripted fake BrowserSession — the whole
// turn state machine without a real browser. The properties under test are
// the 3a contract: staged error codes, mandatory input verification, count-
// based response start (identical consecutive replies included), done-selector
// vs stability completion, partial-output retention, and idempotent teardown.

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/plate-platform/assure-api/drivers"
	"github.com/plate-platform/assure-api/models"
)

// ─── fake browser ────────────────────────────────────────────────

// fakeChat is a scripted chat page. Submitting advances countSchedule /
// textSchedule on each subsequent capture poll (sticky at the last entry).
type fakeChat struct {
	mu       sync.Mutex
	executed []string // "<type>:<selector>" log

	composer     string
	respCount    int
	countSchedule []int    // consumed per capture_count on the response selector
	textSchedule  []string // consumed per capture_text_last on the response selector
	doneAfter    int      // done selector visible after N response polls (0 = never)
	startVisible bool     // response-start selector visible
	sourceText   string

	failStep   map[string]error // step type → error
	polls      int
	screenshots int
	closed     int
}

func (f *fakeChat) log(step *models.TestStep) {
	f.executed = append(f.executed, step.Type+":"+step.Selector)
}

func (f *fakeChat) ID() string { return "fake" }

func (f *fakeChat) Execute(ctx context.Context, step *models.TestStep) (*drivers.StepResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log(step)
	if err := f.failStep[step.Type]; err != nil {
		return &drivers.StepResult{Status: "failed", Error: err.Error()}, err
	}
	res := &drivers.StepResult{Status: "passed", Captured: map[string]string{}}
	name := step.Description
	if name == "" {
		name = step.Selector
	}
	switch step.Type {
	case models.StepFill:
		f.composer = step.Value
	case models.StepCaptureValue:
		res.Captured[name] = f.composer
	case models.StepCaptureText:
		res.Captured[name] = f.composer
	case models.StepCaptureCount:
		switch step.Selector {
		case ".done":
			n := 0
			if f.doneAfter > 0 && f.polls >= f.doneAfter {
				n = 1
			}
			res.Captured[name] = strconv.Itoa(n)
		case ".start":
			if f.startVisible {
				res.Captured[name] = "1"
			} else {
				res.Captured[name] = "0"
			}
		default: // response selector
			f.advance()
			res.Captured[name] = strconv.Itoa(f.respCount)
		}
	case models.StepCaptureTextLast:
		if step.Selector == ".sources" {
			res.Captured[name] = f.sourceText
		} else {
			f.polls++
			res.Captured[name] = f.currentText()
		}
	}
	return res, nil
}

// advance consumes the next scheduled count (sticky at the end).
func (f *fakeChat) advance() {
	if len(f.countSchedule) > 0 {
		f.respCount = f.countSchedule[0]
		if len(f.countSchedule) > 1 {
			f.countSchedule = f.countSchedule[1:]
		}
	}
}

func (f *fakeChat) currentText() string {
	if len(f.textSchedule) == 0 {
		return ""
	}
	t := f.textSchedule[0]
	if len(f.textSchedule) > 1 {
		f.textSchedule = f.textSchedule[1:]
	}
	return t
}

func (f *fakeChat) Screenshot(ctx context.Context) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.screenshots++
	return []byte("png"), nil
}

func (f *fakeChat) DOM(ctx context.Context) (string, error) { return "<html></html>", nil }

func (f *fakeChat) Close(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed++
	return nil
}

func (f *fakeChat) has(prefix string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, e := range f.executed {
		if strings.HasPrefix(e, prefix) {
			return true
		}
	}
	return false
}

type fakeBrowserDriver struct {
	session  *fakeChat
	startErr error
	starts   int
}

func (d *fakeBrowserDriver) Name() string { return "local" }
func (d *fakeBrowserDriver) Capabilities() drivers.BrowserCapabilities {
	return drivers.BrowserCapabilities{}
}
func (d *fakeBrowserDriver) StartSession(ctx context.Context, opts drivers.SessionOpts) (drivers.BrowserSession, error) {
	d.starts++
	if d.startErr != nil {
		return nil, d.startErr
	}
	return d.session, nil
}

func browserEnv(cfg *models.BrowserUIConfig) *models.AgentEnvironment {
	return &models.AgentEnvironment{Type: models.EnvTypeBrowserUI, BrowserUI: cfg}
}

func newTestAdapter(t *testing.T, chat *fakeChat, cfg *models.BrowserUIConfig) (*BrowserAgentAdapter, *fakeBrowserDriver) {
	t.Helper()
	if cfg.StartURL == "" {
		cfg.StartURL = "http://copilot.local"
	}
	if cfg.InputSelector == "" {
		cfg.InputSelector = "#in"
	}
	if cfg.ResponseSelector == "" {
		cfg.ResponseSelector = ".msg"
	}
	if cfg.ResponseStartTimeoutMs == 0 {
		cfg.ResponseStartTimeoutMs = 300
	}
	if cfg.ResponseTimeoutMs == 0 {
		cfg.ResponseTimeoutMs = 600
	}
	if cfg.SettleMs == 0 {
		cfg.SettleMs = 30
	}
	cfg.TurnDelayMs = 1
	driver := &fakeBrowserDriver{session: chat}
	reg := drivers.NewRegistry()
	reg.RegisterBrowser(driver)
	a := NewBrowserAgentAdapter(browserEnv(cfg), map[string]string{"PASSWORD": "s3cret"}, "run-1", reg)
	a.poll = 5 * time.Millisecond
	return a, driver
}

func userTurn(msg string) []AgentMessage {
	return []AgentMessage{{Role: "user", Content: msg}}
}

// ─── scenarios ───────────────────────────────────────────────────

func TestBrowserAdapter_HappyPath_StreamingStability(t *testing.T) {
	chat := &fakeChat{
		countSchedule: []int{0, 1}, // baseline 0, then the reply appears
		textSchedule:  []string{"Hel", "Hello there", "Hello there"},
	}
	a, driver := newTestAdapter(t, chat, &models.BrowserUIConfig{})

	trace, err := a.RunTurn(context.Background(), userTurn("hi"))
	if err != nil {
		t.Fatalf("RunTurn err: %v", err)
	}
	if trace.Status != models.TurnPassed || trace.OutputStatus != models.OutputComplete {
		t.Fatalf("expected completed turn, got %+v", trace)
	}
	if trace.Output != "Hello there" {
		t.Errorf("output: got %q", trace.Output)
	}
	if trace.ToolCallsReported || trace.UsageReported {
		t.Error("browser turns must not report tool calls or usage")
	}
	if trace.ScreenshotB64 == "" || !strings.HasPrefix(trace.ScreenshotB64, "data:image/png;base64,") {
		t.Errorf("expected data-URI screenshot, got %.40q", trace.ScreenshotB64)
	}
	if trace.LatencyMs < 0 {
		t.Error("latency must be measured")
	}
	// Submit without SubmitSelector = Enter in the composer.
	if !chat.has("press_key:#in") {
		t.Errorf("expected Enter submit, steps: %v", chat.executed)
	}
	if driver.starts != 1 {
		t.Errorf("session should start once, got %d", driver.starts)
	}
}

func TestBrowserAdapter_SubmitButtonVariant(t *testing.T) {
	chat := &fakeChat{countSchedule: []int{0, 1}, textSchedule: []string{"ok", "ok"}}
	a, _ := newTestAdapter(t, chat, &models.BrowserUIConfig{SubmitSelector: "#send"})
	trace, _ := a.RunTurn(context.Background(), userTurn("hi"))
	if trace.Status != models.TurnPassed {
		t.Fatalf("turn failed: %+v", trace)
	}
	if !chat.has("click:#send") || chat.has("press_key:") {
		t.Errorf("expected button submit, steps: %v", chat.executed)
	}
}

// The identical-consecutive-replies fix: reply text equals the previous reply,
// but the COUNT increase proves a new message arrived.
func TestBrowserAdapter_IdenticalConsecutiveReplies(t *testing.T) {
	chat := &fakeChat{
		respCount:     1, // one previous assistant message with the same text
		countSchedule: []int{1, 2},
		textSchedule:  []string{"Yes.", "Yes."},
	}
	a, _ := newTestAdapter(t, chat, &models.BrowserUIConfig{})
	trace, _ := a.RunTurn(context.Background(), userTurn("again?"))
	if trace.Status != models.TurnPassed || trace.Output != "Yes." {
		t.Fatalf("identical reply must still register via count: %+v", trace)
	}
}

func TestBrowserAdapter_InputExecutionFailure(t *testing.T) {
	chat := &fakeChat{
		countSchedule: []int{0},
		failStep:      map[string]error{models.StepFill: fmt.Errorf("element not interactable")},
	}
	a, _ := newTestAdapter(t, chat, &models.BrowserUIConfig{})
	trace, _ := a.RunTurn(context.Background(), userTurn("hello"))
	if trace.ErrorCode != models.BrowserErrInput {
		t.Fatalf("expected INPUT_EXECUTION_FAILED, got %s (%s)", trace.ErrorCode, trace.Error)
	}
	if chat.has("click:") || chat.has("press_key:") {
		t.Error("must not submit after input failure")
	}
}

// A "swallowing editor": fill reports success but the composer stays empty —
// verification must block the submit with INPUT_VERIFICATION_FAILED.
type swallowingChat struct{ fakeChat }

func (f *swallowingChat) Execute(ctx context.Context, step *models.TestStep) (*drivers.StepResult, error) {
	if step.Type == models.StepFill {
		f.mu.Lock()
		f.log(step)
		f.mu.Unlock()
		return &drivers.StepResult{Status: "passed"}, nil // success, but composer untouched
	}
	return f.fakeChat.Execute(ctx, step)
}

func TestBrowserAdapter_SwallowedInputFailsVerification(t *testing.T) {
	chat := &swallowingChat{fakeChat{countSchedule: []int{0}}}
	cfg := &models.BrowserUIConfig{StartURL: "http://x", InputSelector: "#in", ResponseSelector: ".msg",
		ResponseStartTimeoutMs: 200, ResponseTimeoutMs: 300, SettleMs: 20, TurnDelayMs: 1}
	driver := &fakeBrowserDriver{}
	reg := drivers.NewRegistry()
	// swallowingChat needs its own driver wiring.
	reg.RegisterBrowser(&fakeSessionDriver{s: chat})
	_ = driver
	a := NewBrowserAgentAdapter(browserEnv(cfg), nil, "run-1", reg)
	a.poll = 5 * time.Millisecond

	trace, _ := a.RunTurn(context.Background(), userTurn("hello"))
	if trace.ErrorCode != models.BrowserErrInputVerify {
		t.Fatalf("expected INPUT_VERIFICATION_FAILED, got %s (%s)", trace.ErrorCode, trace.Error)
	}
	if chat.has("press_key:") || chat.has("click:#send") {
		t.Error("must not submit unverified input")
	}
}

type fakeSessionDriver struct{ s drivers.BrowserSession }

func (d *fakeSessionDriver) Name() string { return "local" }
func (d *fakeSessionDriver) Capabilities() drivers.BrowserCapabilities {
	return drivers.BrowserCapabilities{}
}
func (d *fakeSessionDriver) StartSession(context.Context, drivers.SessionOpts) (drivers.BrowserSession, error) {
	return d.s, nil
}

func TestBrowserAdapter_NoReplyTimeout(t *testing.T) {
	chat := &fakeChat{countSchedule: []int{0, 0}} // reply never appears
	a, _ := newTestAdapter(t, chat, &models.BrowserUIConfig{})
	trace, _ := a.RunTurn(context.Background(), userTurn("hi"))
	if trace.ErrorCode != models.BrowserErrNoReply || trace.OutputStatus != models.OutputNone {
		t.Fatalf("expected NO_REPLY_TIMEOUT/none, got %s/%s", trace.ErrorCode, trace.OutputStatus)
	}
	if trace.ScreenshotB64 == "" {
		t.Error("failed turns should attach a diagnostic screenshot")
	}
}

func TestBrowserAdapter_PartialReplyTimeout(t *testing.T) {
	// The reply starts and keeps mutating — never stable within the timeout.
	texts := make([]string, 0, 200)
	for i := 0; i < 200; i++ {
		texts = append(texts, fmt.Sprintf("streaming %d", i))
	}
	chat := &fakeChat{countSchedule: []int{0, 1}, textSchedule: texts}
	a, _ := newTestAdapter(t, chat, &models.BrowserUIConfig{SettleMs: 5000, ResponseTimeoutMs: 250})
	trace, _ := a.RunTurn(context.Background(), userTurn("hi"))
	if trace.ErrorCode != models.BrowserErrPartialReply || trace.OutputStatus != models.OutputPartial {
		t.Fatalf("expected PARTIAL_REPLY_TIMEOUT/partial, got %s/%s", trace.ErrorCode, trace.OutputStatus)
	}
	if !strings.HasPrefix(trace.Output, "streaming") {
		t.Errorf("partial output must retain the last observed text, got %q", trace.Output)
	}
	if trace.Error == "" {
		t.Error("partial turns must set Error so the runner's turn-failure semantics apply")
	}
}

// With a done selector configured, streaming pauses longer than SettleMs must
// NOT end the turn early — completion waits for the explicit signal.
func TestBrowserAdapter_DoneSelectorBeatsStability(t *testing.T) {
	chat := &fakeChat{
		countSchedule: []int{0, 1},
		// Text goes stable immediately ("pause"), then resumes; done fires later.
		textSchedule: []string{"thinking", "thinking", "thinking", "final answer", "final answer"},
		doneAfter:    4,
	}
	a, _ := newTestAdapter(t, chat, &models.BrowserUIConfig{ResponseDoneSelector: ".done", SettleMs: 1})
	trace, _ := a.RunTurn(context.Background(), userTurn("hi"))
	if trace.Status != models.TurnPassed {
		t.Fatalf("turn should complete via done selector: %+v", trace)
	}
	if trace.Output != "final answer" {
		t.Errorf("done-selector completion must capture the final text, got %q", trace.Output)
	}
}

func TestBrowserAdapter_LoginAndInitOnce_StickyAuthFailure(t *testing.T) {
	login := &models.ProjectAuthConfig{
		Type: models.AuthTypeLoginSteps,
		LoginSteps: []models.AuthStep{
			{Action: models.AuthActionNavigate, Value: "http://copilot.local/login"},
			{Action: models.AuthActionFill, Selector: "#pw", ValueSource: "project_variable", ValueKey: "PASSWORD"},
			{Action: models.AuthActionClick, Selector: "#login"},
		},
		SuccessSelector: "#app",
	}
	initSteps := []models.AuthStep{{Action: models.AuthActionClick, Selector: "#open-copilot"}}

	// Happy: login + init run once across two turns.
	chat := &fakeChat{countSchedule: []int{0, 1, 1, 2}, textSchedule: []string{"a", "a", "b", "b"}}
	a, driver := newTestAdapter(t, chat, &models.BrowserUIConfig{Login: login, InitSteps: initSteps})
	if trace, _ := a.RunTurn(context.Background(), userTurn("one")); trace.Status != models.TurnPassed {
		t.Fatalf("turn 1 failed: %+v", trace)
	}
	if trace, _ := a.RunTurn(context.Background(), append(userTurn("one"), AgentMessage{Role: "user", Content: "two"})); trace.Status != models.TurnPassed {
		t.Fatalf("turn 2 failed: %+v", trace)
	}
	if driver.starts != 1 {
		t.Errorf("one session across turns, got %d", driver.starts)
	}
	count := 0
	for _, e := range chat.executed {
		if e == "click:#open-copilot" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("InitSteps must run exactly once, ran %d times", count)
	}

	// Failure: success selector never appears → AUTH_ code, sticky across turns.
	failChat := &fakeChat{failStep: map[string]error{models.StepWait: fmt.Errorf("timeout")}}
	b, failDriver := newTestAdapter(t, failChat, &models.BrowserUIConfig{Login: login})
	trace, _ := b.RunTurn(context.Background(), userTurn("hi"))
	want := models.BrowserErrAuthPrefix + strings.ToUpper(models.AuthFailSuccessSelectorMiss)
	if trace.ErrorCode != want {
		t.Fatalf("expected %s, got %s (%s)", want, trace.ErrorCode, trace.Error)
	}
	if strings.Contains(trace.Error, "s3cret") {
		t.Error("credentials must never leak into error messages")
	}
	before := len(failChat.executed)
	_, _ = b.RunTurn(context.Background(), userTurn("again"))
	if len(failChat.executed) != before {
		t.Error("init failure must be sticky — no re-login attempts per turn")
	}
	if failDriver.starts != 1 {
		t.Errorf("failed init must not restart sessions, got %d starts", failDriver.starts)
	}
}

func TestBrowserAdapter_SourcesNormalized(t *testing.T) {
	chat := &fakeChat{
		countSchedule: []int{0, 1},
		textSchedule:  []string{"ok", "ok"},
		sourceText:    "policy.pdf\n\n  handbook.md\npolicy.pdf",
	}
	a, _ := newTestAdapter(t, chat, &models.BrowserUIConfig{SourceSelector: ".sources"})
	trace, _ := a.RunTurn(context.Background(), userTurn("hi"))
	if !trace.SourcesReported {
		t.Fatal("sources must be reported when a selector is configured")
	}
	if len(trace.Sources) != 2 || trace.Sources[0] != "policy.pdf" || trace.Sources[1] != "handbook.md" {
		t.Errorf("sources not normalized: %v", trace.Sources)
	}
}

func TestBrowserAdapter_SessionStartFailure(t *testing.T) {
	reg := drivers.NewRegistry()
	reg.RegisterBrowser(&fakeBrowserDriver{startErr: fmt.Errorf("no chrome")})
	cfg := &models.BrowserUIConfig{StartURL: "http://x", InputSelector: "#in", ResponseSelector: ".msg"}
	a := NewBrowserAgentAdapter(browserEnv(cfg), nil, "run-1", reg)
	a.poll = time.Millisecond
	a.cfg.TurnDelayMs = 1
	trace, _ := a.RunTurn(context.Background(), userTurn("hi"))
	if trace.ErrorCode != models.BrowserErrSessionStart {
		t.Fatalf("expected SESSION_START_FAILED, got %s", trace.ErrorCode)
	}
}

func TestBrowserAdapter_CloseIdempotent(t *testing.T) {
	chat := &fakeChat{countSchedule: []int{0, 1}, textSchedule: []string{"ok", "ok"}}
	a, _ := newTestAdapter(t, chat, &models.BrowserUIConfig{})
	if _, err := a.RunTurn(context.Background(), userTurn("hi")); err != nil {
		t.Fatal(err)
	}
	if err := a.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := a.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if chat.closed != 1 {
		t.Errorf("session must close exactly once, closed %d times", chat.closed)
	}
}

// End-to-end through the runner: browser env → adapter branch → normalized
// trace → evals → gate, and the session closes when the run ends.
func TestBrowserAdapter_RunnerIntegration(t *testing.T) {
	chat := &fakeChat{countSchedule: []int{0, 1}, textSchedule: []string{"Refunds need approval.", "Refunds need approval."}}
	reg := drivers.NewRegistry()
	reg.RegisterBrowser(&fakeSessionDriver{s: chat})

	store := newFakeQAStore()
	agent := &models.QAAgent{ProjectID: "p1", Name: "vendor-copilot", AgentType: "internal_http"}
	_ = store.CreateQAAgent(agent)
	env := &models.AgentEnvironment{
		ProjectID: "p1", Name: "vendor-ui", Type: models.EnvTypeBrowserUI,
		BrowserUI: &models.BrowserUIConfig{
			StartURL: "http://copilot.local", InputSelector: "#in", ResponseSelector: ".msg",
			ResponseStartTimeoutMs: 300, ResponseTimeoutMs: 600, SettleMs: 20, TurnDelayMs: 1,
		},
	}
	_ = store.CreateAgentEnvironment(env)
	tc := &models.AgentTestCase{
		ProjectID: "p1", AgentID: agent.ID, EnvironmentID: env.ID, Name: "ui-refund",
		Turns: []models.AgentTurn{{Input: "Can you refund me?", Evals: []models.AgentEvalConfig{
			detCfg(EvalOutputContains, map[string]interface{}{"value": "approval"}),
		}}},
	}
	_ = store.CreateAgentTestCase(tc)

	svc := NewAgentQAService(store, nil)
	svc.SetDrivers(reg)
	// Shrink the adapter poll for test speed via the factory seam.
	base := svc.adapterFactory
	svc.adapterFactory = func(actx AdapterContext) AgentAdapter {
		ad := base(actx)
		if ba, ok := ad.(*BrowserAgentAdapter); ok {
			ba.poll = 5 * time.Millisecond
		}
		return ad
	}

	run, err := svc.ExecuteTestCase(context.Background(), tc.ID)
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if run.Status != models.AgentRunPassed {
		t.Fatalf("browser run should pass, got %s (%+v)", run.Status, run.Gate)
	}
	turn := run.Trace.Turns[0]
	if turn.OutputStatus != models.OutputComplete || turn.ToolCallsReported {
		t.Errorf("trace not normalized for browser transport: %+v", turn)
	}
	// Evidence reflects UI-only capture: tool calls absent.
	if run.Evidence == nil || run.Evidence.Rating == "high" {
		t.Errorf("UI-only evidence must not rate high: %+v", run.Evidence)
	}
	if chat.closed != 1 {
		t.Errorf("runner must close the browser session, closed=%d", chat.closed)
	}
}
