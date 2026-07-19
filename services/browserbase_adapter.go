package services

// Plan 03 Phase 2b — Browserbase adapter.
//
// BrowserbaseDriver wraps the existing *BrowserbaseService and exposes it via
// the package-level drivers.BrowserDriver interface so callers (and Plan 03
// Phase 2f's enterprise repo) can compose against the seam instead of the
// concrete service type. The underlying step-execution logic in browserbase.go
// is untouched.

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/plate-platform/assure-api/drivers"
	"github.com/plate-platform/assure-api/models"
)

// BrowserbaseDriver implements drivers.BrowserDriver against a configured
// BrowserbaseService. Each StartSession produces a Browserbase cloud session
// (the local-session path remains accessible via the legacy
// BrowserbaseService.CreateSessionWithType("local") API and the lightweight
// drivers.LocalBrowserDriver).
type BrowserbaseDriver struct {
	bb *BrowserbaseService
}

// NewBrowserbaseDriver constructs the adapter. bb must be non-nil — call sites
// gate construction on the Browserbase API key being present.
func NewBrowserbaseDriver(bb *BrowserbaseService) *BrowserbaseDriver {
	if bb == nil {
		panic("services: NewBrowserbaseDriver called with nil BrowserbaseService")
	}
	return &BrowserbaseDriver{bb: bb}
}

// Compile-time check.
var _ drivers.BrowserDriver = (*BrowserbaseDriver)(nil)

func (d *BrowserbaseDriver) Name() string { return "browserbase" }

func (d *BrowserbaseDriver) Capabilities() drivers.BrowserCapabilities {
	return drivers.BrowserCapabilities{
		SupportsRecording:     true,
		SupportsElementPicker: true,
		SupportsLiveStream:    true,
		// Browserbase pricing is per-minute; the precise figure is account-
		// specific so we leave it 0 here and let the enterprise cost aggregator
		// override.
		CostPerMinute: 0,
	}
}

func (d *BrowserbaseDriver) StartSession(ctx context.Context, opts drivers.SessionOpts) (drivers.BrowserSession, error) {
	session, err := d.bb.CreateSessionWithType(ctx, "cloud")
	if err != nil {
		return nil, fmt.Errorf("browserbase: start session: %w", err)
	}
	// A session without a live chromedp context cannot execute anything —
	// fail here instead of letting chromedp.Run panic on a nil context.
	if session.ChromeCtx == nil {
		_ = d.bb.StopSession(session.ID)
		return nil, fmt.Errorf("browserbase: session %s has no connected browser context", session.ID)
	}

	if opts.BaseURL != "" {
		if err := chromedp.Run(session.ChromeCtx, chromedp.Navigate(opts.BaseURL)); err != nil {
			_ = d.bb.StopSession(session.ID)
			return nil, fmt.Errorf("browserbase: initial navigate %q: %w", opts.BaseURL, err)
		}
	}

	return &browserbaseSession{
		bb:      d.bb,
		session: session,
	}, nil
}

// browserbaseSession adapts the concrete *BrowserSession to the
// drivers.BrowserSession + drivers.RecordableSession surfaces. Recording is
// implicit on Browserbase — every cloud session is recorded — so
// StartRecording is a no-op and StopRecording returns the live-view replay URL.
type browserbaseSession struct {
	bb        *BrowserbaseService
	session   *BrowserSession
	closeOnce sync.Once

	recMu        sync.Mutex
	recordingAt  time.Time
	isRecording  bool
}

var (
	_ drivers.BrowserSession     = (*browserbaseSession)(nil)
	_ drivers.RecordableSession  = (*browserbaseSession)(nil)
)

func (s *browserbaseSession) ID() string { return s.session.ID }

func (s *browserbaseSession) Execute(ctx context.Context, step *models.TestStep) (*drivers.StepResult, error) {
	start := time.Now()
	// executeStep reads its chromedp executor from the context, so we pass the
	// session's ChromeCtx rather than the caller's ctx. If the caller's ctx
	// carries a deadline we honour it via context.WithTimeout below.
	stepCtx := s.session.ChromeCtx
	if deadline, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		stepCtx, cancel = context.WithDeadline(s.session.ChromeCtx, deadline)
		defer cancel()
	}

	// The agent-QA capture verbs postdate the legacy executeStep dispatcher —
	// handle them here so both drivers expose identical semantics.
	switch strings.ToLower(strings.TrimSpace(step.Type)) {
	case "capture_count", "capture_text_last":
		return s.executeCapture(stepCtx, step, start)
	}

	err := s.bb.executeStep(stepCtx, step)
	res := &drivers.StepResult{
		Status:   "passed",
		Duration: time.Since(start),
	}
	if step.Screenshot != nil {
		res.Screenshot = step.Screenshot
	}
	if err != nil {
		res.Status = "failed"
		res.Error = err.Error()
		return res, err
	}
	return res, nil
}

// executeCapture mirrors the local driver's capture_count / capture_text_last
// implementations (drivers/local_browser.go) on the Browserbase chromedp ctx.
func (s *browserbaseSession) executeCapture(stepCtx context.Context, step *models.TestStep, start time.Time) (*drivers.StepResult, error) {
	name := step.Description
	if name == "" {
		name = step.Selector
	}
	var js string
	switch strings.ToLower(strings.TrimSpace(step.Type)) {
	case "capture_count":
		js = fmt.Sprintf(`String(document.querySelectorAll(%q).length)`, step.Selector)
	case "capture_text_last":
		js = fmt.Sprintf(
			`(()=>{const els=document.querySelectorAll(%q);if(!els.length)return '';const el=els[els.length-1];return el.innerText??el.textContent??'';})()`,
			step.Selector)
	}
	var out string
	res := &drivers.StepResult{Status: "passed"}
	if err := chromedp.Run(stepCtx, chromedp.Evaluate(js, &out)); err != nil {
		res.Status = "failed"
		res.Error = err.Error()
		res.Duration = time.Since(start)
		return res, err
	}
	res.Captured = map[string]string{name: strings.TrimSpace(out)}
	res.Duration = time.Since(start)
	return res, nil
}

func (s *browserbaseSession) Screenshot(ctx context.Context) ([]byte, error) {
	var buf []byte
	if err := chromedp.Run(s.session.ChromeCtx, chromedp.FullScreenshot(&buf, 80)); err != nil {
		return nil, err
	}
	return buf, nil
}

func (s *browserbaseSession) DOM(ctx context.Context) (string, error) {
	var html string
	if err := chromedp.Run(s.session.ChromeCtx, chromedp.OuterHTML("html", &html, chromedp.ByQuery)); err != nil {
		return "", err
	}
	return html, nil
}

func (s *browserbaseSession) Close(ctx context.Context) error {
	var err error
	s.closeOnce.Do(func() {
		err = s.bb.StopSession(s.session.ID)
	})
	return err
}

// StartRecording is a no-op for Browserbase cloud sessions — recording is
// implicit and starts when the session is created. We track the start time so
// StopRecording can compute a sensible Duration.
func (s *browserbaseSession) StartRecording(ctx context.Context) error {
	if s.session.IsLocal {
		return fmt.Errorf("browserbase: local session does not support recording (use enterprise recorder)")
	}
	s.recMu.Lock()
	defer s.recMu.Unlock()
	if s.isRecording {
		return nil
	}
	s.isRecording = true
	s.recordingAt = s.session.CreatedAt
	if s.recordingAt.IsZero() {
		s.recordingAt = time.Now()
	}
	return nil
}

func (s *browserbaseSession) StopRecording(ctx context.Context) (*drivers.Recording, error) {
	if s.session.IsLocal {
		return nil, fmt.Errorf("browserbase: local session has no recording")
	}
	s.recMu.Lock()
	defer s.recMu.Unlock()
	url := s.session.LiveViewURL
	if url == "" {
		url = s.session.DebuggerURL
	}
	if url == "" {
		return nil, fmt.Errorf("browserbase: session %s has no replay URL", s.session.ID)
	}
	now := time.Now()
	rec := &drivers.Recording{
		URL:         url,
		Format:      formatFromURL(url),
		StartedAt:   s.recordingAt,
		CompletedAt: now,
	}
	if !s.recordingAt.IsZero() {
		rec.Duration = now.Sub(s.recordingAt)
	}
	s.isRecording = false
	return rec, nil
}

func formatFromURL(u string) string {
	// Browserbase replay URLs are interactive web pages, not raw video files.
	// We surface the page format here; future cloud providers serving mp4/webm
	// directly should override.
	if strings.Contains(u, "browserbase.com") {
		return "browserbase-replay"
	}
	return "html"
}
