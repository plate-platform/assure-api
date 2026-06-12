package services

import "testing"

func st(dialogs int, opts ...func(*ObservedState)) ObservedState {
	o := ObservedState{Route: "https://app/x", Collections: map[string]int{}}
	for i := 0; i < dialogs; i++ {
		o.Dialogs = append(o.Dialogs, DialogObs{Role: "dialog"})
	}
	for _, f := range opts {
		f(&o)
	}
	return o
}

func withRoute(r string) func(*ObservedState) { return func(o *ObservedState) { o.Route = r } }
func withFocus(f *FieldObs) func(*ObservedState) {
	return func(o *ObservedState) { o.EditableFocus = f != nil; o.FocusedField = f }
}
func withToasts(t, e int) func(*ObservedState) {
	return func(o *ObservedState) { o.ToastCount = t; o.ErrorCount = e }
}
func withColl(name string, n int) func(*ObservedState) {
	return func(o *ObservedState) { o.Collections[name] = n }
}

func TestComputeStateDeltaBasics(t *testing.T) {
	before := st(0)
	after := st(1, withRoute("https://app/y"))
	d := ComputeStateDelta(before, after)
	if !d.URLChanged || !d.DialogAppeared || d.DialogClosed || d.NoVisibleChange {
		t.Fatalf("unexpected delta: %+v", d)
	}

	d = ComputeStateDelta(st(1), st(0))
	if !d.DialogClosed || d.DialogAppeared {
		t.Fatalf("expected DialogClosed: %+v", d)
	}

	d = ComputeStateDelta(st(0), st(0))
	if !d.NoVisibleChange {
		t.Fatalf("expected NoVisibleChange: %+v", d)
	}
}

func TestComputeStateDeltaField(t *testing.T) {
	// Same field, hash changed → FieldValueChanged.
	b := st(0, withFocus(&FieldObs{Tag: "input", Name: "title", ValueLen: 0, ValueHash: "a"}))
	a := st(0, withFocus(&FieldObs{Tag: "input", Name: "title", ValueLen: 9, ValueHash: "b"}))
	if d := ComputeStateDelta(b, a); !d.FieldValueChanged {
		t.Fatalf("expected FieldValueChanged: %+v", d)
	}

	// Secret field: only length compared, hash ignored (empty).
	b = st(0, withFocus(&FieldObs{Tag: "input", Name: "password", ValueLen: 0, Secret: true}))
	a = st(0, withFocus(&FieldObs{Tag: "input", Name: "password", ValueLen: 8, Secret: true}))
	if d := ComputeStateDelta(b, a); !d.FieldValueChanged {
		t.Fatalf("expected secret FieldValueChanged by length: %+v", d)
	}

	// No before-focus but after-field holds content → change inferred.
	b = st(0)
	a = st(0, withFocus(&FieldObs{Tag: "div", Name: "editor", ValueLen: 12, ValueHash: "h"}))
	if d := ComputeStateDelta(b, a); !d.FieldValueChanged || !d.FocusEnteredInput {
		t.Fatalf("expected inferred field change + focus: %+v", d)
	}
}

func TestComputeStateDeltaCollectionsRelative(t *testing.T) {
	// Collections only in one snapshot are ignored (FC10).
	b := st(0, withColl("#feed", 5))
	a := st(0, withColl("#feed", 6), withColl("#modal-list", 4))
	d := ComputeStateDelta(b, a)
	if !d.CollectionGrew || d.CollectionShrank || len(d.ChangedCollections) != 1 || d.ChangedCollections[0] != "#feed" {
		t.Fatalf("expected only #feed to count: %+v", d)
	}
}

func TestVerifyByStateSubmitTable(t *testing.T) {
	// FC6: submit with dialog open, nothing changed → deterministic Fail.
	b := st(1)
	a := st(1)
	v := VerifyByState(ComputeStateDelta(b, a), EffectSubmitsForm, b, a, "")
	if v.Outcome != VerdictFail {
		t.Fatalf("expected Fail for no-effect submit with open dialog, got %+v", v)
	}

	// Dialog closed → Pass.
	a2 := st(0)
	v = VerifyByState(ComputeStateDelta(b, a2), EffectSubmitsForm, b, a2, "")
	if v.Outcome != VerdictPass {
		t.Fatalf("expected Pass on dialog close, got %+v", v)
	}

	// Error appeared → Fail even with toast.
	a3 := st(1, withToasts(1, 1))
	v = VerifyByState(ComputeStateDelta(b, a3), EffectSubmitsForm, b, a3, "")
	if v.Outcome != VerdictFail {
		t.Fatalf("expected Fail on error, got %+v", v)
	}

	// FC7: a NEW dialog appearing after submit-intent → Ambiguous, not Pass.
	b2 := st(0)
	a4 := st(1)
	v = VerifyByState(ComputeStateDelta(b2, a4), EffectSubmitsForm, b2, a4, "")
	if v.Outcome != VerdictAmbiguous {
		t.Fatalf("expected Ambiguous on dialog-appeared submit, got %+v", v)
	}

	// Navigated submit whose destination page carries an error-classed element
	// must PASS on the route change — ErrorAppeared must not overturn a
	// genuine navigation (the live TSLA false-fail this guards against).
	bn := st(0, withRoute("https://app/search"))
	an := st(0, withRoute("https://app/stock/TSLA"), withToasts(1, 1)) // toast+error on the new page
	v = VerifyByState(ComputeStateDelta(bn, an), EffectSubmitsForm, bn, an, "")
	if v.Outcome != VerdictPass {
		t.Fatalf("expected Pass on navigated submit despite error on destination, got %+v", v)
	}
}

func TestVerifyByStateNavigate(t *testing.T) {
	b := st(0)
	a := st(0, withRoute("https://app/y"))
	if v := VerifyByState(ComputeStateDelta(b, a), EffectNavigates, b, a, ""); v.Outcome != VerdictPass {
		t.Fatalf("expected Pass on url change, got %+v", v)
	}
	// already_satisfied: no change but already at target.
	a2 := st(0)
	if v := VerifyByState(ComputeStateDelta(b, a2), EffectNavigates, b, a2, "https://app/x/"); v.Outcome != VerdictPass {
		t.Fatalf("expected already_satisfied Pass, got %+v", v)
	}
	if v := VerifyByState(ComputeStateDelta(b, a2), EffectNavigates, b, a2, "https://app/other"); v.Outcome != VerdictAmbiguous {
		t.Fatalf("expected Ambiguous, got %+v", v)
	}
}

func TestVerifyByStateFillsField(t *testing.T) {
	// FC9: fills_field passes on field-level change with zero surface delta.
	b := st(1, withFocus(&FieldObs{Tag: "input", Name: "title", ValueLen: 0, ValueHash: "a"}))
	a := st(1, withFocus(&FieldObs{Tag: "input", Name: "title", ValueLen: 5, ValueHash: "z"}))
	if v := VerifyByState(ComputeStateDelta(b, a), EffectFillsField, b, a, ""); v.Outcome != VerdictPass {
		t.Fatalf("expected Pass on field change, got %+v", v)
	}
	// Disabled target → Fail.
	a2 := st(1, withFocus(&FieldObs{Tag: "input", Name: "title", ValueLen: 0, ValueHash: "a", Disabled: true}))
	if v := VerifyByState(ComputeStateDelta(b, a2), EffectFillsField, b, a2, ""); v.Outcome != VerdictFail {
		t.Fatalf("expected Fail on disabled field, got %+v", v)
	}
	// Unchanged value → Ambiguous (v1 conservatism), not Fail.
	a3 := st(1, withFocus(&FieldObs{Tag: "input", Name: "other", ValueLen: 0, ValueHash: "a"}))
	a3.EditableFocus = false
	a3.FocusedField = nil
	b3 := st(0)
	if v := VerifyByState(ComputeStateDelta(b3, a3), EffectFillsField, b3, a3, ""); v.Outcome != VerdictAmbiguous {
		t.Fatalf("expected Ambiguous, got %+v", v)
	}
}

func TestVerifyByStateMutatesCollectionNeverFails(t *testing.T) {
	b := st(0, withColl("#cart", 2))
	a := st(0, withColl("#cart", 2))
	v := VerifyByState(ComputeStateDelta(b, a), EffectMutatesCollection, b, a, "")
	if v.Outcome == VerdictFail {
		t.Fatalf("mutates_collection must never hard-fail in v1, got %+v", v)
	}
	a2 := st(0, withColl("#cart", 3))
	if v := VerifyByState(ComputeStateDelta(b, a2), EffectMutatesCollection, b, a2, ""); v.Outcome != VerdictPass {
		t.Fatalf("expected Pass on growth, got %+v", v)
	}
}

func TestVerifyByStateUnknownEffectGeneralizesLegacy(t *testing.T) {
	b := st(0)
	a := st(1)
	if v := VerifyByState(ComputeStateDelta(b, a), EffectUnknown, b, a, ""); v.Outcome != VerdictPass {
		t.Fatalf("unknown effect should pass on dialog appear, got %+v", v)
	}
	a2 := st(0)
	if v := VerifyByState(ComputeStateDelta(b, a2), EffectUnknown, b, a2, ""); v.Outcome != VerdictAmbiguous {
		t.Fatalf("unknown effect + no delta should be Ambiguous, got %+v", v)
	}
}

func TestClassifyEffect(t *testing.T) {
	cases := []struct {
		action, desc, value string
		want                ExpectedEffect
	}{
		{"navigate", "Navigate to the homepage", "", EffectNavigates},
		{"type", "Type 'hello' into the post input", "hello", EffectFillsField},
		{"fill", "Fill the email field", "a@b.com", EffectFillsField},
		{"select", "Select 'Canada' from country", "Canada", EffectSelectsOption},
		{"scroll", "Scroll down", "", EffectObserveOnly},
		{"wait", "Wait for load", "", EffectObserveOnly},
		{"press_key", "Press Enter to search", "Enter", EffectSubmitsForm},
		{"press_key", "Press Escape to close", "Escape", EffectObserveOnly},
		{"press_key", "Tab to next field", "Tab", EffectObserveOnly},
		{"click", "Click on the 'Post' button to submit the post", "", EffectSubmitsForm},
		{"click", "Click the Save button", "", EffectSubmitsForm},
		{"click", "Click Sign in", "", EffectSubmitsForm},
		{"click", "Click Add to cart", "", EffectMutatesCollection},
		{"click", "Click the close button to dismiss the modal", "", EffectClosesSurface},
		{"click", "Click on the 'What's happening?' input area to start creating a post", "", EffectOpensSurface},
		{"click", "Click on the Dashboard link in the navigation menu", "", EffectNavigates},
		{"click", "Click on the 'TSLA' search result", "", EffectNavigates},
		{"click", "Click the first stock row", "", EffectNavigates},
	}
	for _, c := range cases {
		if got := classifyEffect(c.action, c.desc, "", c.value); got != c.want {
			t.Errorf("classifyEffect(%q,%q,%q) = %q, want %q", c.action, c.desc, c.value, got, c.want)
		}
	}
}

func TestStateVerifyModeFlag(t *testing.T) {
	cases := []struct {
		val  string
		want stateVerifyModeT
	}{
		{"", svShadow},
		{"shadow", svShadow},
		{"off", svOff},
		{"0", svOff},
		{"disabled", svOff},
		{"on", svOn},
		{"enforce", svOn},
		{"1", svOn},
	}
	for _, c := range cases {
		t.Setenv("ASSURE_STATE_VERIFY", c.val)
		if got := stateVerifyMode(); got != c.want {
			t.Errorf("ASSURE_STATE_VERIFY=%q: want %v, got %v", c.val, c.want, got)
		}
	}
}
