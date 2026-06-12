package services

// Layer 3 — progress guard + intent (docs/autopilot-guardrails-architecture.md
// §3/§4 Layer-3 rows, Appendix C item 3, Appendix D "progress guard / stall
// aggregation", FC2/FC12).
//
// The autopilot loop can spin without making progress in two ways the existing
// stops miss:
//   FC2  — a no-op flap: the planner re-issues an action that "succeeds" at the
//          executor but changes no observable state (e.g. clicking a nav link
//          that's already the current page), burning silently to maxSteps.
//   FC12 — a no_match / unanchored / failed-heal livelock: the planner bounces
//          between recoverable failures that, counted in separate buckets, never
//          individually trip a cap.
//
// The progress guard folds BOTH into ONE stall bucket: any iteration that makes
// no observable state change increments it; any real progress resets it; N
// consecutive no-progress iterations stops the run with a precise reason
// (RunFlag progress_stalled) instead of a silent max-steps burn.
//
// Flag: ASSURE_PROGRESS_GUARD = off | shadow (default) | on.
//   off    — no guard.
//   shadow — compute + LOG "would stop (progress_stalled)"; never stops.
//   on     — stop the run at the threshold with a RunFlag + reason.

import (
	"fmt"
	"os"
	"strings"

	"github.com/plate-platform/assure-api/models"
)

type progressGuardModeT int

const (
	pgOff progressGuardModeT = iota
	pgShadow
	pgOn
)

func progressGuardMode() progressGuardModeT {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("ASSURE_PROGRESS_GUARD"))) {
	case "off", "0", "false", "disabled":
		return pgOff
	case "on", "enforce", "true", "1":
		return pgOn
	}
	return pgShadow
}

const (
	progressStallThreshold = 3
	progressWindow         = 8 // how many recent signatures count as "seen"
)

// progressGuard tracks consecutive no-observable-progress iterations. Progress
// means reaching a state NOT seen in the recent window — not merely a state
// different from the immediately previous one. This catches the oscillation
// flap (open↔close↔open↔close, A↔B↔A↔B) that a "consecutive identical
// signature" check misses, because each leg of the oscillation differs from
// its predecessor yet revisits a recent state and makes no forward progress.
type progressGuard struct {
	recent    []string
	window    int
	stall     int
	threshold int
}

func newProgressGuard() *progressGuard {
	return &progressGuard{window: progressWindow, threshold: progressStallThreshold}
}

func (g *progressGuard) seen(sig string) bool {
	for _, s := range g.recent {
		if s == sig {
			return true
		}
	}
	return false
}

func (g *progressGuard) remember(sig string) {
	if sig == "" {
		return
	}
	g.recent = append(g.recent, sig)
	if len(g.recent) > g.window {
		g.recent = g.recent[len(g.recent)-g.window:]
	}
}

func (g *progressGuard) trip(label string) (bool, string) {
	if g.stall >= g.threshold {
		if label != "" {
			return true, fmt.Sprintf("no observable progress across %d consecutive steps (last: %s)", g.stall, label)
		}
		return true, fmt.Sprintf("no observable progress across %d consecutive steps", g.stall)
	}
	return false, ""
}

// stateSignature is the coarse, STABLE fingerprint the guard compares across
// steps. Deliberately excludes the comet-tree hash and element counts: on a
// live-feed app (the target stock ticker) those jitter every frame, which would
// make every step look like "progress" and defeat the guard (FC2). Route +
// dialog count + editable-focus capture navigational/surface progress; the
// scroll-position bucket lets a stuck scroll flap (repeatedly "scroll to find
// X" when already at the bottom) register as no-progress while a legitimate
// progressive scroll that reveals new content reads as progress.
func stateSignature(route string, dialogCount int, editableFocus bool, scrollY int) string {
	return fmt.Sprintf("%s|d=%d|f=%t|y=%d", route, dialogCount, editableFocus, scrollY/100)
}

// recordStep folds one completed iteration into the stall bucket.
//   eligible   — false for signal-free intents the caller excludes
//                (wait/hover/screenshot/done, and non-Enter key presses):
//                ignored entirely (neither counts nor resets). NOTE scroll IS
//                eligible — its scrollY component in the signature lets a stuck
//                scroll flap stall while a content-revealing scroll progresses.
//   failed     — the step errored after recovery: no progress.
//   isFill     — type/fill/select: inherently progress (a multi-field form has
//                no surface delta on the 2nd+ field — FC9 sibling — yet IS
//                progressing; never count those as stalled).
//   sig        — post-action stateSignature ("" when unavailable, e.g. failure).
// Returns (stalled, reason) when the threshold is reached.
func (g *progressGuard) recordStep(sig string, eligible, failed, isFill bool) (bool, string) {
	if !eligible {
		return false, ""
	}
	// A fill is inherently progress; reaching a state NOT in the recent window
	// is progress. Everything else (failure, or revisiting a recent state —
	// the oscillation/no-op flap) is no progress.
	progressed := !failed && (isFill || (sig != "" && !g.seen(sig)))
	g.remember(sig)
	if progressed {
		g.stall = 0
		return false, ""
	}
	g.stall++
	return g.trip("")
}

// bump folds a non-step recovery event (planner no_match, unanchored target,
// re-observe) into the same bucket so the FC12 livelock — bouncing between
// recoverable failures that never individually trip a cap — trips the shared
// stall cap. Returns (stalled, reason) at the threshold.
func (g *progressGuard) bump(label string) (bool, string) {
	g.stall++
	return g.trip(label)
}

// inferIntent derives an ActionIntent from the Layer-2 ExpectedEffect when the
// planner did not declare one. One function, no per-app code.
func inferIntent(effect ExpectedEffect) *models.ActionIntent {
	switch effect {
	case EffectOpensSurface:
		return &models.ActionIntent{Kind: "open_surface", ExpectSurfaceDelta: 1}
	case EffectClosesSurface:
		return &models.ActionIntent{Kind: "close_surface", ExpectSurfaceDelta: -1}
	case EffectSubmitsForm, EffectMutatesCollection:
		return &models.ActionIntent{Kind: "submit"}
	case EffectFillsField, EffectSelectsOption:
		return &models.ActionIntent{Kind: "fill_field"}
	case EffectNavigates:
		return &models.ActionIntent{Kind: "navigate"}
	case EffectObserveOnly:
		return &models.ActionIntent{Kind: "inspect", ObserveOnly: true}
	}
	return nil
}
