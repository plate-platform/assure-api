package services

// Layer 4 — discovery → freeze (docs/autopilot-guardrails-architecture.md
// §2.3/§5, rollout §6 item 5).
//
// A step reaches freezeStep only after the executor confirmed the action
// worked AND verification confirmed the effect. The frozen ResolvedHandle is
// by construction a selector that provably resolved — never an invented
// string — and PostState is the deterministic oracle replay asserts against.
// Freezing is WRITE-ONLY in the discovery path (additive `omitempty` fields on
// TestStep, persisted through the existing GeneratedSteps JSON — no
// migration); ReplayAutonomous (replay.go) is the reader.
//
// Flag: ASSURE_FREEZE = on (default) | off. Default-on is safe per rollout §6:
// nothing reads the frozen fields until a replay is explicitly requested.

import (
	"os"
	"strings"
	"time"

	"github.com/plate-platform/assure-api/models"
)

func freezeEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("ASSURE_FREEZE"))) {
	case "off", "0", "false", "disabled":
		return false
	}
	return true
}

// frozenElementFields carries the snapshot-derived identity of the element a
// step targeted (looked up from the comet tree entry by id). Zero-valued
// fields are simply omitted from the persisted handle.
type frozenElementFields struct {
	CometID     string
	TagName     string
	Role        string
	Text        string
	AriaLabel   string
	Placeholder string
	InputType   string
}

// buildFrozenHandle constructs the persisted handle for a step that just
// executed successfully. resolvedSelector is the selector that won (the
// step's promoted robust selector); strategy comes from the last successful
// ClickResult when the robust-click pipeline recorded one.
// durableSelector reports whether a selector survives sessions: comet ids are
// snapshot-scoped and "visual-fallback-coords" is the coordinate-path
// sentinel, not a selector.
func durableSelector(sel string) bool {
	return sel != "" && sel != "visual-fallback-coords" && !strings.HasPrefix(sel, "[data-comet-id='")
}

func buildFrozenHandle(step *models.TestStep, el frozenElementFields) *models.ElementHandle {
	resolved := strings.TrimSpace(step.Selector)
	// Never freeze a non-durable anchor as the resolved selector; fall back to
	// the robust alternative when promotion hasn't swapped them yet.
	if !durableSelector(resolved) {
		resolved = ""
		for _, alt := range step.AlternativeSelectors {
			if durableSelector(alt) {
				resolved = alt
				break
			}
		}
	}
	if resolved == "" && len(step.Coordinate) < 2 {
		return nil // nothing durable to freeze
	}
	strategy := "selector"
	for i := len(step.ClickResults) - 1; i >= 0; i-- {
		if step.ClickResults[i].Success {
			if t := step.ClickResults[i].Strategy.Type; t != "" {
				strategy = t
			}
			if s := strings.TrimSpace(step.ClickResults[i].Selector); durableSelector(s) {
				resolved = s // the selector that actually won inside the click pipeline
			}
			break
		}
	}
	if resolved == "" {
		strategy = "coordinate"
	}
	return &models.ElementHandle{
		CometID:          el.CometID,
		TagName:          el.TagName,
		Role:             el.Role,
		Text:             el.Text,
		AriaLabel:        el.AriaLabel,
		Placeholder:      el.Placeholder,
		InputType:        el.InputType,
		ResolvedSelector: resolved,
		ResolvedStrategy: strategy,
		Coordinate:       step.Coordinate,
		CapturedAt:       time.Now(),
	}
}

// fingerprintFromObserved distills a settle-gated ObservedState into the lean
// replay oracle.
func fingerprintFromObserved(o ObservedState) *models.StepFingerprint {
	return &models.StepFingerprint{
		URL:           o.Route,
		Title:         o.Title,
		DialogCount:   o.DialogCount(),
		EditableFocus: o.EditableFocus,
	}
}

// fingerprintFromLegacy builds the oracle from the legacy overlay observation
// when Layer-2 state capture is off.
func fingerprintFromLegacy(obs overlayObs, url string) *models.StepFingerprint {
	return &models.StepFingerprint{
		URL:           normalizeStateURL(url),
		Title:         obs.Title,
		DialogCount:   obs.Dialogs,
		EditableFocus: obs.EditableFocus,
	}
}

// replaySkippable reports whether replay should skip a recorded step entirely:
// discovery dead-ends (failed steps that a later retry superseded) and
// planner-control verbs that have no replay semantics.
func replaySkippable(st models.TestStep) bool {
	if st.Status == "failed" {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(st.Action)) {
	case "done", "no_match":
		return true
	}
	return false
}

// HasFrozenSteps reports whether a scenario carries enough frozen artifacts to
// replay LLM-free: at least one replayable step, and every replayable ELEMENT
// step (click/type/fill/select) has a usable frozen anchor. Navigate/scroll/
// wait/press steps replay from their own fields and need no handle; failed
// discovery dead-ends are skipped by replay and don't block it.
func HasFrozenSteps(steps []models.TestStep) bool {
	any := false
	for _, st := range steps {
		if replaySkippable(st) {
			continue
		}
		any = true
		if !isElementAction(st.Action) {
			continue
		}
		if st.ResolvedHandle == nil {
			return false
		}
		if st.ResolvedHandle.ResolvedSelector == "" && len(st.ResolvedHandle.Coordinate) < 2 {
			return false
		}
	}
	return any
}
