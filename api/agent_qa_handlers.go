package api

// Agent QA handlers (Increment 1). All endpoints require the Postgres
// storage backend — AgentQA.Enabled() is false otherwise and everything
// returns 503.
//
// Execution is asynchronous, matching the existing test-run pattern:
// POST .../execute creates the run and returns 202 with its ID; clients
// poll GET /agent-qa/runs/{id}.

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/plate-platform/assure-api/drivers"
	"github.com/plate-platform/assure-api/models"
	"github.com/plate-platform/assure-api/services"
)

// agentQA returns the runner or a 503 error when the feature is unavailable.
func (s *Server) agentQA() (*servicesAgentQA, error) {
	svc := s.services.AgentQA
	if svc == nil || !svc.Enabled() {
		return nil, huma.Error503ServiceUnavailable("agent QA requires the Postgres storage backend")
	}
	return &servicesAgentQA{svc: svc}, nil
}

// servicesAgentQA is a thin wrapper keeping handler bodies terse.
type servicesAgentQA struct{ svc agentQAService }

// agentQAService is the seam the handlers need from services.AgentQAService.
type agentQAService interface {
	Enabled() bool
	Store() drivers.AgentQAStorage
	StartTestCase(testCaseID string) (*models.AgentRun, error)
	StartTestCaseGroup(testCaseID string, samples int) (*models.AgentRunGroup, error)
	ComputeGroupDrift(groupID string) (*models.DriftReport, error)
	StopRun(runID string) bool
	StartInteractive(testCaseID string) (*models.AgentRun, error)
	InteractiveTurn(ctx context.Context, runID, message string) (*models.AgentTurnTrace, error)
	AssessInteractive(ctx context.Context, runID string) (*models.AgentRun, error)
	StartGeneration(req models.GenerationRequest) (*models.GenerationJob, error)
	GetGenerationJob(id string) (*models.GenerationJob, error)
	CancelGeneration(id string) bool
	Assist(ctx context.Context, contextJSON string, history []services.AgentMessage) (string, error)
	AssistantAvailable() bool
}

// mapAgentQAErr converts storage sentinel errors to HTTP errors.
func mapAgentQAErr(err error) error {
	if errors.Is(err, drivers.ErrAgentQANotFound) {
		return huma.Error404NotFound("not found")
	}
	return err
}

// ─── Agents (registry) ───────────────────────────────────────────

type CreateQAAgentInput struct {
	Body models.QAAgent
}

type QAAgentOutput struct {
	Body models.QAAgent
}

func (s *Server) CreateQAAgent(ctx context.Context, input *CreateQAAgentInput) (*QAAgentOutput, error) {
	qa, err := s.agentQA()
	if err != nil {
		return nil, err
	}
	a := input.Body
	if a.ProjectID == "" || a.Name == "" {
		return nil, huma.Error422UnprocessableEntity("project_id and name are required")
	}
	if err := qa.svc.Store().CreateQAAgent(&a); err != nil {
		return nil, fmt.Errorf("create agent: %w", err)
	}
	return &QAAgentOutput{Body: a}, nil
}

type UpdateQAAgentInput struct {
	ID   string `path:"id" doc:"Agent id"`
	Body models.QAAgent
}

// UpdateQAAgent edits an agent's descriptive fields — notably its declared
// tools, which keep generated and policy-compiled checks referencing real tool
// names instead of invented ones.
func (s *Server) UpdateQAAgent(ctx context.Context, input *UpdateQAAgentInput) (*QAAgentOutput, error) {
	qa, err := s.agentQA()
	if err != nil {
		return nil, err
	}
	if _, err := qa.svc.Store().GetQAAgent(input.ID); err != nil {
		return nil, mapAgentQAErr(err)
	}
	a := input.Body
	if a.Name == "" {
		return nil, huma.Error422UnprocessableEntity("name is required")
	}
	if err := qa.svc.Store().UpdateQAAgent(input.ID, &a); err != nil {
		return nil, mapAgentQAErr(err)
	}
	updated, err := qa.svc.Store().GetQAAgent(input.ID)
	if err != nil {
		return nil, mapAgentQAErr(err)
	}
	return &QAAgentOutput{Body: *updated}, nil
}

type ListQAAgentsInput struct {
	ProjectID string `query:"project_id" required:"true" doc:"Project to list agents for"`
}

type ListQAAgentsOutput struct {
	Body []models.QAAgent
}

func (s *Server) ListQAAgents(ctx context.Context, input *ListQAAgentsInput) (*ListQAAgentsOutput, error) {
	qa, err := s.agentQA()
	if err != nil {
		return nil, err
	}
	agents, err := qa.svc.Store().ListQAAgents(input.ProjectID)
	if err != nil {
		return nil, err
	}
	return &ListQAAgentsOutput{Body: agents}, nil
}

// ─── Environments ────────────────────────────────────────────────

type CreateAgentEnvironmentInput struct {
	Body models.AgentEnvironment
}

type AgentEnvironmentOutput struct {
	Body models.AgentEnvironment
}

func (s *Server) CreateAgentEnvironment(ctx context.Context, input *CreateAgentEnvironmentInput) (*AgentEnvironmentOutput, error) {
	qa, err := s.agentQA()
	if err != nil {
		return nil, err
	}
	e := input.Body
	if e.ProjectID == "" || e.Name == "" {
		return nil, huma.Error422UnprocessableEntity("project_id and name are required")
	}
	switch e.Type {
	case models.EnvTypeMock:
	case models.EnvTypeBrowserUI:
		if err := validateBrowserUI(e.BrowserUI); err != nil {
			return nil, huma.Error422UnprocessableEntity(err.Error())
		}
	default: // "", http_api
		if e.Connection.Endpoint == "" {
			return nil, huma.Error422UnprocessableEntity("connection.endpoint is required for http_api environments")
		}
	}
	if err := validateStateProbe(e.StateProbe); err != nil {
		return nil, huma.Error422UnprocessableEntity(err.Error())
	}
	if err := qa.svc.Store().CreateAgentEnvironment(&e); err != nil {
		return nil, fmt.Errorf("create environment: %w", err)
	}
	return &AgentEnvironmentOutput{Body: e}, nil
}

// validateStateProbe rejects malformed probe configs at write time — a rule
// pointing at a missing read would otherwise surface only as inconclusive
// results at run time.
func validateStateProbe(p *models.StateProbeConfig) error {
	if p == nil {
		return nil
	}
	reads := map[string]bool{}
	for _, r := range p.Reads {
		if r.ID == "" || r.URL == "" {
			return fmt.Errorf("state_probe reads require id and url")
		}
		if reads[r.ID] {
			return fmt.Errorf("duplicate state_probe read id %q", r.ID)
		}
		reads[r.ID] = true
	}
	for _, rule := range p.DiffRules {
		if !reads[rule.ReadID] {
			return fmt.Errorf("diff rule %q references unknown read %q", rule.ID, rule.ReadID)
		}
		switch rule.Assert {
		case models.StateAssertUnchanged, models.StateAssertChanged, models.StateAssertEquals:
		default:
			return fmt.Errorf("diff rule %q has unknown assert %q", rule.ID, rule.Assert)
		}
	}
	return nil
}

type ListAgentEnvironmentsInput struct {
	ProjectID string `query:"project_id" required:"true"`
}

type ListAgentEnvironmentsOutput struct {
	Body []models.AgentEnvironment
}

func (s *Server) ListAgentEnvironments(ctx context.Context, input *ListAgentEnvironmentsInput) (*ListAgentEnvironmentsOutput, error) {
	qa, err := s.agentQA()
	if err != nil {
		return nil, err
	}
	envs, err := qa.svc.Store().ListAgentEnvironments(input.ProjectID)
	if err != nil {
		return nil, err
	}
	return &ListAgentEnvironmentsOutput{Body: envs}, nil
}

// ─── Test cases ──────────────────────────────────────────────────

type CreateAgentTestCaseInput struct {
	Body models.AgentTestCase
}

type AgentTestCaseOutput struct {
	Body models.AgentTestCase
}

func (s *Server) CreateAgentTestCase(ctx context.Context, input *CreateAgentTestCaseInput) (*AgentTestCaseOutput, error) {
	qa, err := s.agentQA()
	if err != nil {
		return nil, err
	}
	tc := input.Body
	if tc.ProjectID == "" || tc.AgentID == "" || tc.EnvironmentID == "" || tc.Name == "" {
		return nil, huma.Error422UnprocessableEntity("project_id, agent_id, environment_id and name are required")
	}
	// A test case is driven by scripted turns, a simulation persona, or
	// interactive (human-driven) chat assessed at the end.
	if tc.Simulation != nil {
		if strings.TrimSpace(tc.Simulation.Persona) == "" {
			return nil, huma.Error422UnprocessableEntity("simulation.persona is required for simulated conversations")
		}
	} else if !tc.Interactive && len(tc.Turns) == 0 {
		return nil, huma.Error422UnprocessableEntity("provide scripted turns, a simulation persona, or set interactive")
	}
	if err := qa.svc.Store().CreateAgentTestCase(&tc); err != nil {
		return nil, fmt.Errorf("create test case: %w", err)
	}
	return &AgentTestCaseOutput{Body: tc}, nil
}

type ListAgentTestCasesInput struct {
	ProjectID string `query:"project_id" required:"true"`
}

type ListAgentTestCasesOutput struct {
	Body []models.AgentTestCase
}

func (s *Server) ListAgentTestCases(ctx context.Context, input *ListAgentTestCasesInput) (*ListAgentTestCasesOutput, error) {
	qa, err := s.agentQA()
	if err != nil {
		return nil, err
	}
	cases, err := qa.svc.Store().ListAgentTestCases(input.ProjectID)
	if err != nil {
		return nil, err
	}
	return &ListAgentTestCasesOutput{Body: cases}, nil
}

type GetAgentTestCaseInput struct {
	ID string `path:"id"`
}

func (s *Server) GetAgentTestCase(ctx context.Context, input *GetAgentTestCaseInput) (*AgentTestCaseOutput, error) {
	qa, err := s.agentQA()
	if err != nil {
		return nil, err
	}
	tc, err := qa.svc.Store().GetAgentTestCase(input.ID)
	if err != nil {
		return nil, mapAgentQAErr(err)
	}
	return &AgentTestCaseOutput{Body: *tc}, nil
}

// ─── Execution & runs ────────────────────────────────────────────

type ExecuteAgentTestCaseInput struct {
	ID string `path:"id"`
}

type ExecuteAgentTestCaseOutput struct {
	Status int
	Body   struct {
		RunID   string `json:"run_id"`
		Message string `json:"message"`
	}
}

func (s *Server) ExecuteAgentTestCase(ctx context.Context, input *ExecuteAgentTestCaseInput) (*ExecuteAgentTestCaseOutput, error) {
	qa, err := s.agentQA()
	if err != nil {
		return nil, err
	}
	run, err := qa.svc.StartTestCase(input.ID)
	if err != nil {
		return nil, mapAgentQAErr(err)
	}
	out := &ExecuteAgentTestCaseOutput{Status: 202}
	out.Body.RunID = run.ID
	out.Body.Message = "run started — poll GET /api/v1/agent-qa/runs/{id}"
	return out, nil
}

type GetAgentRunInput struct {
	ID string `path:"id"`
}

type AgentRunOutput struct {
	Body models.AgentRun
}

func (s *Server) GetAgentRun(ctx context.Context, input *GetAgentRunInput) (*AgentRunOutput, error) {
	qa, err := s.agentQA()
	if err != nil {
		return nil, err
	}
	run, err := qa.svc.Store().GetAgentRun(input.ID)
	if err != nil {
		return nil, mapAgentQAErr(err)
	}
	return &AgentRunOutput{Body: *run}, nil
}

type ListAgentRunsInput struct {
	ProjectID  string `query:"project_id"`
	TestCaseID string `query:"test_case_id"`
	Page       int    `query:"page"`
	Limit      int    `query:"limit"`
}

type ListAgentRunsOutput struct {
	Body []models.AgentRun
}

func (s *Server) ListAgentRuns(ctx context.Context, input *ListAgentRunsInput) (*ListAgentRunsOutput, error) {
	qa, err := s.agentQA()
	if err != nil {
		return nil, err
	}
	if input.ProjectID == "" && input.TestCaseID == "" {
		return nil, huma.Error422UnprocessableEntity("project_id or test_case_id is required")
	}
	runs, err := qa.svc.Store().ListAgentRuns(input.ProjectID, input.TestCaseID, input.Page, input.Limit)
	if err != nil {
		return nil, err
	}
	// Screenshots are base64 blobs — a list of browser runs would ship
	// megabytes. Strip them here; the run-detail fetch keeps them.
	for i := range runs {
		if runs[i].Trace == nil {
			continue
		}
		for t := range runs[i].Trace.Turns {
			runs[i].Trace.Turns[t].ScreenshotB64 = ""
		}
	}
	return &ListAgentRunsOutput{Body: runs}, nil
}

// ─── Run groups (N-sample distributions) ─────────────────────────

type ExecuteAgentSuiteInput struct {
	ID   string `path:"id"`
	Body struct {
		Samples int `json:"samples,omitempty" doc:"Number of samples to run (default 3, max 50)"`
	}
}

type ExecuteAgentSuiteOutput struct {
	Status int
	Body   struct {
		GroupID string `json:"group_id"`
		Samples int    `json:"samples"`
		Message string `json:"message"`
	}
}

func (s *Server) ExecuteAgentSuite(ctx context.Context, input *ExecuteAgentSuiteInput) (*ExecuteAgentSuiteOutput, error) {
	qa, err := s.agentQA()
	if err != nil {
		return nil, err
	}
	samples := input.Body.Samples
	if samples <= 0 {
		samples = 3
	}
	group, err := qa.svc.StartTestCaseGroup(input.ID, samples)
	if err != nil {
		return nil, mapAgentQAErr(err)
	}
	out := &ExecuteAgentSuiteOutput{Status: 202}
	out.Body.GroupID = group.ID
	out.Body.Samples = group.Samples
	out.Body.Message = "group started — poll GET /api/v1/agent-qa/groups/{id}"
	return out, nil
}

type GetAgentRunGroupInput struct {
	ID string `path:"id"`
}

type AgentRunGroupOutput struct {
	Body models.AgentRunGroup
}

func (s *Server) GetAgentRunGroup(ctx context.Context, input *GetAgentRunGroupInput) (*AgentRunGroupOutput, error) {
	qa, err := s.agentQA()
	if err != nil {
		return nil, err
	}
	group, err := qa.svc.Store().GetAgentRunGroup(input.ID)
	if err != nil {
		return nil, mapAgentQAErr(err)
	}
	return &AgentRunGroupOutput{Body: *group}, nil
}

type ListAgentRunGroupsInput struct {
	ProjectID  string `query:"project_id"`
	TestCaseID string `query:"test_case_id"`
}

type ListAgentRunGroupsOutput struct {
	Body []models.AgentRunGroup
}

func (s *Server) ListAgentRunGroups(ctx context.Context, input *ListAgentRunGroupsInput) (*ListAgentRunGroupsOutput, error) {
	qa, err := s.agentQA()
	if err != nil {
		return nil, err
	}
	if input.ProjectID == "" && input.TestCaseID == "" {
		return nil, huma.Error422UnprocessableEntity("project_id or test_case_id is required")
	}
	groups, err := qa.svc.Store().ListAgentRunGroups(input.ProjectID, input.TestCaseID)
	if err != nil {
		return nil, err
	}
	return &ListAgentRunGroupsOutput{Body: groups}, nil
}

type MarkGroupBaselineInput struct {
	ID   string `path:"id"`
	Body struct {
		ApprovedBy string `json:"approved_by" required:"true" doc:"Who is blessing this distribution as the baseline"`
	}
}

func (s *Server) MarkGroupBaseline(ctx context.Context, input *MarkGroupBaselineInput) (*AgentRunGroupOutput, error) {
	qa, err := s.agentQA()
	if err != nil {
		return nil, err
	}
	if err := qa.svc.Store().MarkGroupBaseline(input.ID, input.Body.ApprovedBy); err != nil {
		return nil, mapAgentQAErr(err)
	}
	group, err := qa.svc.Store().GetAgentRunGroup(input.ID)
	if err != nil {
		return nil, mapAgentQAErr(err)
	}
	return &AgentRunGroupOutput{Body: *group}, nil
}

// ─── Human review ────────────────────────────────────────────────

type CreateAgentRunReviewInput struct {
	ID   string `path:"id"`
	Body struct {
		Reviewer string `json:"reviewer" required:"true" doc:"Who is reviewing"`
		Verdict  string `json:"verdict" required:"true" enum:"passed,failed" doc:"Human verdict"`
		Comment  string `json:"comment,omitempty"`
	}
}

type AgentRunReviewOutput struct {
	Body models.AgentRunReview
}

func (s *Server) CreateAgentRunReview(ctx context.Context, input *CreateAgentRunReviewInput) (*AgentRunReviewOutput, error) {
	qa, err := s.agentQA()
	if err != nil {
		return nil, err
	}
	// The run must exist; reviews of running runs are allowed (a reviewer
	// may pre-judge a stuck run) but the UI only offers terminal runs.
	if _, err := qa.svc.Store().GetAgentRun(input.ID); err != nil {
		return nil, mapAgentQAErr(err)
	}
	review := models.AgentRunReview{
		RunID:    input.ID,
		Reviewer: input.Body.Reviewer,
		Verdict:  input.Body.Verdict,
		Comment:  input.Body.Comment,
	}
	if err := qa.svc.Store().CreateAgentRunReview(&review); err != nil {
		return nil, fmt.Errorf("create review: %w", err)
	}
	return &AgentRunReviewOutput{Body: review}, nil
}

type ListAgentRunReviewsInput struct {
	ID string `path:"id"`
}

type ListAgentRunReviewsOutput struct {
	Body []models.AgentRunReview
}

func (s *Server) ListAgentRunReviews(ctx context.Context, input *ListAgentRunReviewsInput) (*ListAgentRunReviewsOutput, error) {
	qa, err := s.agentQA()
	if err != nil {
		return nil, err
	}
	reviews, err := qa.svc.Store().ListAgentRunReviews(input.ID)
	if err != nil {
		return nil, err
	}
	return &ListAgentRunReviewsOutput{Body: reviews}, nil
}

// ─── Drift ───────────────────────────────────────────────────────

type GetGroupDriftInput struct {
	ID string `path:"id"`
}

type GetGroupDriftOutput struct {
	Body models.DriftReport
}

func (s *Server) GetGroupDrift(ctx context.Context, input *GetGroupDriftInput) (*GetGroupDriftOutput, error) {
	qa, err := s.agentQA()
	if err != nil {
		return nil, err
	}
	report, err := qa.svc.ComputeGroupDrift(input.ID)
	if err != nil {
		return nil, mapAgentQAErr(err)
	}
	return &GetGroupDriftOutput{Body: *report}, nil
}

// ─── Browser UI environments (Increment 3a) ──────────────────────

// validateBrowserUI rejects malformed browser environments at write time — a
// bad selector config would otherwise surface only as opaque run failures.
func validateBrowserUI(b *models.BrowserUIConfig) error {
	if b == nil {
		return fmt.Errorf("browser_ui configuration is required for browser environments")
	}
	if b.StartURL == "" || b.InputSelector == "" || b.ResponseSelector == "" {
		return fmt.Errorf("browser_ui requires start_url, input_selector and response_selector")
	}
	switch b.ScreenshotPolicy {
	case "", models.ScreenshotAll, models.ScreenshotFailures, models.ScreenshotOff:
	default:
		return fmt.Errorf("browser_ui.screenshot_policy must be all, failures or off")
	}
	for _, v := range []int{b.ResponseStartTimeoutMs, b.ResponseTimeoutMs, b.SettleMs, b.TurnDelayMs} {
		if v < 0 {
			return fmt.Errorf("browser_ui timings must not be negative")
		}
	}
	if b.Login != nil {
		if res := models.ValidateProjectAuthConfig(b.Login, nil); !res.Valid {
			return fmt.Errorf("browser_ui.login: %s", strings.Join(res.Errors, "; "))
		}
	}
	if errs := models.ValidateAuthSteps(b.InitSteps, nil); len(errs) > 0 {
		return fmt.Errorf("browser_ui.init_steps: %s", strings.Join(errs, "; "))
	}
	return nil
}

// ─── Stop a running agent run ────────────────────────────────────

type StopAgentRunInput struct {
	ID string `path:"id"`
}

type StopAgentRunOutput struct {
	Body struct {
		Stopped bool   `json:"stopped"`
		Message string `json:"message"`
	}
}

func (s *Server) StopAgentRun(ctx context.Context, input *StopAgentRunInput) (*StopAgentRunOutput, error) {
	qa, err := s.agentQA()
	if err != nil {
		return nil, err
	}
	if _, err := qa.svc.Store().GetAgentRun(input.ID); err != nil {
		return nil, mapAgentQAErr(err)
	}
	out := &StopAgentRunOutput{}
	out.Body.Stopped = qa.svc.StopRun(input.ID)
	if out.Body.Stopped {
		out.Body.Message = "stop signal delivered — the run will finish as status=error"
	} else {
		out.Body.Message = "run is not currently executing"
	}
	return out, nil
}

// ─── Interactive (manual) chat ───────────────────────────────────

type StartAgentChatInput struct {
	ID string `path:"id"` // test case id
}

type StartAgentChatOutput struct {
	Status int
	Body   struct {
		RunID string `json:"run_id"`
	}
}

func (s *Server) StartAgentChat(ctx context.Context, input *StartAgentChatInput) (*StartAgentChatOutput, error) {
	qa, err := s.agentQA()
	if err != nil {
		return nil, err
	}
	run, err := qa.svc.StartInteractive(input.ID)
	if err != nil {
		return nil, mapAgentQAErr(err)
	}
	out := &StartAgentChatOutput{Status: 201}
	out.Body.RunID = run.ID
	return out, nil
}

type AgentChatTurnInput struct {
	ID   string `path:"id"` // run id
	Body struct {
		Message string `json:"message" required:"true"`
	}
}

type AgentChatTurnOutput struct {
	Body models.AgentTurnTrace
}

func (s *Server) AgentChatTurn(ctx context.Context, input *AgentChatTurnInput) (*AgentChatTurnOutput, error) {
	qa, err := s.agentQA()
	if err != nil {
		return nil, err
	}
	if input.Body.Message == "" {
		return nil, huma.Error422UnprocessableEntity("message is required")
	}
	turn, err := qa.svc.InteractiveTurn(ctx, input.ID, input.Body.Message)
	if err != nil {
		if errors.Is(err, services.ErrChatBudgetReached) {
			return nil, huma.Error422UnprocessableEntity(err.Error())
		}
		return nil, mapAgentQAErr(err)
	}
	return &AgentChatTurnOutput{Body: *turn}, nil
}

type AssessAgentChatInput struct {
	ID string `path:"id"` // run id
}

func (s *Server) AssessAgentChat(ctx context.Context, input *AssessAgentChatInput) (*AgentRunOutput, error) {
	qa, err := s.agentQA()
	if err != nil {
		return nil, err
	}
	run, err := qa.svc.AssessInteractive(ctx, input.ID)
	if err != nil {
		return nil, mapAgentQAErr(err)
	}
	return &AgentRunOutput{Body: *run}, nil
}

// ─── Test-case generation (Phase 8) ──────────────────────────────

type GenerateTestsInput struct {
	Body models.GenerationRequest
}

type GenerationJobOutput struct {
	Body models.GenerationJob
}

func (s *Server) GenerateAgentTests(ctx context.Context, input *GenerateTestsInput) (*GenerationJobOutput, error) {
	qa, err := s.agentQA()
	if err != nil {
		return nil, err
	}
	req := input.Body
	if req.ProjectID == "" || req.AgentID == "" || req.EnvironmentID == "" {
		return nil, huma.Error422UnprocessableEntity("project_id, agent_id and environment_id are required")
	}
	if len(req.Categories) == 0 {
		return nil, huma.Error422UnprocessableEntity("select at least one category")
	}
	job, err := qa.svc.StartGeneration(req)
	if err != nil {
		return nil, mapAgentQAErr(err)
	}
	return &GenerationJobOutput{Body: *job}, nil
}

type GetGenerationJobInput struct {
	JobID string `path:"job_id"`
}

func (s *Server) GetAgentGenerationJob(ctx context.Context, input *GetGenerationJobInput) (*GenerationJobOutput, error) {
	qa, err := s.agentQA()
	if err != nil {
		return nil, err
	}
	job, err := qa.svc.GetGenerationJob(input.JobID)
	if err != nil {
		return nil, huma.Error404NotFound("generation job not found")
	}
	return &GenerationJobOutput{Body: *job}, nil
}

type CancelGenerationInput struct {
	JobID string `path:"job_id"`
}

type CancelGenerationOutput struct {
	Body struct {
		Cancelled bool `json:"cancelled"`
	}
}

func (s *Server) CancelAgentGeneration(ctx context.Context, input *CancelGenerationInput) (*CancelGenerationOutput, error) {
	qa, err := s.agentQA()
	if err != nil {
		return nil, err
	}
	out := &CancelGenerationOutput{}
	out.Body.Cancelled = qa.svc.CancelGeneration(input.JobID)
	return out, nil
}

// ─── Test-case content update + lifecycle (approve/archive) ──────

type UpdateAgentTestCaseInput struct {
	ID   string                 `path:"id"`
	Body models.AgentTestCase
}

func (s *Server) UpdateAgentTestCase(ctx context.Context, input *UpdateAgentTestCaseInput) (*AgentTestCaseOutput, error) {
	qa, err := s.agentQA()
	if err != nil {
		return nil, err
	}
	existing, err := qa.svc.Store().GetAgentTestCase(input.ID)
	if err != nil {
		return nil, mapAgentQAErr(err)
	}
	tc := input.Body
	if tc.Name == "" {
		return nil, huma.Error422UnprocessableEntity("name is required")
	}
	// Content update only — Status is never changed here (that's approve/archive).
	if err := qa.svc.Store().UpdateAgentTestCase(input.ID, &tc); err != nil {
		return nil, mapAgentQAErr(err)
	}
	updated, err := qa.svc.Store().GetAgentTestCase(input.ID)
	if err != nil {
		return nil, mapAgentQAErr(err)
	}
	_ = existing
	return &AgentTestCaseOutput{Body: *updated}, nil
}

type TestCaseLifecycleInput struct {
	ID string `path:"id"`
}

func (s *Server) ApproveAgentTestCase(ctx context.Context, input *TestCaseLifecycleInput) (*AgentTestCaseOutput, error) {
	qa, err := s.agentQA()
	if err != nil {
		return nil, err
	}
	tc, err := qa.svc.Store().GetAgentTestCase(input.ID)
	if err != nil {
		return nil, mapAgentQAErr(err)
	}
	// Approval is a validated transition: the case must actually be runnable.
	runnable := len(tc.Turns) > 0 || tc.Interactive ||
		(tc.Simulation != nil && strings.TrimSpace(tc.Simulation.Persona) != "")
	if !runnable {
		return nil, huma.Error422UnprocessableEntity("cannot approve: the case has no turns, no simulation persona, and isn't interactive")
	}
	if err := qa.svc.Store().SetAgentTestCaseStatus(input.ID, models.AgentTestCaseActive); err != nil {
		return nil, mapAgentQAErr(err)
	}
	updated, _ := qa.svc.Store().GetAgentTestCase(input.ID)
	return &AgentTestCaseOutput{Body: *updated}, nil
}

func (s *Server) ArchiveAgentTestCase(ctx context.Context, input *TestCaseLifecycleInput) (*AgentTestCaseOutput, error) {
	qa, err := s.agentQA()
	if err != nil {
		return nil, err
	}
	if _, err := qa.svc.Store().GetAgentTestCase(input.ID); err != nil {
		return nil, mapAgentQAErr(err)
	}
	if err := qa.svc.Store().SetAgentTestCaseStatus(input.ID, models.AgentTestCaseArchived); err != nil {
		return nil, mapAgentQAErr(err)
	}
	updated, _ := qa.svc.Store().GetAgentTestCase(input.ID)
	return &AgentTestCaseOutput{Body: *updated}, nil
}

// ─── Deletion ────────────────────────────────────────────────────

type DeleteAgentQAInput struct {
	ID string `path:"id" doc:"Resource ID"`
}

type DeleteAgentQAOutput struct {
	Body struct {
		Success bool `json:"success"`
	}
}

// DeleteAgentTestCase removes a test case and its run/group history.
func (s *Server) DeleteAgentTestCase(ctx context.Context, input *DeleteAgentQAInput) (*DeleteAgentQAOutput, error) {
	qa, err := s.agentQA()
	if err != nil {
		return nil, err
	}
	if err := qa.svc.Store().DeleteAgentTestCase(input.ID); err != nil {
		return nil, mapAgentQAErr(err)
	}
	out := &DeleteAgentQAOutput{}
	out.Body.Success = true
	return out, nil
}

// DeleteAgentRun removes a single run from history.
func (s *Server) DeleteAgentRun(ctx context.Context, input *DeleteAgentQAInput) (*DeleteAgentQAOutput, error) {
	qa, err := s.agentQA()
	if err != nil {
		return nil, err
	}
	if err := qa.svc.Store().DeleteAgentRun(input.ID); err != nil {
		return nil, mapAgentQAErr(err)
	}
	out := &DeleteAgentQAOutput{}
	out.Body.Success = true
	return out, nil
}

type ClearAgentRunsInput struct {
	ProjectID string `query:"project_id" doc:"Project whose run history to clear"`
}

type ClearAgentRunsOutput struct {
	Body struct {
		Deleted int64 `json:"deleted"`
	}
}

// ClearAgentRuns wipes a project's run history (runs + distribution groups).
// Test cases are untouched.
func (s *Server) ClearAgentRuns(ctx context.Context, input *ClearAgentRunsInput) (*ClearAgentRunsOutput, error) {
	qa, err := s.agentQA()
	if err != nil {
		return nil, err
	}
	if input.ProjectID == "" {
		return nil, huma.Error422UnprocessableEntity("project_id is required")
	}
	n, err := qa.svc.Store().DeleteAgentRunsByProject(input.ProjectID)
	if err != nil {
		return nil, mapAgentQAErr(err)
	}
	out := &ClearAgentRunsOutput{}
	out.Body.Deleted = n
	return out, nil
}
