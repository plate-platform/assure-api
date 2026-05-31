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

// CostMetricsResponse represents the response for cost metrics.
//
// DEPRECATED (Phase 5, plan §18.3): replaced by cost-api's /api/v1/cost/*
// endpoints, reached via the assure-api cost proxy (cost_proxy_handlers.go).
// We continue to serve this for one release so existing UI keeps working
// during the cutover. Response carries the standard Deprecation/Sunset
// signaling per RFC 9745 + the Sunset Header Field RFC.
type CostMetricsResponse struct {
	Deprecation string                 `header:"Deprecation" doc:"Marks this endpoint as deprecated (RFC 9745)."`
	Sunset      string                 `header:"Sunset"      doc:"Indicative removal date — informational only."`
	Link        string                 `header:"Link"        doc:"Points to the successor endpoint."`
	Warning     string                 `header:"Warning"     doc:"Human-readable deprecation notice."`
	Body        map[string]interface{} `json:"body"`
}

// GetCostMetrics handler
func (s *Server) GetCostMetrics(ctx context.Context, input *CostMetricsRequest) (*CostMetricsResponse, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database service not available")
	}

	// Per-call warning so operators see legacy traffic in the service logs.
	// Cheap — this endpoint is low-volume and dashboard-scoped.
	fmt.Printf("[assure-api] DEPRECATED endpoint hit: GET /api/v1/cost-metrics " +
		"(start=%s end=%s project=%s) — clients should migrate to /api/v1/cost/runs/{run_id} or cost-api directly\n",
		input.StartDate, input.EndDate, input.ProjectID,
	)

	metrics, err := s.services.DB.GetCostMetrics(input.StartDate, input.EndDate, input.ProjectID)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch cost metrics: %w", err)
	}

	return &CostMetricsResponse{
		Deprecation: "true",
		Sunset:      "Wed, 01 Jul 2026 00:00:00 GMT",
		Link:        `</api/v1/cost/runs/{run_id}>; rel="successor-version"`,
		Warning:     `299 - "GET /api/v1/cost-metrics is deprecated; use cost-api /api/v1/cost/* or the assure proxy /api/v1/cost/runs/{run_id}"`,
		Body:        metrics,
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
