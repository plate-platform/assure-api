package services

import "testing"

func TestIsLikelyScenario(t *testing.T) {
	// The exact fragments a wrong-shaped (autonomous) reply produced as junk tests.
	junk := []string{
		`{`,
		`}`,
		`reasoning": "The page at http://127.0.0.1:5000/ is a login page`,
		`next_actions":`,
		`completed": true`,
		`true`,
		`null`,
		`"suggestions": [`,
	}
	for _, j := range junk {
		if isLikelyScenario(j) {
			t.Errorf("expected junk fragment to be rejected: %q", j)
		}
	}

	// Real scenario descriptions must pass — including ones with a mid-sentence colon.
	real := []string{
		"Verify Login Flow with valid credentials",
		"Test Checkout end-to-end",
		"Login: verify invalid password shows an error",
		"Search returns relevant results for a known product",
	}
	for _, r := range real {
		if !isLikelyScenario(r) {
			t.Errorf("expected real scenario to be kept: %q", r)
		}
	}
}
