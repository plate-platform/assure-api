package services

import (
	"testing"

	"github.com/plate-platform/assure-api/models"
)

func TestFreezeEnabledFlag(t *testing.T) {
	cases := []struct {
		val  string
		want bool
	}{
		{"", true}, // default ON (write-only, rollout §6)
		{"on", true},
		{"1", true},
		{"off", false},
		{"0", false},
		{"disabled", false},
	}
	for _, c := range cases {
		t.Setenv("ASSURE_FREEZE", c.val)
		if got := freezeEnabled(); got != c.want {
			t.Errorf("ASSURE_FREEZE=%q: want %v, got %v", c.val, c.want, got)
		}
	}
}

func TestBuildFrozenHandleNeverFreezesCometID(t *testing.T) {
	// Pre-promotion shape: Selector is the comet id, robust alt follows.
	step := &models.TestStep{
		Action:               "click",
		Selector:             "[data-comet-id='42']",
		AlternativeSelectors: []string{"#cmodal-post-btn"},
	}
	h := buildFrozenHandle(step, frozenElementFields{CometID: "42", TagName: "button", Text: "Post"})
	if h == nil || h.ResolvedSelector != "#cmodal-post-btn" {
		t.Fatalf("expected robust selector frozen, got %+v", h)
	}
	if h.CometID != "42" || h.TagName != "button" {
		t.Fatalf("element identity not carried: %+v", h)
	}

	// Nothing durable at all → no handle.
	bare := &models.TestStep{Action: "click", Selector: "[data-comet-id='7']"}
	if h := buildFrozenHandle(bare, frozenElementFields{}); h != nil {
		t.Fatalf("comet-only step must not freeze a handle, got %+v", h)
	}

	// Coordinate-only is a valid last-resort anchor.
	coord := &models.TestStep{Action: "click", Selector: "[data-comet-id='7']", Coordinate: []int{100, 200}}
	if h := buildFrozenHandle(coord, frozenElementFields{}); h == nil || h.ResolvedStrategy != "coordinate" {
		t.Fatalf("coordinate-only step must freeze a coordinate handle, got %+v", h)
	}
}

func TestBuildFrozenHandleUsesWinningClickResult(t *testing.T) {
	step := &models.TestStep{
		Action:   "click",
		Selector: ".promoted-selector",
		ClickResults: []models.ClickResult{
			{Success: false, Selector: ".lost"},
			{Success: true, Selector: ".actual-winner", Strategy: models.ClickStrategy{Type: "search"}},
		},
	}
	h := buildFrozenHandle(step, frozenElementFields{})
	if h == nil || h.ResolvedSelector != ".actual-winner" || h.ResolvedStrategy != "search" {
		t.Fatalf("expected winning click-result selector+strategy, got %+v", h)
	}
}

func TestHasFrozenSteps(t *testing.T) {
	frozenClick := models.TestStep{Action: "click", Status: "passed",
		ResolvedHandle: &models.ElementHandle{ResolvedSelector: "#go"}}
	bareClick := models.TestStep{Action: "click", Status: "passed"}
	nav := models.TestStep{Action: "navigate", Status: "passed", Value: "https://app/"}
	failedDeadEnd := models.TestStep{Action: "type", Status: "failed"}
	done := models.TestStep{Action: "done", Status: "passed"}

	if !HasFrozenSteps([]models.TestStep{nav, frozenClick}) {
		t.Fatal("nav + frozen click must be replayable")
	}
	if HasFrozenSteps([]models.TestStep{nav, bareClick}) {
		t.Fatal("an element step without a handle must block replay")
	}
	if !HasFrozenSteps([]models.TestStep{nav, failedDeadEnd, frozenClick}) {
		t.Fatal("failed dead-ends must not block replay")
	}
	if HasFrozenSteps([]models.TestStep{done}) {
		t.Fatal("only skippable steps → not replayable")
	}
	if HasFrozenSteps(nil) {
		t.Fatal("empty steps → not replayable")
	}
}

func TestSeedStepFromHandle(t *testing.T) {
	step := &models.TestStep{
		Action:               "click",
		Selector:             ".rotted",
		AlternativeSelectors: []string{"[data-comet-id='5']", ".alt-ok", ""},
		ResolvedHandle:       &models.ElementHandle{ResolvedSelector: "#frozen", Coordinate: []int{10, 20}},
	}
	seedStepFromHandle(step)
	if step.Selector != "#frozen" {
		t.Fatalf("selector not seeded from handle: %q", step.Selector)
	}
	for _, a := range step.AlternativeSelectors {
		if a == "" || a == "[data-comet-id='5']" {
			t.Fatalf("stale/empty alternative survived: %v", step.AlternativeSelectors)
		}
	}
	if len(step.Coordinate) != 2 || step.Coordinate[0] != 10 {
		t.Fatalf("coordinate not seeded: %v", step.Coordinate)
	}

	// A comet-id primary with no handle must be stripped, not executed.
	stale := &models.TestStep{Action: "click", Selector: "[data-comet-id='9']"}
	seedStepFromHandle(stale)
	if stale.Selector != "" {
		t.Fatalf("stale comet selector must be stripped, got %q", stale.Selector)
	}
}

func TestReplaySkippable(t *testing.T) {
	if !replaySkippable(models.TestStep{Action: "click", Status: "failed"}) {
		t.Fatal("failed steps are skippable")
	}
	if !replaySkippable(models.TestStep{Action: "done"}) || !replaySkippable(models.TestStep{Action: "no_match"}) {
		t.Fatal("done/no_match are skippable")
	}
	if replaySkippable(models.TestStep{Action: "click", Status: "passed"}) {
		t.Fatal("passed click is not skippable")
	}
}
