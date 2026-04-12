package agents

import "fmt"

// ─── Confidence scoring ────────────────────────────────────────
//
// Confidence is a float64 in [0, 1] representing how certain an agent
// is that its output is correct.  It is SEPARATE from replayability
// (a property of the whole test) and must never be merged into it.
//
// Decision thresholds (project-configurable; these are defaults):
//   ≥ 0.80  → auto-apply (runtime heals only) + full audit trail
//   0.50–0.79 → queue for user review
//   < 0.50  → surface as low-confidence suggestion only; never auto-apply

// ReplayabilityDelta returns the replayability score impact of accepting
// an agent suggestion:
//   - confirmed AI step (import-time): +5, capped at +20 total
//   - auto-applied runtime heal:       -3 (adds AI dependency flag)
//   - pending/rejected:                 0
func ReplayabilityDelta(outcome string) int {
	switch outcome {
	case "accepted":
		return 5
	case "auto_applied":
		return -3
	default:
		return 0
	}
}

// HealerConfidenceFromRaw converts an agent's self-reported confidence
// (which may be a percentage 0-100 or a fraction 0-1) to a normalised
// float64 in [0, 1].
func HealerConfidenceFromRaw(raw float64) float64 {
	if raw > 1.0 {
		raw = raw / 100.0
	}
	if raw < 0 {
		return 0
	}
	if raw > 1 {
		return 1
	}
	return raw
}

// DecisionFromConfidence returns a human-readable routing decision
// based on the project-configured thresholds.
func DecisionFromConfidence(conf float64, cfg ProjectAgentCfg) string {
	if conf >= cfg.AutoHealThreshold {
		return "auto_apply"
	}
	if conf >= cfg.ReviewThreshold {
		return "review"
	}
	return "suggest_only"
}

// ConfidenceLabel returns a UI label for a confidence value.
func ConfidenceLabel(conf float64) string {
	pct := int(conf * 100)
	switch {
	case pct >= 80:
		return fmt.Sprintf("%d%% — High", pct)
	case pct >= 50:
		return fmt.Sprintf("%d%% — Medium", pct)
	default:
		return fmt.Sprintf("%d%% — Low", pct)
	}
}
