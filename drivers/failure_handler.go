package drivers

import (
	"context"

	"github.com/plate-platform/assure-api/models"
)

// StepFailureHandler is the seam for pluggable step-failure recovery — Plan 03
// Phase 2d.
//
// When a step fails during a test run, the runner consults its registered
// handlers in registration order. The first handler to return ok=true "wins":
// its returned *models.TestStep replaces the failed step and is retried. A
// handler that can't (or shouldn't) recover a given failure returns
// (nil, false) and the runner moves on to the next handler — or, if none
// handle it, records the step as failed.
//
// OSS ships zero handlers, so by default a failed step stays failed. The seam
// exists so:
//
//   - Enterprise can register an AI self-healing handler
//     (healers.NewAISelectorHealer) that rewrites broken selectors via an
//     AIProvider — see plans/oss-enterprise-split/03-assure.md, the
//     cmd/assure-enterprise wiring.
//   - The community can write deterministic handlers (e.g. a regex-based
//     selector normaliser, a "scroll then retry" handler) and register them
//     without forking the runner.
//
// Contract notes for implementers:
//   - Handlers must be safe for concurrent use — multiple runs may invoke the
//     same handler instance simultaneously.
//   - Handlers must not mutate the input step; return a copy.
//   - The returned step should be self-contained and immediately re-runnable.
//   - Honour ctx cancellation — a handler doing network/LLM calls must abort
//     when ctx is done.
type StepFailureHandler interface {
	// Name identifies the handler in run logs and healed-step provenance.
	Name() string

	// OnSelectorMismatch is invoked when a step failed because its selector
	// did not resolve to an element (element not found, ambiguous match, etc).
	// cause is the underlying execution error. Return (healedStep, true) to
	// supply a replacement, or (nil, false) to decline.
	OnSelectorMismatch(ctx context.Context, step *models.TestStep, cause error) (*models.TestStep, bool)

	// OnTimeout is invoked when a step failed because it exceeded its deadline
	// (slow navigation, element never became visible, etc). Return
	// (healedStep, true) to supply a replacement, or (nil, false) to decline.
	OnTimeout(ctx context.Context, step *models.TestStep, cause error) (*models.TestStep, bool)
}
