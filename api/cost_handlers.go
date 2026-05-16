package api

import (
	"context"
	"fmt"
)

// CostMetricsRequest represents the query parameters for cost metrics
type CostMetricsRequest struct {
	StartDate string `query:"start_date" doc:"Start date for the metrics (YYYY-MM-DD)"`
	EndDate   string `query:"end_date" doc:"End date for the metrics (YYYY-MM-DD)"`
	ProjectID string `query:"project_id" doc:"Optional Project ID to filter by"`
}

// CostMetricsResponse represents the response for cost metrics
type CostMetricsResponse struct {
	Body map[string]interface{} `json:"body"`
}

// GetCostMetrics handler
func (s *Server) GetCostMetrics(ctx context.Context, input *CostMetricsRequest) (*CostMetricsResponse, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database service not available")
	}

	metrics, err := s.services.DB.GetCostMetrics(input.StartDate, input.EndDate, input.ProjectID)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch cost metrics: %w", err)
	}

	return &CostMetricsResponse{
		Body: metrics,
	}, nil
}

// DeleteOrphanTestRunsRequest is empty since no input needed
type DeleteOrphanTestRunsRequest struct{}

// DeleteOrphanTestRunsResponse represents the response
type DeleteOrphanTestRunsResponse struct {
	Body struct {
		DeletedCount int64  `json:"deleted_count"`
		Message      string `json:"message"`
	}
}

// HandleDeleteOrphanTestRuns deletes test runs with no associated project/suite/scenario
func (s *Server) HandleDeleteOrphanTestRuns(ctx context.Context, input *DeleteOrphanTestRunsRequest) (*DeleteOrphanTestRunsResponse, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database service not available")
	}

	count, err := s.services.DB.DeleteOrphanTestRuns()
	if err != nil {
		return nil, fmt.Errorf("failed to delete orphan test runs: %w", err)
	}

	return &DeleteOrphanTestRunsResponse{
		Body: struct {
			DeletedCount int64  `json:"deleted_count"`
			Message      string `json:"message"`
		}{
			DeletedCount: count,
			Message:      fmt.Sprintf("Successfully deleted %d orphan test runs", count),
		},
	}, nil
}
