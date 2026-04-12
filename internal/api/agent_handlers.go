package api

import (
	"context"
	"fmt"
	"time"

	"github.com/plate-platform/assure-api/internal/agents"
	"github.com/plate-platform/assure-api/internal/models"
)

// Ensure agents package is used (for DefaultProjectAgentCfg)
var _ = agents.DefaultProjectAgentCfg

// ─── List Agent Suggestions ─────────────────────────────────────

type ListAgentSuggestionsInput struct {
	ProjectID string `path:"projectId" doc:"Project ID" required:"true"`
}

type ListAgentSuggestionsOutput struct {
	Body []models.AgentSuggestion
}

func (s *Server) ListAgentSuggestions(ctx context.Context, input *ListAgentSuggestionsInput) (*ListAgentSuggestionsOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}
	suggestions, err := s.services.DB.ListAgentSuggestions(input.ProjectID)
	if err != nil {
		return nil, fmt.Errorf("list agent suggestions: %w", err)
	}
	if suggestions == nil {
		suggestions = []models.AgentSuggestion{}
	}
	return &ListAgentSuggestionsOutput{Body: suggestions}, nil
}

// ─── Accept Agent Suggestion ────────────────────────────────────

type AcceptAgentSuggestionInput struct {
	ID   string `path:"id"   doc:"Suggestion ID" required:"true"`
	Body struct {
		AcceptedBy string `json:"accepted_by" doc:"User who accepted the suggestion"`
	}
}

type AcceptAgentSuggestionOutput struct {
	Body struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
}

func (s *Server) AcceptAgentSuggestion(ctx context.Context, input *AcceptAgentSuggestionInput) (*AcceptAgentSuggestionOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}
	if err := s.services.DB.ResolveAgentSuggestion(input.ID, models.AgentSuggestionAccepted, input.Body.AcceptedBy); err != nil {
		return nil, fmt.Errorf("accept agent suggestion: %w", err)
	}
	return &AcceptAgentSuggestionOutput{Body: struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}{ID: input.ID, Status: string(models.AgentSuggestionAccepted)}}, nil
}

// ─── Reject Agent Suggestion ────────────────────────────────────

type RejectAgentSuggestionInput struct {
	ID   string `path:"id" doc:"Suggestion ID" required:"true"`
	Body struct {
		RejectedBy string `json:"rejected_by" doc:"User who rejected the suggestion"`
	}
}

type RejectAgentSuggestionOutput struct {
	Body struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
}

func (s *Server) RejectAgentSuggestion(ctx context.Context, input *RejectAgentSuggestionInput) (*RejectAgentSuggestionOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}
	if err := s.services.DB.ResolveAgentSuggestion(input.ID, models.AgentSuggestionRejected, input.Body.RejectedBy); err != nil {
		return nil, fmt.Errorf("reject agent suggestion: %w", err)
	}
	return &RejectAgentSuggestionOutput{Body: struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}{ID: input.ID, Status: string(models.AgentSuggestionRejected)}}, nil
}

// ─── Get Agent Config for Project ───────────────────────────────

type GetAgentConfigInput struct {
	ProjectID string `path:"projectId" doc:"Project ID" required:"true"`
}

type GetAgentConfigOutput struct {
	Body agents.ProjectAgentCfg
}

func (s *Server) GetAgentConfig(ctx context.Context, input *GetAgentConfigInput) (*GetAgentConfigOutput, error) {
	// Return defaults (project-level config storage is a future iteration)
	cfg := agents.DefaultProjectAgentCfg()
	return &GetAgentConfigOutput{Body: cfg}, nil
}

// ─── Update Agent Config for Project ────────────────────────────

type UpdateAgentConfigInput struct {
	ProjectID string `path:"projectId" doc:"Project ID" required:"true"`
	Body      agents.ProjectAgentCfg
}

type UpdateAgentConfigOutput struct {
	Body agents.ProjectAgentCfg
}

func (s *Server) UpdateAgentConfig(ctx context.Context, input *UpdateAgentConfigInput) (*UpdateAgentConfigOutput, error) {
	// Persist to DB in a future iteration; for now, acknowledge the call.
	// No-op until per-project storage is implemented.
	return &UpdateAgentConfigOutput{Body: input.Body}, nil
}

// ─── Get Agent Suggestion Stats ─────────────────────────────────

type GetAgentStatsInput struct {
	ProjectID string `path:"projectId" doc:"Project ID" required:"true"`
}

type GetAgentStatsOutput struct {
	Body struct {
		TotalSuggestions int       `json:"total_suggestions"`
		PendingCount     int       `json:"pending_count"`
		AcceptedCount    int       `json:"accepted_count"`
		RejectedCount    int       `json:"rejected_count"`
		AutoAppliedCount int       `json:"auto_applied_count"`
		AvgConfidence    float64   `json:"avg_confidence"`
		LastUpdated      time.Time `json:"last_updated"`
	}
}

func (s *Server) GetAgentStats(ctx context.Context, input *GetAgentStatsInput) (*GetAgentStatsOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}
	suggestions, err := s.services.DB.ListAgentSuggestions(input.ProjectID)
	if err != nil {
		return nil, fmt.Errorf("get agent stats: %w", err)
	}

	var totalConf float64
	stats := struct {
		TotalSuggestions int       `json:"total_suggestions"`
		PendingCount     int       `json:"pending_count"`
		AcceptedCount    int       `json:"accepted_count"`
		RejectedCount    int       `json:"rejected_count"`
		AutoAppliedCount int       `json:"auto_applied_count"`
		AvgConfidence    float64   `json:"avg_confidence"`
		LastUpdated      time.Time `json:"last_updated"`
	}{
		LastUpdated: time.Now(),
	}

	for _, sg := range suggestions {
		stats.TotalSuggestions++
		totalConf += sg.Confidence
		switch sg.Status {
		case models.AgentSuggestionPending:
			stats.PendingCount++
		case models.AgentSuggestionAccepted:
			stats.AcceptedCount++
		case models.AgentSuggestionRejected:
			stats.RejectedCount++
		case models.AgentSuggestionAutoApplied:
			stats.AutoAppliedCount++
		}
	}
	if stats.TotalSuggestions > 0 {
		stats.AvgConfidence = totalConf / float64(stats.TotalSuggestions)
	}
	return &GetAgentStatsOutput{Body: stats}, nil
}
