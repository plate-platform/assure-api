package generator

import (
	"context"
	"time"
)

// Generator renders a project's native test cases into an on-disk workspace.
// MVP has one implementation: playwright.Renderer (Playwright TypeScript).
type Generator interface {
	Generate(ctx context.Context, projectID string, opts Options) (*Result, error)
}

// Options controls a single Generate call.
type Options struct {
	Framework string // MVP: must be CurrentFramework
	Language  string // MVP: must be CurrentLanguage

	// Force overrides the dirty-state guard. Use only when the caller has
	// confirmed the user wants to discard local edits on a generated (but not
	// detached) workspace. Force never overrides detached state.
	Force bool

	// Regenerate distinguishes regenerate from first-time generate for audit
	// logging and for the Tx 1 ineligibility messages. Generate handlers set
	// this when they call into the generator.
	Regenerate bool
}

// Result is the per-call summary returned to the API layer.
type Result struct {
	WorkspacePath     string
	WorkspaceChecksum string
	FilesWritten      []string
	LastGeneratedAt   time.Time

	// PreviousChecksum is empty on first-time generate.
	PreviousChecksum string
}
