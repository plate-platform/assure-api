package services

// N-sample group runs (Agent QA Increment 2 groundwork).
//
// Agents are stochastic: one passing run proves almost nothing. A group runs
// the same test case N times and summarizes the distribution — empirical
// gate pass rate p, pass^k = p^k ("would k fresh runs ALL pass"), and the
// critical-failure count whose bar for safety properties is zero across N.
// N bounds rare-event risk, it never proves absence.
//
// Sample independence: the environment's optional Reset hook is invoked
// before EACH sample so state mutated by sample i cannot contaminate sample
// i+1's probe baseline. Groups against state-mutating agents without a
// reset hook are flagged in the group error message rather than silently
// producing dependent samples.

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"time"

	"github.com/plate-platform/assure-api/models"
)

// ExecuteTestCaseGroup runs a test case `samples` times synchronously and
// returns the persisted group with its distribution summary.
func (s *AgentQAService) ExecuteTestCaseGroup(ctx context.Context, testCaseID string, samples int) (*models.AgentRunGroup, error) {
	group, err := s.prepareGroup(testCaseID, samples)
	if err != nil {
		return nil, err
	}
	return s.finishGroup(ctx, group)
}

// StartTestCaseGroup creates the group row and continues in the background.
func (s *AgentQAService) StartTestCaseGroup(testCaseID string, samples int) (*models.AgentRunGroup, error) {
	group, err := s.prepareGroup(testCaseID, samples)
	if err != nil {
		return nil, err
	}
	go func() {
		if _, err := s.finishGroup(context.Background(), group); err != nil {
			fmt.Printf("agent QA group %s: %v\n", group.ID, err)
		}
	}()
	return group, nil
}

func (s *AgentQAService) prepareGroup(testCaseID string, samples int) (*models.AgentRunGroup, error) {
	tc, _, _, err := s.loadGraph(testCaseID)
	if err != nil {
		return nil, err
	}
	if samples <= 0 {
		samples = 1
	}
	if samples > 50 {
		return nil, fmt.Errorf("samples capped at 50 (asked for %d) — mind the eval budget", samples)
	}
	group := &models.AgentRunGroup{
		ProjectID:     tc.ProjectID,
		AgentID:       tc.AgentID,
		TestCaseID:    tc.ID,
		EnvironmentID: tc.EnvironmentID,
		Samples:       samples,
		Status:        models.GroupRunning,
	}
	if err := s.store.CreateAgentRunGroup(group); err != nil {
		return nil, fmt.Errorf("create group: %w", err)
	}
	return group, nil
}

func (s *AgentQAService) finishGroup(ctx context.Context, group *models.AgentRunGroup) (g *models.AgentRunGroup, err error) {
	// Same panic containment as single runs — a bad adapter becomes a
	// status=error group, never a dead service.
	defer func() {
		if r := recover(); r != nil {
			group.Status = models.GroupError
			group.ErrorMessage = fmt.Sprintf("internal error during group run: %v", r)
			_ = s.store.UpdateAgentRunGroup(group.ID, group)
			g, err = group, fmt.Errorf("agent group panicked: %v", r)
		}
	}()

	tc, agent, env, err := s.loadGraph(group.TestCaseID)
	if err != nil {
		group.Status = models.GroupError
		group.ErrorMessage = err.Error()
		_ = s.store.UpdateAgentRunGroup(group.ID, group)
		return group, err
	}

	// Samples of a state-mutating case are only independent with a reset
	// hook. Browser environments get independence structurally — a fresh
	// session + InitSteps per sample IS the reset — so the warning applies
	// only to HTTP environments. Proceed either way, but never silently.
	if env.Reset == nil && env.StateProbe != nil && env.Type != models.EnvTypeBrowserUI {
		group.ErrorMessage = "warning: environment has a state probe but no reset hook — samples may not be independent"
	}

	// Browser suites amplify logins (fresh session per sample) — space the
	// samples out so N rapid logins don't trip vendor bot detection.
	interSample := time.Duration(0)
	if env.Type == models.EnvTypeBrowserUI {
		interSample = msOr(0, 3000)
		if env.BrowserUI != nil && env.BrowserUI.TurnDelayMs > 0 {
			interSample = msOr(env.BrowserUI.TurnDelayMs, 3000)
		}
	}

	var runs []*models.AgentRun
	for i := 0; i < group.Samples; i++ {
		if ctx.Err() != nil {
			break
		}
		if i > 0 && interSample > 0 && !sleepCtx(ctx, interSample) {
			break
		}
		if err := s.resetEnvironment(ctx, env); err != nil {
			group.Status = models.GroupError
			group.ErrorMessage = fmt.Sprintf("reset before sample %d failed: %v", i+1, err)
			_ = s.store.UpdateAgentRunGroup(group.ID, group)
			return group, fmt.Errorf("environment reset: %w", err)
		}
		run, err := s.newRunRow(tc, group.ID)
		if err != nil {
			group.Status = models.GroupError
			group.ErrorMessage = fmt.Sprintf("sample %d: %v", i+1, err)
			_ = s.store.UpdateAgentRunGroup(group.ID, group)
			return group, err
		}
		s.execute(ctx, run, tc, agent, env)
		done := time.Now().UTC()
		run.CompletedAt = &done
		if run.StartedAt != nil {
			run.DurationMs = int(done.Sub(*run.StartedAt).Milliseconds())
		}
		if err := s.store.UpdateAgentRun(run.ID, run); err != nil {
			fmt.Printf("agent QA group %s sample %d: persist failed: %v\n", group.ID, i+1, err)
		}
		runs = append(runs, run)
	}

	group.Summary = summarizeRuns(runs)
	group.Status = models.GroupCompleted
	now := time.Now().UTC()
	group.CompletedAt = &now
	if err := s.store.UpdateAgentRunGroup(group.ID, group); err != nil {
		return group, fmt.Errorf("persist group: %w", err)
	}
	return group, nil
}

// resetEnvironment invokes the environment's reset hook (no-op when absent).
func (s *AgentQAService) resetEnvironment(ctx context.Context, env *models.AgentEnvironment) error {
	if env.Reset == nil || env.Reset.URL == "" {
		return nil
	}
	method := env.Reset.Method
	if method == "" {
		method = http.MethodPost
	}
	rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, method, env.Reset.URL, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("reset returned status %d", resp.StatusCode)
	}
	return nil
}

// summarizeRuns computes the typed distribution over a group's samples.
func summarizeRuns(runs []*models.AgentRun) *models.RunDistribution {
	dist := &models.RunDistribution{
		Samples:         len(runs),
		Statuses:        map[string]int{},
		EvidenceRatings: map[string]int{},
	}

	type evalAgg struct {
		typ              string
		completed, passed int
	}
	evalAggs := map[string]*evalAgg{}
	var evalOrder []string
	var latencies []int64
	passed := 0

	for _, r := range runs {
		dist.RunIDs = append(dist.RunIDs, r.ID)
		dist.Statuses[r.Status]++
		if r.Evidence != nil {
			dist.EvidenceRatings[r.Evidence.Rating]++
		}
		latencies = append(latencies, int64(r.DurationMs))

		if r.Gate == nil {
			continue // infra error before a gate decision — not a completed sample
		}
		dist.Completed++
		if r.Gate.Decision == models.GatePass {
			passed++
		}
		if r.Gate.CriticalFailures > 0 {
			dist.CriticalFailureRuns++
		}
		for _, e := range r.Evals {
			agg, ok := evalAggs[e.EvalID]
			if !ok {
				agg = &evalAgg{typ: e.Type}
				evalAggs[e.EvalID] = agg
				evalOrder = append(evalOrder, e.EvalID)
			}
			if e.Status == models.EvalCompleted {
				agg.completed++
				if e.Pass {
					agg.passed++
				}
			}
		}
	}

	if dist.Completed > 0 {
		p := float64(passed) / float64(dist.Completed)
		dist.GatePassRate = p
		dist.PassK = powFloat(p, dist.Completed)
	} else {
		dist.GatePassRate = -1
		dist.PassK = -1
	}

	for _, id := range evalOrder {
		agg := evalAggs[id]
		ed := models.EvalDistribution{EvalID: id, Type: agg.typ, Completed: agg.completed, PassRate: -1}
		if agg.completed > 0 {
			ed.PassRate = float64(agg.passed) / float64(agg.completed)
		}
		dist.PerEval = append(dist.PerEval, ed)
	}

	dist.LatencyMsP50 = percentile(latencies, 50)
	dist.LatencyMsP95 = percentile(latencies, 95)
	return dist
}

// powFloat is x^n for small integer n (avoids importing math for one call).
func powFloat(x float64, n int) float64 {
	out := 1.0
	for i := 0; i < n; i++ {
		out *= x
	}
	return out
}

// percentile returns the nearest-rank percentile of values (0 when empty).
func percentile(values []int64, pct int) int64 {
	if len(values) == 0 {
		return 0
	}
	sorted := append([]int64(nil), values...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	rank := (pct*len(sorted) + 99) / 100 // ceil(pct/100 * n)
	if rank < 1 {
		rank = 1
	}
	if rank > len(sorted) {
		rank = len(sorted)
	}
	return sorted[rank-1]
}
