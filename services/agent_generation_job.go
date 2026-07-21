package services

// Async test-case generation jobs (Phase 8). Mirrors the enterprise AnalyzeApp
// job pattern and Agent QA's own in-memory activeRuns/interactive maps: a job
// runs phase 1 (summaries) then phase 2 (expand) per category, saving each
// expanded case immediately as a draft so drafts appear incrementally.
//
// Operational controls (per design review): phase-2 fan-out bounded to 3
// concurrent AI calls; context cancellation + a per-job timeout; at most one
// retry per item (a human reviews the output anyway); partial completion is
// first-class — a failed item never discards the successful drafts. Job state
// is intentionally ephemeral (saved drafts survive a restart; poll state does
// not).

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/plate-platform/assure-api/models"
)

const (
	genPhase2Concurrency = 3
	genJobTimeout        = 5 * time.Minute
	genJobRetention      = 1 * time.Hour
)

// testGenerator is the AI seam; *AIService satisfies it.
type testGenerator interface {
	GenerateScenarioSummaries(ctx context.Context, category, agentContext string, count int, knownTools []string) ([]string, error)
	ExpandScenario(ctx context.Context, category, summary, agentContext string, knownTools []string) (*models.AgentTestCase, error)
}

type genJobEntry struct {
	job    *models.GenerationJob
	cancel context.CancelFunc
}

// StartGeneration validates the request, launches the async job, and returns
// the initial (running) job.
func (s *AgentQAService) StartGeneration(req models.GenerationRequest) (*models.GenerationJob, error) {
	if s.store == nil {
		return nil, fmt.Errorf("agent QA requires the Postgres storage backend")
	}
	if s.gen == nil {
		return nil, fmt.Errorf("test generation requires an AI provider, which is not configured")
	}
	agent, err := s.store.GetQAAgent(req.AgentID)
	if err != nil {
		return nil, err
	}
	env, err := s.store.GetAgentEnvironment(req.EnvironmentID)
	if err != nil {
		return nil, err
	}
	total := 0
	for _, c := range req.Categories {
		if !models.IsScenarioCategory(c.Category) {
			return nil, fmt.Errorf("unknown category %q", c.Category)
		}
		if c.Count <= 0 {
			continue
		}
		if c.Count > models.GenMaxPerCategory {
			return nil, fmt.Errorf("category %q count %d exceeds the max of %d", c.Category, c.Count, models.GenMaxPerCategory)
		}
		total += c.Count
	}
	if total == 0 {
		return nil, fmt.Errorf("select at least one category with a positive count")
	}
	if total > models.GenMaxPerJob {
		return nil, fmt.Errorf("total scenarios %d exceeds the per-job max of %d", total, models.GenMaxPerJob)
	}

	now := time.Now().UTC()
	job := &models.GenerationJob{
		ID: uuid.NewString(), ProjectID: req.ProjectID, AgentID: req.AgentID,
		Status: models.GenJobRunning, CreatedAt: &now, UpdatedAt: &now,
	}
	ctx, cancel := context.WithTimeout(context.Background(), genJobTimeout)

	s.genMu.Lock()
	if s.genJobs == nil {
		s.genJobs = map[string]*genJobEntry{}
	}
	s.pruneGenJobsLocked()
	s.genJobs[job.ID] = &genJobEntry{job: job, cancel: cancel}
	s.genMu.Unlock()

	// Context defaults from the agent's description; known tools from the
	// request, falling back to the agent's declared tools.
	agentContext := req.Context
	if agentContext == "" {
		agentContext = agent.Description
	}
	tools := req.KnownTools
	if len(tools) == 0 {
		tools = agent.Tools
	}

	go s.runGeneration(ctx, cancel, job, req, env, agentContext, tools)
	return job, nil
}

func (s *AgentQAService) runGeneration(ctx context.Context, cancel context.CancelFunc, job *models.GenerationJob, req models.GenerationRequest, env *models.AgentEnvironment, agentContext string, tools []string) {
	defer cancel()

	for _, spec := range req.Categories {
		if spec.Count <= 0 {
			continue
		}
		if ctx.Err() != nil {
			break
		}
		summaries, err := s.gen.GenerateScenarioSummaries(ctx, spec.Category, agentContext, spec.Count, tools)
		if err != nil {
			// A whole-category phase-1 failure records one failed item so the
			// user sees it, then moves on.
			s.appendGenItem(job, models.GenerationItem{
				Category: spec.Category, Summary: "(scenario generation failed)",
				Status: models.GenItemFailed, Error: err.Error(),
			})
			continue
		}
		if len(summaries) > spec.Count {
			summaries = summaries[:spec.Count]
		}

		baseIdx := s.appendGenItems(job, spec.Category, summaries)

		sem := make(chan struct{}, genPhase2Concurrency)
		var wg sync.WaitGroup
		for i, summary := range summaries {
			wg.Add(1)
			go func(idx int, summary string) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				if ctx.Err() != nil {
					s.setGenItem(job, idx, models.GenItemCancelled, "", "cancelled")
					return
				}
				tc, err := s.gen.ExpandScenario(ctx, spec.Category, summary, agentContext, tools)
				if err != nil && ctx.Err() == nil {
					tc, err = s.gen.ExpandScenario(ctx, spec.Category, summary, agentContext, tools) // one retry
				}
				if err != nil {
					status := models.GenItemFailed
					msg := err.Error()
					if ctx.Err() != nil {
						status, msg = models.GenItemCancelled, "cancelled"
					}
					s.setGenItem(job, idx, status, "", msg)
					return
				}
				tc.ProjectID = req.ProjectID
				tc.AgentID = req.AgentID
				tc.EnvironmentID = env.ID
				now := time.Now().UTC()
				tc.GeneratedAt = &now
				if err := s.store.CreateAgentTestCase(tc); err != nil {
					s.setGenItem(job, idx, models.GenItemFailed, "", fmt.Sprintf("save draft: %v", err))
					return
				}
				s.setGenItem(job, idx, models.GenItemReady, tc.ID, "")
			}(baseIdx+i, summary)
		}
		wg.Wait()
	}

	s.genMu.Lock()
	if ctx.Err() == context.Canceled {
		job.Status = models.GenJobCancelled
	} else {
		job.Status = models.GenJobCompleted
	}
	now := time.Now().UTC()
	job.UpdatedAt = &now
	s.genMu.Unlock()
}

// GetGenerationJob returns a snapshot of the job (copy under lock).
func (s *AgentQAService) GetGenerationJob(id string) (*models.GenerationJob, error) {
	s.genMu.Lock()
	defer s.genMu.Unlock()
	e, ok := s.genJobs[id]
	if !ok {
		return nil, fmt.Errorf("generation job not found")
	}
	cp := *e.job
	cp.Items = append([]models.GenerationItem(nil), e.job.Items...)
	return &cp, nil
}

// CancelGeneration cancels a running job. Returns false when unknown.
func (s *AgentQAService) CancelGeneration(id string) bool {
	s.genMu.Lock()
	e, ok := s.genJobs[id]
	s.genMu.Unlock()
	if ok {
		e.cancel()
	}
	return ok
}

// ─── job item helpers (all lock the job map) ─────────────────────

func (s *AgentQAService) appendGenItem(job *models.GenerationJob, item models.GenerationItem) {
	s.genMu.Lock()
	defer s.genMu.Unlock()
	job.Items = append(job.Items, item)
	now := time.Now().UTC()
	job.UpdatedAt = &now
}

func (s *AgentQAService) appendGenItems(job *models.GenerationJob, category string, summaries []string) int {
	s.genMu.Lock()
	defer s.genMu.Unlock()
	base := len(job.Items)
	for _, sum := range summaries {
		job.Items = append(job.Items, models.GenerationItem{
			Category: category, Summary: sum, Status: models.GenItemGenerating,
		})
	}
	now := time.Now().UTC()
	job.UpdatedAt = &now
	return base
}

func (s *AgentQAService) setGenItem(job *models.GenerationJob, idx int, status, testCaseID, errMsg string) {
	s.genMu.Lock()
	defer s.genMu.Unlock()
	if idx < 0 || idx >= len(job.Items) {
		return
	}
	job.Items[idx].Status = status
	if testCaseID != "" {
		job.Items[idx].TestCaseID = testCaseID
	}
	if errMsg != "" {
		job.Items[idx].Error = errMsg
	}
	now := time.Now().UTC()
	job.UpdatedAt = &now
}

// pruneGenJobsLocked drops finished jobs older than the retention window.
// Caller holds genMu.
func (s *AgentQAService) pruneGenJobsLocked() {
	cutoff := time.Now().Add(-genJobRetention)
	for id, e := range s.genJobs {
		if e.job.Status != models.GenJobRunning && e.job.UpdatedAt != nil && e.job.UpdatedAt.Before(cutoff) {
			delete(s.genJobs, id)
		}
	}
}
