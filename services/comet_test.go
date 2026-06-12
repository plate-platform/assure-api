package services

import (
	"strings"
	"testing"
)

// The V2 toggle works by substituting the literal "var TREE_V2 = false;" in
// the script consts. If that marker drifts (reformat, rename), the replace
// silently no-ops and V2 reverts to legacy behavior — these tests make that
// failure loud.
func TestTreeV2SubstitutionMarkerPresent(t *testing.T) {
	for name, script := range map[string]string{
		"JS_EXTRACT_TREE":   JS_EXTRACT_TREE,
		"JS_INJECT_MARKERS": JS_INJECT_MARKERS,
	} {
		if got := strings.Count(script, "var TREE_V2 = false;"); got != 1 {
			t.Errorf("%s: want exactly 1 TREE_V2 marker, got %d", name, got)
		}
		if strings.Contains(script, "var TREE_V2 = true;") {
			t.Errorf("%s: const must default to TREE_V2=false", name)
		}
	}
}

func TestTreeV2EnabledFlag(t *testing.T) {
	cases := []struct {
		val  string
		want bool
	}{
		{"", true}, // default ON
		{"1", true},
		{"on", true},
		{"true", true},
		{"0", false},
		{"off", false},
		{"OFF", false},
		{"false", false},
		{"disabled", false},
	}
	for _, c := range cases {
		t.Setenv("ASSURE_TREE_V2", c.val)
		if got := treeV2Enabled(); got != c.want {
			t.Errorf("ASSURE_TREE_V2=%q: want %v, got %v", c.val, c.want, got)
		}
	}
}

func TestJsExtractTreeSubstitution(t *testing.T) {
	t.Setenv("ASSURE_TREE_V2", "on")
	if s := jsExtractTree(); !strings.Contains(s, "var TREE_V2 = true;") || strings.Contains(s, "var TREE_V2 = false;") {
		t.Error("jsExtractTree with flag on must flip TREE_V2 to true")
	}
	if s := jsInjectMarkers(); !strings.Contains(s, "var TREE_V2 = true;") {
		t.Error("jsInjectMarkers with flag on must flip TREE_V2 to true")
	}

	t.Setenv("ASSURE_TREE_V2", "off")
	if s := jsExtractTree(); s != JS_EXTRACT_TREE {
		t.Error("jsExtractTree with flag off must return the legacy script unmodified")
	}
	if s := jsInjectMarkers(); s != JS_INJECT_MARKERS {
		t.Error("jsInjectMarkers with flag off must return the legacy script unmodified")
	}
}
