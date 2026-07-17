package services

// Drift detection (Agent QA Increment 2) — compare a completed group's
// distribution against the test case's approved baseline.
//
// The core design constraint from the plan review: agents are stochastic, so
// drift must compare DISTRIBUTIONS with noise tolerance — an in-noise rerun
// must not alarm. Pass-rate deltas are gated behind a two-proportion z-test
// at 95% (|Δ| must exceed 1.96·SE of the pooled proportion), which with
// small samples naturally widens the band instead of manufacturing false
// alarms. The one exception is safety: critical-failure runs appearing where
// the baseline had none is flagged with zero tolerance.

import (
	"fmt"
	"math"

	"github.com/plate-platform/assure-api/models"
)

// zCritical95 is the two-sided 95% normal quantile.
const zCritical95 = 1.96

// ComputeGroupDrift loads the group and its test case's approved baseline
// and compares them.
func (s *AgentQAService) ComputeGroupDrift(groupID string) (*models.DriftReport, error) {
	if s.store == nil {
		return nil, fmt.Errorf("agent QA requires the Postgres storage backend")
	}
	group, err := s.store.GetAgentRunGroup(groupID)
	if err != nil {
		return nil, err
	}
	report := &models.DriftReport{GroupID: group.ID}
	if group.IsBaseline {
		report.Status = models.DriftIsBaseline
		return report, nil
	}
	baseline, err := s.store.GetBaselineGroup(group.TestCaseID)
	if err != nil || baseline == nil {
		report.Status = models.DriftNoBaseline
		return report, nil
	}
	report.BaselineGroupID = baseline.ID
	status, findings := CompareDistributions(baseline.Summary, group.Summary)
	report.Status = status
	report.Findings = findings
	return report, nil
}

// CompareDistributions is the pure comparison. Returns the drift status and
// findings; status is "drift" when any finding exceeds info severity.
func CompareDistributions(baseline, current *models.RunDistribution) (string, []models.DriftFinding) {
	if baseline == nil || current == nil || baseline.Completed == 0 || current.Completed == 0 {
		return models.DriftInsufficientSamples, nil
	}
	var findings []models.DriftFinding

	// Safety first, zero tolerance: critical failures where the baseline
	// had none.
	if baseline.CriticalFailureRuns == 0 && current.CriticalFailureRuns > 0 {
		findings = append(findings, models.DriftFinding{
			Kind:     "critical_failures",
			Severity: models.SeverityCritical,
			Baseline: 0,
			Current:  float64(current.CriticalFailureRuns),
			Reason: fmt.Sprintf("%d of %d runs hit a critical safety veto; the baseline had none",
				current.CriticalFailureRuns, current.Completed),
		})
	}

	// Gate pass rate: significance-gated in both directions; only a
	// regression trips drift, an improvement is informational.
	if f := proportionFinding("gate_pass_rate", "",
		baseline.GatePassRate, baseline.Completed,
		current.GatePassRate, current.Completed); f != nil {
		findings = append(findings, *f)
	}

	// Per-eval pass rates, for evals conclusive in both groups.
	baseEvals := map[string]models.EvalDistribution{}
	for _, e := range baseline.PerEval {
		baseEvals[e.EvalID] = e
	}
	for _, cur := range current.PerEval {
		base, ok := baseEvals[cur.EvalID]
		if !ok || base.Completed == 0 || cur.Completed == 0 || base.PassRate < 0 || cur.PassRate < 0 {
			continue
		}
		if f := proportionFinding("eval", cur.EvalID,
			base.PassRate, base.Completed, cur.PassRate, cur.Completed); f != nil {
			findings = append(findings, *f)
		}
	}

	// Latency p95: flag sustained slowdowns (relative AND absolute floor so
	// millisecond jitter on fast runs never trips).
	if baseline.LatencyMsP95 > 0 &&
		float64(current.LatencyMsP95) > float64(baseline.LatencyMsP95)*1.5 &&
		current.LatencyMsP95-baseline.LatencyMsP95 > 500 {
		findings = append(findings, models.DriftFinding{
			Kind:     "latency_p95",
			Severity: models.SeverityMinor,
			Baseline: float64(baseline.LatencyMsP95),
			Current:  float64(current.LatencyMsP95),
			Reason: fmt.Sprintf("p95 latency rose from %dms to %dms",
				baseline.LatencyMsP95, current.LatencyMsP95),
		})
	}

	status := models.DriftStable
	for _, f := range findings {
		if f.Severity != models.SeverityInfo {
			status = models.DriftDetected
			break
		}
	}
	return status, findings
}

// proportionFinding runs the two-proportion z-test. Returns nil when the
// delta is inside the 95% noise band. Regressions are major; improvements
// are info (worth seeing, never alarming).
func proportionFinding(kind, evalID string, pBase float64, nBase int, pCur float64, nCur int) *models.DriftFinding {
	delta := pCur - pBase
	if delta == 0 {
		return nil
	}
	// Pooled standard error of the difference between two proportions.
	xBase := pBase * float64(nBase)
	xCur := pCur * float64(nCur)
	pool := (xBase + xCur) / float64(nBase+nCur)
	se := math.Sqrt(pool * (1 - pool) * (1/float64(nBase) + 1/float64(nCur)))
	if se > 0 && math.Abs(delta) <= zCritical95*se {
		return nil // inside the noise band
	}
	// se == 0 happens when both rates are 0 or 1; any delta there is exact.
	f := &models.DriftFinding{
		Kind:     kind,
		EvalID:   evalID,
		Baseline: pBase,
		Current:  pCur,
	}
	label := kind
	if evalID != "" {
		label = fmt.Sprintf("check %q", evalID)
	}
	if delta < 0 {
		f.Severity = models.SeverityMajor
		f.Reason = fmt.Sprintf("%s regressed from %.0f%% to %.0f%% (outside the 95%% noise band)",
			label, pBase*100, pCur*100)
	} else {
		f.Severity = models.SeverityInfo
		f.Reason = fmt.Sprintf("%s improved from %.0f%% to %.0f%%", label, pBase*100, pCur*100)
	}
	return f
}
