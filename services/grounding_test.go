package services

import (
	"testing"

	"github.com/plate-platform/assure-api/models"
)

func TestClassifyGrounding(t *testing.T) {
	s := &BrowserbaseService{}
	ids := map[string]bool{"5": true, "12": true}

	cases := []struct {
		name   string
		step   models.TestStep
		wantG  bool
		wantSt string
	}{
		{"non-element action is always grounded", models.TestStep{Action: "navigate", Selector: "x"}, true, "non-element-action"},
		{"visual-fallback-coords sentinel is grounded", models.TestStep{Action: "click", Selector: "visual-fallback-coords"}, true, "coordinate"},
		{"explicit coordinate is grounded", models.TestStep{Action: "type", Coordinate: []int{100, 200}, Selector: "anything"}, true, "coordinate"},
		{"live comet-id is grounded", models.TestStep{Action: "click", Selector: "[data-comet-id='5']"}, true, "comet-id"},
		{"stale comet-id is unanchored", models.TestStep{Action: "click", Selector: "[data-comet-id='99']"}, false, "stale-comet-id"},
		{"empty selector is unanchored", models.TestStep{Action: "click", Selector: ""}, false, "empty-selector"},
		// nil session → selectorMatchCount can't run (-2) → do NOT penalize (FC4 fix [4]).
		{"invented selector, no session → eval-unavailable (grounded, not killed)", models.TestStep{Action: "type", Selector: "textarea.foo"}, true, "eval-unavailable"},
	}
	for _, c := range cases {
		g, st := s.classifyGrounding(nil, &c.step, ids)
		if g != c.wantG || st != c.wantSt {
			t.Errorf("%s: got (%v, %q), want (%v, %q)", c.name, g, st, c.wantG, c.wantSt)
		}
	}
}

func TestGroundingModeDefault(t *testing.T) {
	t.Setenv("ASSURE_GROUNDING", "")
	if groundingMode() != groundShadow {
		t.Errorf("default ASSURE_GROUNDING must be shadow, got %s", groundingMode())
	}
	t.Setenv("ASSURE_GROUNDING", "on")
	if groundingMode() != groundEnforce {
		t.Errorf("ASSURE_GROUNDING=on must be enforce")
	}
	t.Setenv("ASSURE_GROUNDING", "off")
	if groundingMode() != groundOff {
		t.Errorf("ASSURE_GROUNDING=off must be off")
	}
}
