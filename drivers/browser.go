// Package drivers defines pluggable interfaces for browser execution, AI
// providers, and persistence — the seams that let enterprise impls (Browserbase,
// OpenAI/Anthropic/Gemini, alternative stores) plug into the OSS service
// without forking. See plans/oss-enterprise-split/03-assure.md.
package drivers

import (
	"context"
	"time"

	"github.com/plate-platform/assure-api/models"
)

// BrowserDriver opens browser sessions. Each impl ("local", "browserbase", …)
// registers itself with the Registry at server startup.
type BrowserDriver interface {
	Name() string
	StartSession(ctx context.Context, opts SessionOpts) (BrowserSession, error)
	Capabilities() BrowserCapabilities
}

// BrowserCapabilities advertises which optional features a driver supports.
// Callers must not assume capabilities — type-assert to the relevant sub-
// interface (e.g. RecordableSession) when a feature is needed.
type BrowserCapabilities struct {
	SupportsRecording     bool
	SupportsElementPicker bool
	SupportsLiveStream    bool
	CostPerMinute         float64 // 0 for local
}

// SessionOpts carries per-session configuration. Driver-specific extensions
// go in Metadata to keep the core surface stable.
type SessionOpts struct {
	ProjectID   string
	BaseURL     string
	Viewport    Viewport
	UserAgent   string
	Timeout     time.Duration
	Headless    bool
	Environment string // dev | staging | prod — for variable resolution
	Metadata    map[string]any
}

// Viewport is the initial browser window size. Zero values mean driver default.
type Viewport struct {
	Width  int
	Height int
}

// BrowserSession is the active handle returned by StartSession. Callers must
// Close() it when done — drivers may hold OS processes or cloud sessions.
type BrowserSession interface {
	ID() string
	Execute(ctx context.Context, step *models.TestStep) (*StepResult, error)
	Screenshot(ctx context.Context) ([]byte, error)
	DOM(ctx context.Context) (string, error)
	Close(ctx context.Context) error
}

// StepResult is the outcome of executing a single TestStep against a session.
type StepResult struct {
	Status     string                 // passed | failed | healed | skipped
	Error      string                 // populated when Status == "failed"
	Screenshot []byte                 // optional post-step screenshot
	Duration   time.Duration          // wall-clock execution time
	Captured   map[string]string      // values captured by capture_* steps
	Metadata   map[string]interface{} // driver-specific extras
}

// RecordableSession is an optional capability. Enterprise impls that record
// sessions for replay/debugging implement this; OSS local sessions do not.
type RecordableSession interface {
	BrowserSession
	StartRecording(ctx context.Context) error
	StopRecording(ctx context.Context) (*Recording, error)
}

// Recording is the artifact produced by a RecordableSession.
type Recording struct {
	URL         string        // replay URL (e.g. Browserbase session URL)
	Format      string        // mp4 | webm | har
	Bytes       []byte        // inline recording, optional
	Duration    time.Duration
	StartedAt   time.Time
	CompletedAt time.Time
}
