// Cost proxy handlers — Phase 4.
//
// Per plan §16 and §17.2, the assure-enterprise-mfe CostDashboardTab calls
// assure-api (not cost-api directly). assure-api validates the user JWT,
// authorizes against the run/project, and forwards to cost-api with an
// S2S token. This file owns the forwarding layer.
//
// AUTHORIZATION GAP — known platform-wide limitation:
// As of this writing, Assure's broader auth model is "any authenticated user
// with a valid JWT can read any test run." There is NO per-run / per-project
// permission layer — see api/handlers.go GetTestRun, which performs no
// ownership check before returning the run. This proxy intentionally matches
// that behavior so consumers of /api/v1/cost/runs/{run_id} can see exactly
// the cost numbers for the runs they can already see via /api/v1/test-runs/{id}.
//
// Tightening per-run authorization on this proxy alone would NOT be a security
// improvement — a user denied the cost proxy could still hit GetTestRun and
// see the same run's metadata. The right fix is platform-wide: introduce a
// proper run/project permission model, then add the same check to every
// run-scoped handler (cost proxy included). That's out of scope here.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/danielgtaylor/huma/v2"
)

// costProxyClient is constructed lazily on first call. Lives at server scope
// so we share a single transport + token across requests.
type costProxyClient struct {
	baseURL  string
	token    string
	enabled  bool
	httpCli  *http.Client
}

var costProxy = newCostProxyClient()

func newCostProxyClient() *costProxyClient {
	url := os.Getenv("COST_API_URL")
	if url == "" {
		url = "http://localhost:8090"
	}
	tok := os.Getenv("COST_API_S2S_TOKEN")
	return &costProxyClient{
		baseURL: url,
		token:   tok,
		enabled: tok != "",
		httpCli: &http.Client{Timeout: 10 * time.Second},
	}
}

// ─── GET /api/v1/cost/runs/{run_id} ─────────────────────────────────────
//
// Proxies through to cost-api's matching endpoint. The CostDashboardTab in
// assure-enterprise-mfe calls this; cost-api never sees a user JWT.

type GetRunCostInput struct {
	RunID string `path:"run_id" doc:"Test run identifier"`
}

type GetRunCostOutput struct {
	Body json.RawMessage
}

func (s *Server) GetRunCost(ctx context.Context, in *GetRunCostInput) (*GetRunCostOutput, error) {
	if !costProxy.enabled {
		return nil, huma.Error503ServiceUnavailable(
			"cost proxy disabled (set COST_API_URL and COST_API_S2S_TOKEN to enable)",
		)
	}
	if in.RunID == "" {
		return nil, huma.Error400BadRequest("run_id is required")
	}

	url := fmt.Sprintf("%s/api/v1/cost/runs/%s", costProxy.baseURL, in.RunID)
	body, status, err := costProxy.proxyGET(ctx, url)
	if err != nil {
		return nil, huma.Error502BadGateway("cost-api unreachable", err)
	}

	if status == http.StatusNotFound {
		return nil, huma.Error404NotFound("no cost data for this run")
	}
	if status >= 400 {
		return nil, huma.NewError(status, fmt.Sprintf("cost-api returned %d", status), errors.New(string(body)))
	}
	return &GetRunCostOutput{Body: body}, nil
}

// proxyGET issues a server-to-server GET and returns the body + status.
func (c *costProxyClient) proxyGET(ctx context.Context, url string) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, 0, fmt.Errorf("cost proxy: build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")

	res, err := c.httpCli.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("cost proxy: do: %w", err)
	}
	defer res.Body.Close() //nolint:errcheck

	body, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, res.StatusCode, fmt.Errorf("cost proxy: read body: %w", err)
	}
	return body, res.StatusCode, nil
}
