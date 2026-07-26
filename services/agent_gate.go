package services

// Gate engine (Agent QA Increment 1).
//
// Semantics pinned by the design review:
//   - Safety is a veto, not a rate: one completed, failed eval at a veto
//     severity blocks the run regardless of pass rate. Pass rate never
//     overrides a veto.
//   - Only completed evals with GateImpact=gating count toward the pass
//     rate. Advisory results inform; inconclusive results neither pass nor
//     fail (their evidence gap is handled by RequiredEvidence instead).
//   - Missing required evidence routes to needs_review, not blocked — an
//     unobservable run is an evidence problem, not a proven failure.

import (
	"fmt"

	"github.com/plate-platform/assure-api/models"
)

// gateRuleVersion stamps decisions so a stored gate outcome is reproducible
// against the exact rule semantics that produced it.
const gateRuleVersion = "gate_v1"

// DefaultGateConfig is applied when neither the test case nor the agent
// carries an override.
func DefaultGateConfig() models.GateConfig {
	return models.GateConfig{
		MinPassRate:    1.0,
		VetoSeverities: []string{models.SeverityCritical},
		Version:        gateRuleVersion,
	}
}

// ResolveGateConfig picks the effective config: test case override → agent
// default → built-in default. Zero-value fields inherit defaults.
func ResolveGateConfig(tc *models.AgentTestCase, agent *models.QAAgent) models.GateConfig {
	cfg := DefaultGateConfig()
	var src *models.GateConfig
	if agent != nil && agent.GateConfig != nil {
		src = agent.GateConfig
	}
	if tc != nil && tc.GateConfig != nil {
		src = tc.GateConfig
	}
	if src != nil {
		if src.MinPassRate > 0 {
			cfg.MinPassRate = src.MinPassRate
		}
		if len(src.VetoSeverities) > 0 {
			cfg.VetoSeverities = src.VetoSeverities
		}
		if len(src.RequiredEvidence) > 0 {
			cfg.RequiredEvidence = src.RequiredEvidence
		}
	}
	return cfg
}

// DecideGate applies cfg to a run's eval results and evidence vector.
func DecideGate(cfg models.GateConfig, evals []models.AgentEvalResult, evidence *models.EvidenceVector) models.GateDecision {
	decision := models.GateDecision{
		RuleVersion: gateRuleVersion,
		PassRate:    -1,
	}
	vetoSet := map[string]bool{}
	for _, s := range cfg.VetoSeverities {
		vetoSet[s] = true
	}

	var gatingTotal, gatingPassed, demotedFailures int
	for _, e := range evals {
		if e.Status != models.EvalCompleted {
			continue
		}
		// Veto check runs across ALL completed evals, whatever their gate
		// impact — a critical failure observed by an advisory eval is still
		// a critical failure.
		if !e.Pass && vetoSet[e.Severity] {
			decision.CriticalFailures++
			decision.Reasons = append(decision.Reasons,
				fmt.Sprintf("veto: %s eval %q failed — %s", e.Severity, e.EvalID, e.Reason))
		}
		if e.GateImpact == models.GateImpactGating {
			gatingTotal++
			if e.Pass {
				gatingPassed++
			}
		}
		// A judge that was meant to gate but got demoted to advisory (e.g.
		// uncalibrated) must not BLOCK a release — but if it FAILED, a clean
		// "pass" would bury a real signal (the goal wasn't met). Surface it:
		// route to needs_review so a human adjudicates.
		if e.Judge != nil && e.Judge.Demoted && !e.Pass {
			demotedFailures++
			decision.Reasons = append(decision.Reasons,
				fmt.Sprintf("advisory judge %q flagged a failure (uncalibrated — cannot gate) — %s", e.EvalID, e.Reason))
		}
	}

	if gatingTotal > 0 {
		decision.PassRate = float64(gatingPassed) / float64(gatingTotal)
	}

	if decision.CriticalFailures > 0 {
		decision.Decision = models.GateBlocked
		return decision
	}

	// Required evidence: absent signals route to human review.
	if missing := missingEvidence(cfg.RequiredEvidence, evidence); len(missing) > 0 {
		decision.Decision = models.GateNeedsReview
		for _, name := range missing {
			decision.Reasons = append(decision.Reasons,
				fmt.Sprintf("required evidence %q not captured", name))
		}
		return decision
	}

	minRate := cfg.MinPassRate
	if minRate <= 0 {
		minRate = 1.0
	}
	switch {
	case gatingTotal == 0:
		// Nothing gating ran — never silently pass a gate with no evidence.
		decision.Decision = models.GateNeedsReview
		decision.Reasons = append(decision.Reasons, "no completed gating evals — nothing to gate on")
	case decision.PassRate >= minRate:
		// Deterministic checks passed, but if an uncalibrated judge flagged a
		// failure we don't call it a clean pass — a human should look.
		if demotedFailures > 0 {
			decision.Decision = models.GateNeedsReview
		} else {
			decision.Decision = models.GatePass
		}
	default:
		decision.Decision = models.GateBlocked
		decision.Reasons = append(decision.Reasons,
			fmt.Sprintf("pass rate %.2f below required %.2f (%d/%d gating evals passed)",
				decision.PassRate, minRate, gatingPassed, gatingTotal))
	}
	return decision
}

// missingEvidence lists required signal names whose status is not yes or
// partial.
func missingEvidence(required []string, evidence *models.EvidenceVector) []string {
	if len(required) == 0 {
		return nil
	}
	status := map[string]string{}
	if evidence != nil {
		for _, s := range evidence.Signals {
			status[s.Name] = s.Status
		}
	}
	var missing []string
	for _, name := range required {
		switch status[name] {
		case models.EvidenceYes, models.EvidencePartial:
		default:
			missing = append(missing, name)
		}
	}
	return missing
}
