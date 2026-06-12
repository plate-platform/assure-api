package services

import (
	"fmt"
	"testing"
)

func TestProgressGuardModeFlag(t *testing.T) {
	cases := []struct {
		val  string
		want progressGuardModeT
	}{
		{"", pgShadow},
		{"shadow", pgShadow},
		{"off", pgOff},
		{"0", pgOff},
		{"disabled", pgOff},
		{"on", pgOn},
		{"enforce", pgOn},
		{"1", pgOn},
	}
	for _, c := range cases {
		t.Setenv("ASSURE_PROGRESS_GUARD", c.val)
		if got := progressGuardMode(); got != c.want {
			t.Errorf("ASSURE_PROGRESS_GUARD=%q: want %v, got %v", c.val, c.want, got)
		}
	}
}

// FC2: a no-op flap — N consecutive eligible steps with the same signature and
// no fill — must stall at the threshold.
func TestProgressGuardNoOpFlap(t *testing.T) {
	g := newProgressGuard()
	sig := stateSignature("https://app/dash", 0, false, 0)
	// First step establishes the baseline (counts as progress: sig != "").
	if stalled, _ := g.recordStep(sig, true, false, false); stalled {
		t.Fatal("first step should not stall")
	}
	// Steps 2 and 3 repeat the same sig → stall increments to 2, then 3.
	if stalled, _ := g.recordStep(sig, true, false, false); stalled {
		t.Fatal("second identical step should not yet stall (stall=1)")
	}
	if stalled, _ := g.recordStep(sig, true, false, false); stalled {
		t.Fatal("third identical step should not yet stall (stall=2)")
	}
	stalled, reason := g.recordStep(sig, true, false, false)
	if !stalled {
		t.Fatalf("fourth identical step should stall (stall=3), got reason=%q", reason)
	}
}

// Real navigational progress resets the stall bucket.
func TestProgressGuardResetsOnProgress(t *testing.T) {
	g := newProgressGuard()
	s1 := stateSignature("https://app/a", 0, false, 0)
	s2 := stateSignature("https://app/b", 0, false, 0)
	g.recordStep(s1, true, false, false) // baseline
	g.recordStep(s1, true, false, false) // stall=1
	if stalled, _ := g.recordStep(s2, true, false, false); stalled {
		t.Fatal("progress to a new route must reset stall, not trip it")
	}
	// After reset it takes the full threshold again.
	g.recordStep(s2, true, false, false) // stall=1
	g.recordStep(s2, true, false, false) // stall=2
	if stalled, _ := g.recordStep(s2, true, false, false); !stalled {
		t.Fatal("should stall after threshold repeats post-reset")
	}
}

// Multi-field fills have no surface delta but ARE progress (FC9 sibling) — they
// must never be counted toward the stall.
func TestProgressGuardFillsAreProgress(t *testing.T) {
	g := newProgressGuard()
	sig := stateSignature("https://app/form", 1, true, 0) // dialog open, same sig throughout
	for i := 0; i < 6; i++ {
		if stalled, _ := g.recordStep(sig, true, false, true); stalled {
			t.Fatalf("fill step %d must not stall", i)
		}
	}
}

// Observe-only steps (scroll/wait) neither count nor reset.
func TestProgressGuardObserveOnlyIgnored(t *testing.T) {
	g := newProgressGuard()
	sig := stateSignature("https://app/x", 0, false, 0)
	g.recordStep(sig, true, false, false) // baseline, stall=0
	g.recordStep(sig, true, false, false) // stall=1
	// Two observe-only steps in the middle must not advance or reset.
	g.recordStep(sig, false, false, false)
	g.recordStep(sig, false, false, false)
	g.recordStep(sig, true, false, false) // stall=2
	if stalled, _ := g.recordStep(sig, true, false, false); !stalled {
		t.Fatal("observe-only steps must not reset the stall; threshold should still trip")
	}
}

// Failed steps count as no-progress and aggregate with no-change successes in
// one bucket (FC12).
func TestProgressGuardFailuresCount(t *testing.T) {
	g := newProgressGuard()
	// Failure (no sig), then two more failures → stall to 3.
	g.recordStep("", true, true, false) // stall=1
	g.recordStep("", true, true, false) // stall=2
	if stalled, _ := g.recordStep("", true, true, false); !stalled {
		t.Fatal("three consecutive failed steps must stall")
	}
}

// Stuck-scroll flap: scrolling that doesn't move (already at the bottom) keeps
// the same signature and stalls; a progressive scroll that changes scrollY is
// progress and resets.
func TestProgressGuardStuckScroll(t *testing.T) {
	g := newProgressGuard()
	// Progressive scrolls — scrollY advances → each is progress, never stalls.
	for i := 0; i < 5; i++ {
		sig := stateSignature("https://app/feed", 0, false, i*600)
		if stalled, _ := g.recordStep(sig, true, false, false); stalled {
			t.Fatalf("progressive scroll %d must not stall", i)
		}
	}
	// Now stuck at the bottom — scrollY frozen → same sig → stalls at threshold.
	bottom := stateSignature("https://app/feed", 0, false, 4800)
	g.recordStep(bottom, true, false, false) // baseline at bottom
	g.recordStep(bottom, true, false, false) // stall=1
	g.recordStep(bottom, true, false, false) // stall=2
	if stalled, _ := g.recordStep(bottom, true, false, false); !stalled {
		t.Fatal("stuck scroll at the bottom must stall at the threshold")
	}
}

// Oscillation flap: open↔close↔open↔close revisits two states forever. Each
// leg differs from its immediate predecessor (dialogCount flips) but makes no
// forward progress — the windowed "seen recently" check must catch it where a
// consecutive-identical check would not.
func TestProgressGuardOscillation(t *testing.T) {
	g := newProgressGuard()
	open := stateSignature("https://app/profile", 1, false, 0)  // Edit-profile modal open
	closed := stateSignature("https://app/profile", 0, false, 0) // modal closed
	// First open + first close are each NEW states → progress.
	g.recordStep(open, true, false, false)   // new, reset
	g.recordStep(closed, true, false, false) // new, reset
	// From here every leg revisits a recent state → stall accrues.
	g.recordStep(open, true, false, false)   // seen → stall1
	g.recordStep(closed, true, false, false) // seen → stall2
	stalled, _ := g.recordStep(open, true, false, false) // seen → stall3
	if !stalled {
		t.Fatal("open↔close oscillation must stall once both states are recently seen")
	}
}

// A flow that revisits a page but makes real progress in between must NOT
// stall (e.g. add A → back to list → add B → back to list).
func TestProgressGuardRevisitWithProgressDoesNotStall(t *testing.T) {
	g := newProgressGuard()
	list := stateSignature("https://app/list", 0, false, 0)
	g.recordStep(list, true, false, false) // new
	for i := 0; i < 5; i++ {
		detail := stateSignature(fmt.Sprintf("https://app/item/%d", i), 0, false, 0) // distinct route each time
		if stalled, _ := g.recordStep(detail, true, false, false); stalled {
			t.Fatalf("new detail page %d must reset stall", i)
		}
		if stalled, _ := g.recordStep(list, true, false, false); stalled {
			t.Fatalf("revisit %d must only stall1 (intervening progress resets)", i)
		}
	}
}

func TestProgressGuardBumpLivelock(t *testing.T) {
	g := newProgressGuard()
	g.bump("no_match")
	g.bump("no_match")
	if stalled, reason := g.bump("no_match"); !stalled || reason == "" {
		t.Fatal("three bumps must trip the shared stall cap with a reason")
	}
}

func TestInferIntent(t *testing.T) {
	if it := inferIntent(EffectObserveOnly); it == nil || !it.ObserveOnly {
		t.Fatalf("observe_only effect must infer ObserveOnly intent, got %+v", it)
	}
	if it := inferIntent(EffectOpensSurface); it == nil || it.ExpectSurfaceDelta != 1 {
		t.Fatalf("opens_surface must infer +1 surface delta, got %+v", it)
	}
	if it := inferIntent(EffectClosesSurface); it == nil || it.ExpectSurfaceDelta != -1 {
		t.Fatalf("closes_surface must infer -1 surface delta, got %+v", it)
	}
	if it := inferIntent(EffectFillsField); it == nil || it.Kind != "fill_field" || it.ObserveOnly {
		t.Fatalf("fills_field must infer fill_field, non-observe, got %+v", it)
	}
	if it := inferIntent(EffectUnknown); it != nil {
		t.Fatalf("unknown effect must infer nil intent, got %+v", it)
	}
}
