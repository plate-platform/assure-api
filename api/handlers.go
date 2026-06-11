package api

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/plate-platform/assure-api/internal/github"
	"github.com/plate-platform/assure-api/internal/importer"
	"github.com/plate-platform/assure-api/models"
	"github.com/plate-platform/assure-api/internal/parser"
	"github.com/plate-platform/assure-api/services"
	"github.com/plate-platform/assure-api/internal/tooling"
)

var templateVarRe = regexp.MustCompile(`\$\{(\w+)\}`)

// === Test Project Handlers ===

type ListTestProjectsOutput struct {
	Body []models.TestProject
}

func (s *Server) ListTestProjects(ctx context.Context, input *struct{}) (*ListTestProjectsOutput, error) {
	fmt.Println("ListTestProjects called")
	if s.services.DB == nil {
		fmt.Println("ERROR: database not configured")
		return nil, fmt.Errorf("database not configured")
	}

	projects, err := s.services.DB.ListTestProjects()
	if err != nil {
		fmt.Printf("ERROR ListTestProjects: %v\n", err)
		return nil, err
	}

	// Enrich projects with suite count and run stats using bulk queries (2 calls total)
	suiteCounts, _ := s.services.DB.CountSuitesByProject()
	passedCounts, failedCounts, _ := s.services.DB.CountRunStatusesByProject()
	for i, p := range projects {
		projects[i].SuiteCount = suiteCounts[p.ID]
		projects[i].PassedRuns = passedCounts[p.ID]
		projects[i].FailedRuns = failedCounts[p.ID]
	}

	fmt.Printf("ListTestProjects returning %d projects\n", len(projects))
	return &ListTestProjectsOutput{Body: projects}, nil
}

type CreateTestProjectInput struct {
	Body struct {
		Name        string                    `json:"name" required:"true" doc:"Project name"`
		Description string                    `json:"description,omitempty" doc:"Project description"`
		BaseURL     string                    `json:"base_url" required:"true" doc:"Base URL for testing"`
		Framework   string                    `json:"framework,omitempty" doc:"Test framework (playwright, cypress)"`
		Language    string                    `json:"language,omitempty" doc:"Programming language"`
		AuthConfig  *models.ProjectAuthConfig `json:"auth_config,omitempty" doc:"Optional target-app pre-auth for analyze/generate"`
	}
}

type CreateTestProjectOutput struct {
	Body struct {
		models.TestProject
		AuthWarnings []string `json:"auth_warnings,omitempty" doc:"Advisory warnings about the saved auth_config"`
	}
}

func (s *Server) CreateTestProject(ctx context.Context, input *CreateTestProjectInput) (*CreateTestProjectOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}

	var authWarnings []string
	if input.Body.AuthConfig != nil {
		// Variables may not exist yet at create time, so credential references
		// are not verified here (a warning is emitted instead of an error).
		res := models.ValidateProjectAuthConfig(input.Body.AuthConfig, nil)
		if !res.Valid {
			return nil, huma.Error422UnprocessableEntity("invalid auth_config: " + strings.Join(res.Errors, "; "))
		}
		authWarnings = res.Warnings
	}

	project := &models.TestProject{
		Name:        input.Body.Name,
		Description: input.Body.Description,
		BaseURL:     input.Body.BaseURL,
		Framework:   input.Body.Framework,
		Language:    input.Body.Language,
		Status:      "active",
		AuthConfig:  input.Body.AuthConfig,
	}

	if err := s.services.DB.CreateTestProject(project); err != nil {
		return nil, err
	}

	out := &CreateTestProjectOutput{}
	out.Body.TestProject = *project
	out.Body.AuthWarnings = authWarnings
	return out, nil
}

type GetTestProjectInput struct {
	ID string `path:"id" doc:"Test project ID"`
}

type GetTestProjectOutput struct {
	Body models.TestProject
}

func (s *Server) GetTestProject(ctx context.Context, input *GetTestProjectInput) (*GetTestProjectOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}

	project, err := s.services.DB.GetTestProject(input.ID)
	if err != nil {
		return nil, err
	}

	return &GetTestProjectOutput{Body: *project}, nil
}

type UpdateTestProjectInput struct {
	ID   string `path:"id" doc:"Test project ID"`
	Body struct {
		Name        string                    `json:"name,omitempty"`
		Description string                    `json:"description,omitempty"`
		BaseURL     string                    `json:"base_url,omitempty"`
		Framework   string                    `json:"framework,omitempty"`
		Language    string                    `json:"language,omitempty"`
		Status      string                    `json:"status,omitempty"`
		AuthConfig  *models.ProjectAuthConfig `json:"auth_config,omitempty" doc:"Optional target-app pre-auth for analyze/generate"`
	}
}

type UpdateTestProjectOutput struct {
	Body struct {
		Success      bool     `json:"success"`
		AuthWarnings []string `json:"auth_warnings,omitempty" doc:"Advisory warnings about the saved auth_config"`
	}
}

func (s *Server) UpdateTestProject(ctx context.Context, input *UpdateTestProjectInput) (*UpdateTestProjectOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}

	var authWarnings []string
	if input.Body.AuthConfig != nil {
		// Project exists → verify credential variable references for real.
		vars, _ := s.services.DB.GetVariablesMap(input.ID, "")
		res := models.ValidateProjectAuthConfig(input.Body.AuthConfig, vars)
		if !res.Valid {
			return nil, huma.Error422UnprocessableEntity("invalid auth_config: " + strings.Join(res.Errors, "; "))
		}
		authWarnings = res.Warnings
	}

	project := &models.TestProject{
		Name:        input.Body.Name,
		Description: input.Body.Description,
		BaseURL:     input.Body.BaseURL,
		Framework:   input.Body.Framework,
		Language:    input.Body.Language,
		Status:      input.Body.Status,
		AuthConfig:  input.Body.AuthConfig,
	}

	if err := s.services.DB.UpdateTestProject(input.ID, project); err != nil {
		return nil, err
	}

	output := &UpdateTestProjectOutput{}
	output.Body.Success = true
	output.Body.AuthWarnings = authWarnings
	return output, nil
}

type DeleteTestProjectInput struct {
	ID string `path:"id" doc:"Test project ID"`
}

type DeleteTestProjectOutput struct {
	Body struct {
		Success bool `json:"success"`
	}
}

func (s *Server) DeleteTestProject(ctx context.Context, input *DeleteTestProjectInput) (*DeleteTestProjectOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}

	if err := s.services.DB.DeleteTestProject(input.ID); err != nil {
		return nil, err
	}

	output := &DeleteTestProjectOutput{}
	output.Body.Success = true
	return output, nil
}

// === Test Suite Handlers ===

type ListTestSuitesInput struct {
	ProjectID string `query:"project_id" doc:"Project ID to filter suites"`
}

type ListTestSuitesOutput struct {
	Body []models.TestSuite
}

func (s *Server) ListTestSuites(ctx context.Context, input *ListTestSuitesInput) (*ListTestSuitesOutput, error) {
	fmt.Printf("ListTestSuites called with project_id: %s\n", input.ProjectID)
	if s.services.DB == nil {
		fmt.Println("ERROR: database not configured")
		return nil, fmt.Errorf("database not configured")
	}

	suites, err := s.services.DB.ListTestSuites(input.ProjectID)
	if err != nil {
		fmt.Printf("ERROR ListTestSuites: %v\n", err)
		return nil, err
	}

	fmt.Printf("ListTestSuites returning %d suites\n", len(suites))
	return &ListTestSuitesOutput{Body: suites}, nil
}

type CreateTestSuiteInput struct {
	Body struct {
		ProjectID   string `json:"project_id" required:"true"`
		Name        string `json:"name" required:"true"`
		Description string `json:"description,omitempty"`
		Status      string `json:"status,omitempty"`
	}
}

type CreateTestSuiteOutput struct {
	Body models.TestSuite
}

func (s *Server) CreateTestSuite(ctx context.Context, input *CreateTestSuiteInput) (*CreateTestSuiteOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}

	status := input.Body.Status
	if status == "" {
		status = "draft"
	}

	suite := &models.TestSuite{
		ProjectID:   input.Body.ProjectID,
		Name:        input.Body.Name,
		Description: input.Body.Description,
		Status:      status,
	}

	if err := s.services.DB.CreateTestSuite(suite); err != nil {
		return nil, err
	}

	return &CreateTestSuiteOutput{Body: *suite}, nil
}

type GetTestSuiteInput struct {
	ID string `path:"id" doc:"Test suite ID"`
}

type GetTestSuiteOutput struct {
	Body models.TestSuite
}

func (s *Server) GetTestSuite(ctx context.Context, input *GetTestSuiteInput) (*GetTestSuiteOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}

	suite, err := s.services.DB.GetTestSuite(input.ID)
	if err != nil {
		return nil, err
	}

	return &GetTestSuiteOutput{Body: *suite}, nil
}

type UpdateTestSuiteInput struct {
	ID   string `path:"id" doc:"Test suite ID"`
	Body struct {
		Name        string `json:"name,omitempty"`
		Description string `json:"description,omitempty"`
		Status      string `json:"status,omitempty"`
	}
}

type UpdateTestSuiteOutput struct {
	Body struct {
		Success bool `json:"success"`
	}
}

func (s *Server) UpdateTestSuite(ctx context.Context, input *UpdateTestSuiteInput) (*UpdateTestSuiteOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}

	suite := &models.TestSuite{
		Name:        input.Body.Name,
		Description: input.Body.Description,
		Status:      input.Body.Status,
	}

	if err := s.services.DB.UpdateTestSuite(input.ID, suite); err != nil {
		return nil, err
	}

	output := &UpdateTestSuiteOutput{}
	output.Body.Success = true
	return output, nil
}

type DeleteTestSuiteInput struct {
	ID string `path:"id" doc:"Test suite ID"`
}

type DeleteTestSuiteOutput struct {
	Body struct {
		Success bool `json:"success"`
	}
}

func (s *Server) DeleteTestSuite(ctx context.Context, input *DeleteTestSuiteInput) (*DeleteTestSuiteOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}

	if err := s.services.DB.DeleteTestSuite(input.ID); err != nil {
		return nil, err
	}

	output := &DeleteTestSuiteOutput{}
	output.Body.Success = true
	return output, nil
}

type ExportTestSuiteInput struct {
	ID        string `path:"id" doc:"Test suite ID to export"`
	Framework string `query:"framework" default:"playwright" doc:"Export framework"`
	Language  string `query:"language" default:"typescript" doc:"Programming language"`
}

type ExportTestSuiteOutput struct {
	Body struct {
		Code      string `json:"code"`
		Framework string `json:"framework"`
		Language  string `json:"language"`
		// Issue 2b — populated only for login-gated projects: a standalone
		// Playwright auth fixture so the exported tests (which carry no inline
		// login) run authenticated via storageState.
		AuthSetup        string `json:"auth_setup,omitempty"`        // auth.setup.ts
		PlaywrightConfig string `json:"playwright_config,omitempty"` // playwright.config.ts
		AuthNote         string `json:"auth_note,omitempty"`
	}
}

func (s *Server) ExportTestSuite(ctx context.Context, input *ExportTestSuiteInput) (*ExportTestSuiteOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}

	suite, err := s.services.DB.GetTestSuite(input.ID)
	if err != nil {
		return nil, err
	}

	cases, err := s.services.DB.ListTestCases(input.ID)
	if err != nil {
		return nil, err
	}

	code := s.services.Exporter.ExportSuiteToPlaywright(suite, cases)

	output := &ExportTestSuiteOutput{}
	output.Body.Code = code
	output.Body.Framework = "playwright"
	output.Body.Language = input.Language

	// Issue 2b: for a login-gated project, emit a Playwright auth fixture so the
	// exported tests authenticate via storageState instead of inline login. The
	// test bodies stay clean (login is handled by the runner at execution time and
	// by this fixture on export).
	if suite.ProjectID != "" {
		if project, perr := s.services.DB.GetTestProject(suite.ProjectID); perr == nil && project.AuthConfig.IsAuthEnabled() {
			authSetup, pwConfig := s.services.Exporter.PlaywrightAuthFixture(project.AuthConfig)
			output.Body.AuthSetup = authSetup
			output.Body.PlaywrightConfig = pwConfig
			output.Body.AuthNote = "Login-gated project: save auth.setup.ts and playwright.config.ts alongside the test file. " +
				"The config runs auth.setup.ts first (setup dependency) and applies the saved session to the tests. " +
				"Provide credentials via the environment variables referenced in auth.setup.ts."
		}
	}
	return output, nil
}

// === Run Test Suite Handler ===

type RunTestSuiteInput struct {
	ID   string `path:"id" doc:"Test suite ID to run"`
	Body struct {
		Environment      string `json:"environment,omitempty" doc:"Target environment for test execution"`
		EnvironmentID    string `json:"environment_id,omitempty" doc:"Variable environment ID for variable resolution"`
		BrowserType      string `json:"browser_type,omitempty" doc:"Browser type: 'local' for Chromium, 'cloud' for Browserbase"`
		InterStepDelayMs *int   `json:"inter_step_delay_ms,omitempty" doc:"Delay in milliseconds between test steps; overrides server default"`
	}
}

type RunTestSuiteOutput struct {
	Body struct {
		TestRunID string `json:"test_run_id,omitempty"`
		Status    string `json:"status"`
	}
}

func (s *Server) RunTestSuite(ctx context.Context, input *RunTestSuiteInput) (*RunTestSuiteOutput, error) {
	fmt.Printf("RunTestSuite called: suite_id=%s\n", input.ID)
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}

	// Check the suite exists
	suite, err := s.services.DB.GetTestSuite(input.ID)
	if err != nil {
		return nil, fmt.Errorf("suite not found: %w", err)
	}

	// Get project base URL for resolving relative navigate URLs
	var projectBaseURL string
	if project, pErr := s.services.DB.GetTestProject(suite.ProjectID); pErr == nil && project.BaseURL != "" {
		projectBaseURL = project.BaseURL
	}

	// Get all test cases in the suite
	testCases, err := s.services.DB.ListTestCases(input.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to get test cases: %w", err)
	}

	// Resolve relative URLs in navigate steps
	if projectBaseURL != "" {
		for ti := range testCases {
			for si := range testCases[ti].Steps {
				step := &testCases[ti].Steps[si]
				if (step.Type == "navigate" || step.Action == "navigate") && step.URL != "" && strings.HasPrefix(step.URL, "/") {
					step.URL = strings.TrimRight(projectBaseURL, "/") + step.URL
				}
			}
		}
	}

	env := input.Body.Environment
	if env == "" {
		env = "test"
	}

	startTime := time.Now()
	testRun := &models.TestRun{
		SuiteID:       input.ID,
		ProjectID:     suite.ProjectID,
		Status:        "running",
		ExecutionMode: "manual",
		Environment:   env,
		TotalTests:    len(testCases),
		PassedTests:   0,
		FailedTests:   0,
		StartedAt:     &startTime,
		CreatedAt:     &startTime,
	}

	if err := s.services.DB.CreateTestRun(testRun); err != nil {
		return nil, fmt.Errorf("failed to create test run: %w", err)
	}
	testRunID := testRun.ID
	fmt.Printf("✓ Created suite test run: %s\n", testRunID)

	// Build a cancellable context rooted at context.Background() so that
	// returning the HTTP response does not cancel the ongoing execution.
	runBase := context.Background()
	if input.Body.InterStepDelayMs != nil {
		runBase = context.WithValue(runBase, services.InterStepDelayKey{}, *input.Body.InterStepDelayMs)
	}
	runCtx, runCancel := context.WithCancel(runBase)
	// Auto-login for login-gated projects (Issue 2a) — applied per case by the
	// browser runner before each test's steps.
	runCtx = s.withProjectAuth(runCtx, suite.ProjectID)
	s.runMu.Lock()
	s.runningTests[testRunID] = runCancel
	s.runMu.Unlock()

	// Per-step SSE publisher (strips screenshot to keep payload small)
	allSteps := []map[string]interface{}{}
	onStepComplete := func(stepResult map[string]interface{}) {
		// Strip screenshot before saving to DB
		dbStep := make(map[string]interface{}, len(stepResult))
		for k, v := range stepResult {
			if k != "screenshot" {
				dbStep[k] = v
			}
		}
		allSteps = append(allSteps, dbStep)

		// Count overall passed/failed across all test cases so far
		pcnt, fcnt := 0, 0
		for _, st := range allSteps {
			if stStatus, ok := st["status"].(string); ok {
				switch stStatus {
				case "passed", "healed":
					pcnt++
				case "failed":
					fcnt++
				}
			}
		}

		s.sseHub.Publish(SSEEvent{
			Type:  "step_complete",
			RunID: testRunID,
			Data: map[string]interface{}{
				"step":         stepResult,
				"total_steps":  len(allSteps),
				"passed_steps": pcnt,
				"failed_steps": fcnt,
				"status":       "running",
			},
		})
	}

	go func() {
		defer func() {
			runCancel()
			s.runMu.Lock()
			delete(s.runningTests, testRunID)
			s.runMu.Unlock()
		}()

		passed := 0
		failed := 0
		status := "passed"
		browserType := input.Body.BrowserType

		if s.services.Browserbase != nil {
			// Fetch variables for this project + environment for runtime resolution
			envID := input.Body.EnvironmentID
			varsMap, _ := s.services.DB.GetVariablesMap(suite.ProjectID, envID)

			for _, tc := range testCases {
				if runCtx.Err() != nil {
					status = "cancelled"
					break
				}

				// Resolve template variables before execution
				if len(varsMap) > 0 {
					for si := range tc.Steps {
						tc.Steps[si], _ = services.ResolveStepVariables(&tc.Steps[si], varsMap)
					}
				}

				var result *services.TestCaseResult
				var execErr error
				if services.IsAPITestCase(&tc) {
					fmt.Printf("Running API test case in suite: %s\n", tc.Name)
					result, execErr = s.services.APIRunner.ExecuteTestCase(runCtx, &tc, onStepComplete)
				} else {
					// Plan 03 Carry-over 1 — prefer the registry runner when the
					// operator opted in AND every step in the case is supported.
					if s.services.Config.Execution.UseRegistryRunner &&
						s.services.ScenarioRunner != nil &&
						s.services.ScenarioRunner.CanRunTestCase(&tc) {
						fmt.Printf("Suite test case %s — execution path: registry runner\n", tc.ID)
						runnerResult, rerr := s.services.ScenarioRunner.ExecuteTestCase(runCtx, &tc, "", onStepComplete)
						if runnerResult != nil {
							result = &services.TestCaseResult{
								Status:      runnerResult.Status,
								PassedSteps: runnerResult.PassedSteps,
								FailedSteps: runnerResult.FailedSteps,
								DurationMs:  runnerResult.DurationMs,
								StepResults: runnerResult.StepResults,
								SessionID:   runnerResult.SessionID,
								StreamURL:   runnerResult.StreamURL,
							}
						}
						execErr = rerr
					} else if s.services.Browserbase != nil {
						result, execErr = s.services.Browserbase.ExecuteTestCase(runCtx, &tc, browserType, onStepComplete)
					} else {
						execErr = fmt.Errorf("no browser executor available: registry runner not enabled and Browserbase service not configured")
					}
				}

				if execErr != nil {
					fmt.Printf("Suite test case %s failed: %v\n", tc.ID, execErr)
					failed++
					status = "failed"
				} else if result != nil && result.Status == "passed" {
					passed++
				} else {
					failed++
					status = "failed"
				}
			}
		} else {
			// Mock execution
			passed = len(testCases)
		}

		if runCtx.Err() != nil {
			status = "cancelled"
		}

		completedTime := time.Now()
		testRun.Status = status
		testRun.PassedTests = passed
		testRun.FailedTests = failed
		testRun.CompletedAt = &completedTime
		testRun.Results = map[string]interface{}{
			"steps":        allSteps,
			"total_steps":  len(allSteps),
			"passed_steps": passed,
			"failed_steps": failed,
		}
		if err := s.services.DB.UpdateTestRun(testRunID, testRun); err != nil {
			fmt.Printf("Failed to update suite test run final status: %v\n", err)
		}

		terminalEvt := "run_complete"
		if status == "failed" {
			terminalEvt = "run_failed"
		} else if status == "cancelled" {
			terminalEvt = "run_cancelled"
		}
		s.sseHub.Publish(SSEEvent{
			Type:  terminalEvt,
			RunID: testRunID,
			Data: map[string]interface{}{
				"status":       status,
				"passed_steps": passed,
				"failed_steps": failed,
			},
		})
		fmt.Printf("RunTestSuite completed: status=%s, passed=%d, failed=%d\n", status, passed, failed)
	}()

	output := &RunTestSuiteOutput{}
	output.Body.TestRunID = testRunID
	output.Body.Status = "running"
	return output, nil
}

// === Test Case Handlers ===

type ListTestCasesInput struct {
	SuiteID string `query:"suite_id" doc:"Suite ID to filter cases"`
}

type ListTestCasesOutput struct {
	Body []models.TestCase
}

func (s *Server) ListTestCases(ctx context.Context, input *ListTestCasesInput) (*ListTestCasesOutput, error) {
	fmt.Printf("ListTestCases called with suite_id: %s\n", input.SuiteID)
	if s.services.DB == nil {
		fmt.Println("ERROR: database not configured")
		return nil, fmt.Errorf("database not configured")
	}

	cases, err := s.services.DB.ListTestCases(input.SuiteID)
	if err != nil {
		fmt.Printf("ERROR ListTestCases: %v\n", err)
		return nil, err
	}

	fmt.Printf("ListTestCases returning %d cases\n", len(cases))
	for i, c := range cases {
		fmt.Printf("  Case %d: ID=%s, Name=%s, Steps=%d\n", i, c.ID, c.Name, len(c.Steps))
	}
	return &ListTestCasesOutput{Body: cases}, nil
}

type CreateTestCaseInput struct {
	Body struct {
		SuiteID     string            `json:"suite_id" required:"true"`
		Name        string            `json:"name" required:"true"`
		Description string            `json:"description,omitempty"`
		Steps       []models.TestStep `json:"steps,omitempty"`
		Status      string            `json:"status,omitempty"`
		Priority    string            `json:"priority,omitempty"`
	}
}

type CreateTestCaseOutput struct {
	Body models.TestCase
}

func (s *Server) CreateTestCase(ctx context.Context, input *CreateTestCaseInput) (*CreateTestCaseOutput, error) {
	fmt.Printf("CreateTestCase called: suite_id=%s, name=%s, steps=%d\n", input.Body.SuiteID, input.Body.Name, len(input.Body.Steps))
	if s.services.DB == nil {
		fmt.Println("ERROR: database not configured")
		return nil, fmt.Errorf("database not configured")
	}

	status := input.Body.Status
	if status == "" {
		status = "draft"
	}

	priority := input.Body.Priority
	if priority == "" {
		priority = "medium"
	}

	testCase := &models.TestCase{
		SuiteID:     input.Body.SuiteID,
		Name:        input.Body.Name,
		Description: input.Body.Description,
		Steps:       input.Body.Steps,
		Status:      status,
		Priority:    priority,
	}

	if err := validateSteps(testCase.Steps); err != nil {
		return nil, huma.Error400BadRequest(err.Error())
	}

	fmt.Printf("Creating test case with %d steps\n", len(testCase.Steps))
	for i, step := range testCase.Steps {
		fmt.Printf("  Step %d: Action=%s, Selector=%s\n", i, step.Action, step.Selector)
	}

	if err := s.services.DB.CreateTestCase(testCase); err != nil {
		fmt.Printf("ERROR CreateTestCase: %v\n", err)
		return nil, err
	}

	fmt.Printf("Created test case with ID: %s\n", testCase.ID)
	return &CreateTestCaseOutput{Body: *testCase}, nil
}

// validateSteps runs models.ValidateStep on each step in the slice and returns
// a wrapped error including the step index so users can locate the bad entry.
func validateSteps(steps []models.TestStep) error {
	for i := range steps {
		if err := models.ValidateStep(&steps[i]); err != nil {
			return fmt.Errorf("step %d: %s", i+1, err.Error())
		}
	}
	return nil
}

type GetTestCaseInput struct {
	ID string `path:"id" doc:"Test case ID"`
}

type GetTestCaseOutput struct {
	Body models.TestCase
}

func (s *Server) GetTestCase(ctx context.Context, input *GetTestCaseInput) (*GetTestCaseOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}

	testCase, err := s.services.DB.GetTestCase(input.ID)
	if err != nil {
		return nil, err
	}

	return &GetTestCaseOutput{Body: *testCase}, nil
}

type UpdateTestCaseInput struct {
	ID   string `path:"id" doc:"Test case ID"`
	Body struct {
		Name                    string            `json:"name,omitempty"`
		Description             string            `json:"description,omitempty"`
		Steps                   []models.TestStep `json:"steps,omitempty"`
		Status                  string            `json:"status,omitempty"`
		Priority                string            `json:"priority,omitempty"`
		SelfHealingEnabled      *bool             `json:"self_healing_enabled,omitempty"`
		VisualValidationEnabled *bool             `json:"visual_validation_enabled,omitempty"`
	}
}

type UpdateTestCaseOutput struct {
	Body struct {
		Success bool `json:"success"`
	}
}

func (s *Server) UpdateTestCase(ctx context.Context, input *UpdateTestCaseInput) (*UpdateTestCaseOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}

	testCase := &models.TestCase{
		Name:        input.Body.Name,
		Description: input.Body.Description,
		Steps:       input.Body.Steps,
		Status:      input.Body.Status,
		Priority:    input.Body.Priority,
	}

	// Handle optional boolean fields
	if input.Body.SelfHealingEnabled != nil {
		testCase.SelfHealingEnabled = *input.Body.SelfHealingEnabled
	}
	if input.Body.VisualValidationEnabled != nil {
		testCase.VisualValidationEnabled = *input.Body.VisualValidationEnabled
	}

	if err := validateSteps(testCase.Steps); err != nil {
		return nil, huma.Error400BadRequest(err.Error())
	}

	if err := s.services.DB.UpdateTestCase(input.ID, testCase); err != nil {
		return nil, err
	}

	output := &UpdateTestCaseOutput{}
	output.Body.Success = true
	return output, nil
}

type DeleteTestCaseInput struct {
	ID string `path:"id" doc:"Test case ID"`
}

type DeleteTestCaseOutput struct {
	Body struct {
		Success bool `json:"success"`
	}
}

func (s *Server) DeleteTestCase(ctx context.Context, input *DeleteTestCaseInput) (*DeleteTestCaseOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}

	if err := s.services.DB.DeleteTestCase(input.ID); err != nil {
		return nil, err
	}

	output := &DeleteTestCaseOutput{}
	output.Body.Success = true
	return output, nil
}

// === Execute Test Case Handler ===

type ExecuteTestCaseInput struct {
	ID   string `path:"id" doc:"Test case ID to execute"`
	Body struct {
		Environment      string `json:"environment,omitempty" doc:"Target environment for test execution"`
		BrowserType      string `json:"browser_type,omitempty" doc:"Browser type: 'local' for Chromium, 'cloud' for Browserbase"`
		InterStepDelayMs *int   `json:"inter_step_delay_ms,omitempty" doc:"Delay in milliseconds between test steps; overrides server default"`
	}
}

type ExecuteTestCaseOutput struct {
	Body struct {
		Status         string `json:"status"`
		TestRunID      string `json:"test_run_id,omitempty"`
		TotalSteps     int    `json:"total_steps"`
		PassedSteps    int    `json:"passed_steps"`
		FailedSteps    int    `json:"failed_steps"`
		DurationMs     int64  `json:"duration_ms"`
		TestCaseID     string `json:"test_case_id"`
		TestCaseName   string `json:"test_case_name"`
		BrowserSession struct {
			ID        string `json:"id,omitempty"`
			StreamURL string `json:"stream_url,omitempty"`
			Status    string `json:"status,omitempty"`
			IsLocal   bool   `json:"is_local,omitempty"`
		} `json:"browser_session,omitempty"`
		// Pre-run validation: set when required variables are missing
		Validation *models.VariableValidationResult `json:"validation,omitempty"`
	}
}

// withProjectAuth wraps ctx so the runner logs in (auth_config) before executing
// a login-gated project's tests. No-op when the project has no enabled
// auth_config; on any lookup error the run proceeds unauthenticated.
func (s *Server) withProjectAuth(ctx context.Context, projectID string) context.Context {
	if projectID == "" || s.services.DB == nil {
		return ctx
	}
	project, err := s.services.DB.GetTestProject(projectID)
	if err != nil || project == nil || !project.AuthConfig.IsAuthEnabled() {
		return ctx
	}
	authVars, _ := s.services.DB.GetVariablesMap(projectID, "")
	return services.WithRunAuth(ctx, project.AuthConfig, authVars)
}

func (s *Server) ExecuteTestCase(ctx context.Context, input *ExecuteTestCaseInput) (*ExecuteTestCaseOutput, error) {
	fmt.Printf("ExecuteTestCase called: test_case_id=%s\n", input.ID)
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}

	// Get the test case
	testCase, err := s.services.DB.GetTestCase(input.ID)
	if err != nil {
		return nil, fmt.Errorf("test case not found: %w", err)
	}

	// Get suite to access project_id
	suite, err := s.services.DB.GetTestSuite(testCase.SuiteID)
	if err != nil {
		fmt.Printf("Warning: Could not get suite info: %v\n", err)
	}
	projectID := ""
	if suite != nil {
		projectID = suite.ProjectID
	}

	// Create test run immediately with status="running"
	startTime := time.Now()
	testRun := &models.TestRun{
		SuiteID:       testCase.SuiteID,
		ProjectID:     projectID,
		TestCaseID:    testCase.ID,
		Status:        "running",
		ExecutionMode: "manual",
		StartedAt:     &startTime,
		CreatedAt:     &startTime,
		Results: map[string]interface{}{
			"project_id":   projectID,
			"test_case_id": testCase.ID,
			"goal":         testCase.Name,
			"steps":        []map[string]interface{}{},
		},
	}

	if err := s.services.DB.CreateTestRun(testRun); err != nil {
		fmt.Printf("Failed to create test run: %v\n", err)
		return nil, fmt.Errorf("failed to create test run: %w", err)
	}
	testRunID := testRun.ID
	fmt.Printf("✓ Created test run: %s\n", testRunID)

	// Create a cancellable context so StopTestRun can interrupt this execution.
	// Use context.Background() so returning the HTTP response early does not
	// cancel the ongoing test execution goroutine.
	runBase := context.Background()
	if input.Body.InterStepDelayMs != nil {
		runBase = context.WithValue(runBase, services.InterStepDelayKey{}, *input.Body.InterStepDelayMs)
	}
	runCtx, runCancel := context.WithCancel(runBase)
	// Auto-login for login-gated projects (Issue 2a) — the browser runner logs
	// in on the execution session before the test's steps.
	runCtx = s.withProjectAuth(runCtx, projectID)
	s.runMu.Lock()
	s.runningTests[testRunID] = runCancel
	s.runMu.Unlock()

	// Callback to update test run with each step
	onStepComplete := func(stepResult map[string]interface{}) {
		if testRun.Results == nil {
			testRun.Results = make(map[string]interface{})
		}

		// Build a DB-safe copy of the step without the screenshot field.
		// Screenshots can be 200KB-5MB encoded as base64; accumulating them in
		// testRun.Results causes the JSON payload to grow with every step and
		// eventually triggers a Supabase statement timeout (Postgres error 57014).
		dbStep := make(map[string]interface{}, len(stepResult))
		for k, v := range stepResult {
			if k != "screenshot" {
				dbStep[k] = v
			}
		}

		// Get existing steps or initialize
		steps, _ := testRun.Results["steps"].([]map[string]interface{})
		steps = append(steps, dbStep)
		testRun.Results["steps"] = steps
		testRun.Results["total_steps"] = len(steps)

		// Update the test run in database
		if updateErr := s.services.DB.UpdateTestRun(testRunID, testRun); updateErr != nil {
			fmt.Printf("Failed to update test run with step: %v\n", updateErr)
		}

		// Publish SSE event so the frontend receives real-time step updates.
		pcnt, fcnt := 0, 0
		for _, st := range steps {
			if stStatus, ok := st["status"].(string); ok {
				switch stStatus {
				case "passed", "healed":
					pcnt++
				case "failed":
					fcnt++
				}
			}
		}
		s.sseHub.Publish(SSEEvent{
			Type:  "step_complete",
			RunID: testRunID,
			Data: map[string]interface{}{
				"step":         stepResult,
				"total_steps":  len(steps),
				"passed_steps": pcnt,
				"failed_steps": fcnt,
				"status":       "running",
			},
		})
	}

	// Resolve template variables (${VAR}) in test steps before execution
	var varsMap map[string]string
	if projectID != "" {
		envName := input.Body.Environment
		varsMap, _ = s.services.DB.GetVariablesMap(projectID, envName)
		if len(varsMap) > 0 {
			for si := range testCase.Steps {
				testCase.Steps[si], _ = services.ResolveStepVariables(&testCase.Steps[si], varsMap)
			}
		}
	}

	// Pre-run validation: block execution if required auth/secret variables are missing
	if services.IsAPITestCase(testCase) || testCase.TestType == "api" {
		validation := services.ValidateTestCaseVariables(testCase, varsMap)
		if !validation.Valid {
			// Check if any missing vars are auth-related (secrets)
			hasAuthMissing := false
			for _, uv := range validation.UnresolvedVars {
				if uv.VarType == "secret" {
					hasAuthMissing = true
					break
				}
			}
			// Block execution and return validation result
			msg := fmt.Sprintf("This test requires %d unconfigured variable(s) before it can run: %s",
				len(validation.MissingVars), strings.Join(validation.MissingVars, ", "))
			if hasAuthMissing {
				msg = fmt.Sprintf("Authentication required: this API test needs %s configured before execution.",
					strings.Join(validation.MissingVars, ", "))
			}
			fmt.Printf("Pre-run validation failed: %s\n", msg)

			// Cancel the test run we created
			now := time.Now()
			testRun.Status = "blocked"
			testRun.ErrorMessage = msg
			testRun.CompletedAt = &now
			_ = s.services.DB.UpdateTestRun(testRunID, testRun)

			runCancel()
			s.runMu.Lock()
			delete(s.runningTests, testRunID)
			s.runMu.Unlock()

			output := &ExecuteTestCaseOutput{}
			output.Body.Status = "blocked"
			output.Body.TotalSteps = len(testCase.Steps)
			output.Body.TestCaseID = testCase.ID
			output.Body.TestCaseName = testCase.Name
			output.Body.Validation = &validation
			return output, nil
		}
	}

	// Kick off the test in a background goroutine so the HTTP response returns
	// immediately, allowing the frontend to subscribe to SSE before the first step.
	go func() {
		defer func() {
			runCancel()
			s.runMu.Lock()
			delete(s.runningTests, testRunID)
			s.runMu.Unlock()
		}()

		totalSteps := len(testCase.Steps)
		passedSteps := 0
		failedSteps := 0
		status := "passed"
		var durationMs int64 = 0
		var sessionID, streamURL string
		var runErrMsg string // execution error (e.g. auto-login failure) surfaced on the run

		// Route API test cases to the headless API runner — no browser needed
		if services.IsAPITestCase(testCase) || testCase.TestType == "api" {
			fmt.Printf("API test case detected — running headlessly: %s\n", testCase.Name)
			apiResult, apiErr := s.services.APIRunner.ExecuteTestCase(runCtx, testCase, onStepComplete)
			if apiErr != nil {
				fmt.Printf("API test case execution failed: %v\n", apiErr)
				failedSteps = totalSteps
				status = "failed"
				runErrMsg = apiErr.Error()
			} else if apiResult != nil {
				passedSteps = apiResult.PassedSteps
				failedSteps = apiResult.FailedSteps
				durationMs = apiResult.DurationMs
				status = apiResult.Status
			}
		} else if hasUIExecutor(s.services, testCase) {
			// UI test: run via browser. Plan 03 Carry-over 1 — prefer registry
			// runner when opted in + supported; fall back to legacy.
			browserType := input.Body.BrowserType
			var result *services.TestCaseResult
			var err error
			if s.services.Config.Execution.UseRegistryRunner &&
				s.services.ScenarioRunner != nil &&
				s.services.ScenarioRunner.CanRunTestCase(testCase) {
				fmt.Printf("UI test case %s — execution path: registry runner\n", testCase.ID)
				runnerResult, rerr := s.services.ScenarioRunner.ExecuteTestCase(runCtx, testCase, "", onStepComplete)
				if runnerResult != nil {
					result = &services.TestCaseResult{
						Status:      runnerResult.Status,
						PassedSteps: runnerResult.PassedSteps,
						FailedSteps: runnerResult.FailedSteps,
						DurationMs:  runnerResult.DurationMs,
						StepResults: runnerResult.StepResults,
						SessionID:   runnerResult.SessionID,
						StreamURL:   runnerResult.StreamURL,
					}
				}
				err = rerr
			} else {
				result, err = s.services.Browserbase.ExecuteTestCase(runCtx, testCase, browserType, onStepComplete)
			}
			if err != nil {
				fmt.Printf("Test case execution failed: %v\n", err)
				failedSteps = totalSteps
				status = "failed"
				runErrMsg = err.Error()
			} else if result != nil {
				passedSteps = result.PassedSteps
				failedSteps = result.FailedSteps
				durationMs = result.DurationMs
				status = result.Status
				sessionID = result.SessionID
				streamURL = result.StreamURL
			}
		} else {
			// Mock execution - simulate passing all steps
			passedSteps = totalSteps
			failedSteps = 0
			durationMs = int64(totalSteps * 100) // Simulate 100ms per step
			status = "passed"
		}

		// Update final test run status
		completedTime := time.Now()
		testRun.Status = status
		testRun.CompletedAt = &completedTime
		testRun.DurationMs = int(durationMs)
		testRun.SessionID = sessionID
		testRun.SessionReplay = streamURL
		if runErrMsg != "" {
			testRun.ErrorMessage = runErrMsg
		}
		if err := s.services.DB.UpdateTestRun(testRunID, testRun); err != nil {
			fmt.Printf("Failed to update final test run status: %v\n", err)
		}

		// Publish terminal SSE event so the frontend knows the run is done.
		terminalEvt := "run_complete"
		if status == "failed" {
			terminalEvt = "run_failed"
		} else if status == "cancelled" {
			terminalEvt = "run_cancelled"
		}
		s.sseHub.Publish(SSEEvent{
			Type:  terminalEvt,
			RunID: testRunID,
			Data: map[string]interface{}{
				"status":       status,
				"passed_steps": passedSteps,
				"failed_steps": failedSteps,
				"duration_ms":  durationMs,
			},
		})

		// Update test case status
		testCase.Status = status
		if err := s.services.DB.UpdateTestCase(input.ID, testCase); err != nil {
			fmt.Printf("Failed to update test case status: %v\n", err)
		}
		fmt.Printf("ExecuteTestCase completed: status=%s, passed=%d, failed=%d\n", status, passedSteps, failedSteps)
	}()

	// Return immediately — the goroutine above handles execution and SSE publishing.
	output := &ExecuteTestCaseOutput{}
	output.Body.Status = "running"
	output.Body.TestRunID = testRunID
	output.Body.TestCaseID = testCase.ID
	output.Body.TestCaseName = testCase.Name
	return output, nil
}

// === Replay Test Steps Handler ===

type ReplayTestStepsInput struct {
	ID   string `path:"id" doc:"Test case ID"`
	Body struct {
		FromStep    int    `json:"from_step" doc:"Start step index (0-based, inclusive)"`
		ToStep      int    `json:"to_step" doc:"End step index (0-based, inclusive). -1 means last step."`
		BrowserType string `json:"browser_type,omitempty" doc:"Browser type: local, cloud, headless"`
		SessionID   string `json:"session_id,omitempty" doc:"Existing session ID to reuse (for step-by-step replay)"`
		KeepSession bool   `json:"keep_session,omitempty" doc:"If true, keep the browser session open after execution"`
	}
}

type ReplayTestStepsOutput struct {
	Body struct {
		Status      string                           `json:"status"`
		TotalSteps  int                              `json:"total_steps"`
		PassedSteps int                              `json:"passed_steps"`
		FailedSteps int                              `json:"failed_steps"`
		DurationMs  int64                            `json:"duration_ms"`
		Steps       []map[string]interface{}         `json:"steps"`
		SessionID   string                           `json:"session_id,omitempty"`
		Validation  *models.VariableValidationResult `json:"validation,omitempty"`
	}
}

func (s *Server) ReplayTestSteps(ctx context.Context, input *ReplayTestStepsInput) (*ReplayTestStepsOutput, error) {
	fmt.Printf("ReplayTestSteps called: test_case_id=%s, from=%d, to=%d\n", input.ID, input.Body.FromStep, input.Body.ToStep)
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}

	testCase, err := s.services.DB.GetTestCase(input.ID)
	if err != nil {
		return nil, fmt.Errorf("test case not found: %w", err)
	}

	if len(testCase.Steps) == 0 {
		return nil, fmt.Errorf("test case has no steps")
	}

	fromStep := input.Body.FromStep
	toStep := input.Body.ToStep
	if toStep < 0 || toStep >= len(testCase.Steps) {
		toStep = len(testCase.Steps) - 1
	}
	if fromStep < 0 {
		fromStep = 0
	}
	if fromStep > toStep {
		return nil, fmt.Errorf("from_step (%d) cannot be greater than to_step (%d)", fromStep, toStep)
	}

	// Extract the subset of steps to replay
	stepsToReplay := testCase.Steps[fromStep : toStep+1]

	// Resolve relative URLs in navigate steps using the project's base_url
	var projectID string
	if suite, err := s.services.DB.GetTestSuite(testCase.SuiteID); err == nil {
		projectID = suite.ProjectID
		if project, err := s.services.DB.GetTestProject(suite.ProjectID); err == nil && project.BaseURL != "" {
			for i := range stepsToReplay {
				if (stepsToReplay[i].Type == "navigate" || stepsToReplay[i].Action == "navigate") && stepsToReplay[i].URL != "" && strings.HasPrefix(stepsToReplay[i].URL, "/") {
					stepsToReplay[i].URL = strings.TrimRight(project.BaseURL, "/") + stepsToReplay[i].URL
				}
			}
		}
	}

	// Auto-login for login-gated projects (Issue 2a) — the browser replay logs
	// in once when it creates the session (no-op for API tests / no auth_config).
	ctx = s.withProjectAuth(ctx, projectID)

	// For API test cases, check the FULL test case (not just the subset)
	// so that individual assert_api steps are correctly routed to the API runner.
	// Also, include all preceding steps from step 0 so assertions have response context.
	isAPI := services.IsAPITestCase(testCase) || testCase.TestType == "api"

	if isAPI && fromStep > 0 {
		// Include preceding steps for response context chaining
		fmt.Printf("API replay: expanding from_step %d→0 for context (target step %d)\n", fromStep, toStep)
		stepsToReplay = testCase.Steps[0 : toStep+1]
	}

	// Resolve template variables for API steps
	var varsMap map[string]string
	if isAPI && projectID != "" {
		varsMap, _ = s.services.DB.GetVariablesMap(projectID, "")
		if len(varsMap) > 0 {
			for i := range stepsToReplay {
				stepsToReplay[i], _ = services.ResolveStepVariables(&stepsToReplay[i], varsMap)
			}
		}
	}

	// Pre-run validation: block execution if required variables are missing
	if isAPI {
		validation := services.ValidateTestCaseVariables(testCase, varsMap)
		if !validation.Valid {
			output := &ReplayTestStepsOutput{}
			output.Body.Status = "blocked"
			output.Body.TotalSteps = toStep - fromStep + 1
			output.Body.Validation = &validation
			return output, nil
		}
	}

	// Create a temporary test case with just the subset of steps
	replayCase := &models.TestCase{
		ID:          testCase.ID,
		SuiteID:     testCase.SuiteID,
		Name:        testCase.Name + " (Replay)",
		Description: testCase.Description,
		TestType:    testCase.TestType,
		Steps:       stepsToReplay,
	}

	output := &ReplayTestStepsOutput{}
	var stepResults []map[string]interface{}

	// Route to API runner if this is an API test case
	if isAPI {
		onStepComplete := func(stepResult map[string]interface{}) {
			stepResults = append(stepResults, stepResult)
		}
		result, execErr := s.services.APIRunner.ExecuteTestCase(ctx, replayCase, onStepComplete)
		if execErr != nil {
			output.Body.Status = "failed"
			output.Body.FailedSteps = len(stepsToReplay)
		} else if result != nil {
			output.Body.Status = result.Status
			output.Body.PassedSteps = result.PassedSteps
			output.Body.FailedSteps = result.FailedSteps
			output.Body.DurationMs = result.DurationMs
		}
	} else if s.services.Browserbase != nil {
		browserType := input.Body.BrowserType
		if browserType == "" {
			browserType = "local"
		}

		// Step-by-step session reuse: if session_id provided, reuse existing session
		if input.Body.SessionID != "" || input.Body.KeepSession {
			result, execErr := s.services.Browserbase.ExecuteStepsOnSession(
				ctx, stepsToReplay, browserType,
				input.Body.SessionID, input.Body.KeepSession,
				func(stepResult map[string]interface{}) {
					stepResults = append(stepResults, stepResult)
				},
			)
			if execErr != nil {
				output.Body.Status = "failed"
				output.Body.FailedSteps = len(stepsToReplay)
			} else if result != nil {
				output.Body.Status = result.Status
				output.Body.PassedSteps = result.PassedSteps
				output.Body.FailedSteps = result.FailedSteps
				output.Body.DurationMs = result.DurationMs
				output.Body.SessionID = result.SessionID
			}
		} else {
			onStepComplete := func(stepResult map[string]interface{}) {
				stepResults = append(stepResults, stepResult)
			}

			result, execErr := s.services.Browserbase.ExecuteTestCase(ctx, replayCase, browserType, onStepComplete)
			if execErr != nil {
				output.Body.Status = "failed"
				output.Body.FailedSteps = len(stepsToReplay)
			} else if result != nil {
				output.Body.Status = result.Status
				output.Body.PassedSteps = result.PassedSteps
				output.Body.FailedSteps = result.FailedSteps
				output.Body.DurationMs = result.DurationMs
			}
		}
	} else {
		output.Body.Status = "passed"
		output.Body.PassedSteps = len(stepsToReplay)
	}

	output.Body.TotalSteps = toStep - fromStep + 1

	// If we expanded the step range for API context, filter to only return the requested steps
	if isAPI && fromStep > 0 && len(stepResults) > 0 {
		// stepResults has entries for steps 0..toStep; we only want fromStep..toStep
		var filtered []map[string]interface{}
		for _, sr := range stepResults {
			if sn, ok := sr["step_number"].(int); ok && sn >= fromStep+1 && sn <= toStep+1 {
				filtered = append(filtered, sr)
			}
		}
		output.Body.Steps = filtered
		// Recount pass/fail for the target steps only
		passed, failed := 0, 0
		for _, sr := range filtered {
			if s, _ := sr["status"].(string); s == "passed" {
				passed++
			} else if s == "failed" {
				failed++
			}
		}
		output.Body.PassedSteps = passed
		output.Body.FailedSteps = failed
		if failed > 0 {
			output.Body.Status = "failed"
		} else if passed > 0 {
			output.Body.Status = "passed"
		}
	} else {
		output.Body.Steps = stepResults
	}

	fmt.Printf("ReplayTestSteps completed: status=%s, steps=%d, session_id=%s\n", output.Body.Status, output.Body.TotalSteps, output.Body.SessionID)
	return output, nil
}

// === Test Run Handlers ===

type ListTestRunsInput struct {
	SuiteID   string `query:"suite_id" doc:"Suite ID to filter runs"`
	ProjectID string `query:"project_id" doc:"Project ID to filter runs"`
	Page      int    `query:"page" default:"1" doc:"Page number (default 1)"`
	Limit     int    `query:"limit" default:"5" doc:"Items per page (default 5)"`
}

type ListTestRunsOutput struct {
	Body []models.TestRun
}

func (s *Server) ListTestRuns(ctx context.Context, input *ListTestRunsInput) (*ListTestRunsOutput, error) {
	fmt.Printf("ListTestRuns called: suite_id=%s, project_id=%s\n", input.SuiteID, input.ProjectID)
	if s.services.DB == nil {
		fmt.Println("ERROR: database not configured")
		return nil, fmt.Errorf("database not configured")
	}

	var runs []models.TestRun
	var err error

	// Default pagination
	page := input.Page
	if page < 1 {
		page = 1
	}
	limit := input.Limit
	if limit < 1 {
		limit = 5
	}

	if input.ProjectID != "" {
		runs, err = s.services.DB.ListTestRunsByProject(input.ProjectID, page, limit)
	} else if input.SuiteID != "" {
		runs, err = s.services.DB.ListTestRuns(input.SuiteID, page, limit)
	} else {
		runs, err = s.services.DB.ListAllTestRuns(page, limit)
	}
	if err != nil {
		fmt.Printf("ERROR ListTestRuns: %v\n", err)
		return nil, err
	}

	fmt.Printf("ListTestRuns returning %d runs\n", len(runs))

	// Enrich runs with suite and test case names
	suiteNameCache := map[string]string{}
	caseNameCache := map[string]string{}
	for i := range runs {
		if runs[i].SuiteID != "" {
			if name, ok := suiteNameCache[runs[i].SuiteID]; ok {
				runs[i].TestSuiteName = name
			} else if suite, err := s.services.DB.GetTestSuite(runs[i].SuiteID); err == nil && suite != nil {
				suiteNameCache[runs[i].SuiteID] = suite.Name
				runs[i].TestSuiteName = suite.Name
			}
		}
		// Extract test case ID and name from results JSON
		if runs[i].Results != nil {
			if goal, ok := runs[i].Results["goal"].(string); ok && goal != "" {
				runs[i].TestCaseName = goal
			}
			if tcID, ok := runs[i].Results["test_case_id"].(string); ok && tcID != "" {
				runs[i].TestCaseID = tcID
				if name, ok := caseNameCache[tcID]; ok {
					runs[i].TestCaseName = name
				} else if tc, err := s.services.DB.GetTestCase(tcID); err == nil && tc != nil {
					caseNameCache[tcID] = tc.Name
					runs[i].TestCaseName = tc.Name
				}
			}
		}
		// For repo_mode runs keep lightweight stats AND the per-action steps.
		// Workspace/Playwright steps carry no screenshots (just title/status/
		// description), so they're small enough to ship in the list — this is
		// what drives the Recent Test Runs step table. Native runs are cleared
		// entirely (their steps embed multi-MB base64 screenshots).
		if runs[i].ExecutionMode == "repo_mode" && runs[i].Results != nil {
			light := map[string]interface{}{}
			for _, k := range []string{"passed_tests", "failed_tests", "run_id", "build_tool", "target_class", "exit_code", "steps", "total_steps"} {
				if v, ok := runs[i].Results[k]; ok {
					light[k] = v
				}
			}
			if len(light) > 0 {
				runs[i].Results = light
			} else {
				runs[i].Results = nil
			}
		} else {
			runs[i].Results = nil
		}
	}

	// Auto-fix any stale "running" runs that have no active goroutine
	for i := range runs {
		if runs[i].Status == "running" {
			s.runMu.Lock()
			_, isActive := s.runningTests[runs[i].ID]
			s.runMu.Unlock()

			// Also check the workspace run registry by DB run ID — workspace runs use a
			// separate internal ID (wrun-...) so we match by the DB UUID stored on the handle.
			if !isActive {
				isActive = s.runRegistry.hasDBRunID(runs[i].ID)
			}

			if !isActive {
				fmt.Printf("🔧 Detected stale running test run %s in list — auto-fixing to cancelled.\n", runs[i].ID)
				now := time.Now()
				fixUpdate := &models.TestRun{
					Status:       "cancelled",
					ErrorMessage: "Execution completed but final status update failed — auto-recovered",
					CompletedAt:  &now,
				}
				if err := s.services.DB.UpdateTestRun(runs[i].ID, fixUpdate); err != nil {
					fmt.Printf("⚠️  Failed to auto-fix stale test run %s: %v\n", runs[i].ID, err)
				} else {
					runs[i].Status = "cancelled"
					runs[i].ErrorMessage = fixUpdate.ErrorMessage
					runs[i].CompletedAt = &now
				}
			}
		}
	}

	return &ListTestRunsOutput{Body: runs}, nil
}

type GetTestRunInput struct {
	ID string `path:"id" doc:"Test run ID"`
}

type GetTestRunOutput struct {
	Body models.TestRun
}

func (s *Server) GetTestRun(ctx context.Context, input *GetTestRunInput) (*GetTestRunOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}

	run, err := s.services.DB.GetTestRun(input.ID)
	if err != nil {
		return nil, err
	}

	// Stale run detection: if status is "running" but no goroutine is tracking it,
	// the run is orphaned (e.g. final DB update failed). Auto-fix it to "cancelled".
	if run.Status == "running" {
		s.runMu.Lock()
		_, isActive := s.runningTests[run.ID]
		s.runMu.Unlock()

		// Also check the workspace run registry by DB run ID.
		if !isActive {
			isActive = s.runRegistry.hasDBRunID(run.ID)
		}

		if !isActive {
			// No goroutine is running for this test — it's stale
			fmt.Printf("🔧 Detected stale running test run %s — no active goroutine. Auto-fixing to cancelled.\n", run.ID)
			now := time.Now()
			fixUpdate := &models.TestRun{
				Status:       "cancelled",
				ErrorMessage: "Execution completed but final status update failed — auto-recovered",
				CompletedAt:  &now,
			}
			if err := s.services.DB.UpdateTestRun(run.ID, fixUpdate); err != nil {
				fmt.Printf("⚠️  Failed to auto-fix stale test run %s: %v\n", run.ID, err)
			} else {
				run.Status = "cancelled"
				run.ErrorMessage = fixUpdate.ErrorMessage
				run.CompletedAt = &now
			}
		}
	}

	return &GetTestRunOutput{Body: *run}, nil
}

type TriggerTestRunInput struct {
	Body struct {
		SuiteID     string `json:"suite_id" required:"true"`
		Environment string `json:"environment,omitempty"`
	}
}

type TriggerTestRunOutput struct {
	Body models.TestRun
}

func (s *Server) TriggerTestRun(ctx context.Context, input *TriggerTestRunInput) (*TriggerTestRunOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}

	env := input.Body.Environment
	if env == "" {
		env = "test"
	}

	run := &models.TestRun{
		SuiteID:     input.Body.SuiteID,
		Status:      "pending",
		Environment: env,
	}

	if err := s.services.DB.CreateTestRun(run); err != nil {
		return nil, err
	}

	return &TriggerTestRunOutput{Body: *run}, nil
}

// === Import Playwright Script ===

type ImportPlaywrightInput struct {
	Body struct {
		ProjectID string `json:"project_id" required:"true" doc:"Project ID to import into"`
		Filename  string `json:"filename,omitempty" doc:"Original filename"`
		Content   string `json:"content" required:"true" doc:"Playwright script content"`
	}
}

type ImportPlaywrightOutput struct {
	Body struct {
		Suites    []models.TestSuite `json:"suites"`
		TestCases int                `json:"test_cases"`
		Steps     int                `json:"steps"`
	}
}

func (s *Server) ImportPlaywrightScript(ctx context.Context, input *ImportPlaywrightInput) (*ImportPlaywrightOutput, error) {
	fmt.Printf("ImportPlaywrightScript called: project_id=%s, filename=%s, content_len=%d\n",
		input.Body.ProjectID, input.Body.Filename, len(input.Body.Content))

	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}

	filename := input.Body.Filename
	if filename == "" {
		filename = "imported.spec.ts"
	}

	parsedSuites, err := parser.ParsePlaywrightScript(input.Body.Content, filename)
	if err != nil {
		fmt.Printf("ERROR parsing script: %v\n", err)
		return nil, fmt.Errorf("failed to parse Playwright script: %w", err)
	}

	var createdSuites []models.TestSuite
	totalCases := 0
	totalSteps := 0

	for _, ps := range parsedSuites {
		suite := &models.TestSuite{
			ProjectID:   input.Body.ProjectID,
			Name:        ps.Name,
			Description: fmt.Sprintf("Imported from %s", filename),
			Status:      "active",
		}
		if err := s.services.DB.CreateTestSuite(suite); err != nil {
			fmt.Printf("ERROR creating suite %s: %v\n", ps.Name, err)
			return nil, fmt.Errorf("failed to create suite %s: %w", ps.Name, err)
		}

		for _, pt := range ps.TestCases {
			tc := &models.TestCase{
				SuiteID:     suite.ID,
				Name:        pt.Name,
				Description: pt.Description,
				Steps:       pt.Steps,
				Status:      "draft",
				Priority:    pt.Priority,
			}
			if err := s.services.DB.CreateTestCase(tc); err != nil {
				fmt.Printf("ERROR creating test case %s: %v\n", pt.Name, err)
				continue
			}
			totalCases++
			totalSteps += len(pt.Steps)
		}

		suite.TestCount = len(ps.TestCases)
		createdSuites = append(createdSuites, *suite)
	}

	fmt.Printf("Import complete: %d suites, %d cases, %d steps\n", len(createdSuites), totalCases, totalSteps)

	result := &ImportPlaywrightOutput{}
	result.Body.Suites = createdSuites
	result.Body.TestCases = totalCases
	result.Body.Steps = totalSteps
	return result, nil
}

// === Import from GitHub Repository ===

type ImportFromGitHubInput struct {
	Body struct {
		RepoURL     string `json:"repo_url" required:"true" doc:"GitHub repository URL"`
		ProjectName string `json:"project_name,omitempty" doc:"Custom project name (defaults to repo name)"`
		BaseURL     string `json:"base_url,omitempty" doc:"Override base URL for testing"`
		Framework   string `json:"framework,omitempty" doc:"Test framework hint (playwright, selenium); auto-detected if omitted"`
	}
}

type ImportFromGitHubOutput struct {
	Body struct {
		Project              models.TestProject              `json:"project"`
		Suites               int                             `json:"suites"`
		TestCases            int                             `json:"test_cases"`
		Components           int                             `json:"components"`
		APITests             int                             `json:"api_tests"`
		Steps                int                             `json:"steps"`
		Files                int                             `json:"files"`
		Skipped              int                             `json:"skipped"`
		Language             string                          `json:"language"`
		ConfigFound          bool                            `json:"config_found"`
		SuiteDetails         []ImportedSuiteInfo             `json:"suite_details"`
		TagSummary           map[string]int                  `json:"tag_summary"`
		DetectedVariables    []models.VariableDetection      `json:"detected_variables,omitempty"`
		ClassifiedVariables  *models.ClassifiedVariables     `json:"classified_variables,omitempty"`
		DetectedTestData     *models.TestDataDetectionResult `json:"detected_test_data,omitempty"`
		ExecutionPlan        *importer.ExecutionPlan         `json:"execution_plan,omitempty"`
		DependencyEdges      map[string][]string             `json:"dependency_edges,omitempty"`
		Replayability        *models.ReplayabilityStatus     `json:"replayability,omitempty"`
		Validation           *importer.ImportValidation      `json:"validation,omitempty"`
		Trace                *importer.PipelineTrace         `json:"trace,omitempty"`
		ProjectConfidence    int                             `json:"project_confidence"`
		ProjectState         importer.ImportState            `json:"project_state"`
		PipelineVersion      string                          `json:"pipeline_version"`
		AuthFlows            *importer.AuthFlowResult        `json:"auth_flows,omitempty"`
		RunReadiness         *importer.RunReadiness          `json:"run_readiness,omitempty"`
		OverallStatus        string                          `json:"overall_status,omitempty"`
		DetectedBaseURL      string                          `json:"detected_base_url,omitempty"`
		BaseURLAutoDetected  bool                            `json:"base_url_auto_detected,omitempty"`
		PartialImportDetails *importer.PartialImportDetails  `json:"partial_import_details,omitempty"`
		ReplayabilitySummary string                          `json:"replayability_summary,omitempty"`
		TestsRequireReview   int                             `json:"tests_require_review,omitempty"`
		Framework            string                          `json:"framework,omitempty"`
		FallbackRuntimeCmd   string                          `json:"fallback_runtime_cmd,omitempty"`
		Warnings             []string                        `json:"warnings,omitempty"`
		Errors               []string                        `json:"errors,omitempty"`
	}
}

// ImportedSuiteInfo carries per-suite detail for the import result.
type ImportedSuiteInfo struct {
	Name        string               `json:"name"`
	SourceFile  string               `json:"source_file"`
	TestCount   int                  `json:"test_count"`
	StepCount   int                  `json:"step_count"`
	SuiteHealth importer.SuiteHealth `json:"suite_health,omitempty"`
	Tests       []ImportedTestInfo   `json:"tests"`
}

// ImportedTestInfo carries per-test detail for the import result.
type ImportedTestInfo struct {
	Name                  string                          `json:"name"`
	TestType              string                          `json:"test_type"`
	Tags                  []string                        `json:"tags"`
	StepCount             int                             `json:"step_count"`
	SourceFile            string                          `json:"source_file"`
	SourceLine            int                             `json:"source_line"`
	Priority              string                          `json:"priority"`
	Confidence            int                             `json:"confidence,omitempty"`
	UnresolvedHelpers     []string                        `json:"unresolved_helpers,omitempty"`
	ImportStatus          string                          `json:"import_status,omitempty"`
	ImportState           importer.ImportState            `json:"import_state"`
	EmptyReason           importer.EmptyTestReason        `json:"empty_reason,omitempty"`
	UnresolvedDeps        []importer.UnresolvedDependency `json:"unresolved_deps,omitempty"`
	ConfidenceExplanation *importer.ConfidenceExplanation `json:"confidence_explanation,omitempty"`
	Classification        importer.TestClassification     `json:"classification,omitempty"`
	UnsupportedPatterns   []string                        `json:"unsupported_patterns,omitempty"`
	RouteDetails          []importer.RouteDetail          `json:"route_details,omitempty"`
}

func (s *Server) ImportFromGitHub(ctx context.Context, input *ImportFromGitHubInput) (*ImportFromGitHubOutput, error) {
	fmt.Printf("ImportFromGitHub called: repo_url=%s\n", input.Body.RepoURL)

	// Hard stop import requests after 5 minutes.
	// The agent bridge pass makes parallel AI calls (up to 5 concurrent) so even
	// large repos with many unresolved helpers complete well within this window.
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}

	// 1. Parse and validate the GitHub URL
	owner, repoName, cloneURL, err := github.ParseRepoURL(input.Body.RepoURL)
	if err != nil {
		return nil, fmt.Errorf("invalid GitHub URL: %w", err)
	}
	fmt.Printf("Parsed repo: owner=%s, repo=%s, cloneURL=%s\n", owner, repoName, cloneURL)

	// 2. Clone the repository (shallow clone) into a temp dir
	repoDir, err := github.CloneRepo(reqCtx, cloneURL)
	if err != nil {
		if reqCtx.Err() == context.DeadlineExceeded {
			return nil, fmt.Errorf("request timed out")
		}
		return nil, fmt.Errorf("failed to clone repository: %w", err)
	}
	// Deferred cleanup: only fires if workspace persistence below did NOT move the dir.
	workspacePersisted := false
	defer func() {
		if !workspacePersisted {
			os.RemoveAll(repoDir)
		}
	}()
	fmt.Printf("Cloned repo to: %s\n", repoDir)

	// Capture git metadata from the shallow clone (best-effort; empty strings on failure)
	cloneBranch := gitOutput(repoDir, "rev-parse", "--abbrev-ref", "HEAD")
	cloneCommit := gitOutput(repoDir, "rev-parse", "HEAD")

	// 3. Run the 8-stage import pipeline
	pipelineResult, err := importer.RunImportPipeline(reqCtx, &importer.ImportConfig{
		RepoDir:         repoDir,
		Owner:           owner,
		RepoName:        repoName,
		RepoURL:         input.Body.RepoURL,
		BaseURLOverride: input.Body.BaseURL,
		ProjectName:     input.Body.ProjectName,
		FrameworkHint:   input.Body.Framework,
		AIAPIKey:        s.config.AI.OpenAI.APIKey,
		AIModel:         s.config.AI.OpenAI.Model,
	})
	if err != nil {
		if reqCtx.Err() == context.DeadlineExceeded || strings.Contains(strings.ToLower(err.Error()), "context deadline exceeded") {
			return nil, fmt.Errorf("request timed out")
		}
		return nil, fmt.Errorf("import pipeline failed: %w", err)
	}

	// 4. Determine project settings
	projectName := input.Body.ProjectName
	if projectName == "" {
		projectName = repoName
	}
	baseURL := pipelineResult.FileIndex.BaseURL

	// 5. Create the project
	project := &models.TestProject{
		Name:          projectName,
		Description:   fmt.Sprintf("Imported from GitHub: %s/%s", owner, repoName),
		BaseURL:       baseURL,
		Framework:     pipelineResult.FileIndex.Framework,
		Language:      pipelineResult.FileIndex.Language,
		Status:        "active",
		RepositoryURL: input.Body.RepoURL,
	}
	if err := s.services.DB.CreateTestProject(project); err != nil {
		return nil, fmt.Errorf("failed to create project: %w", err)
	}
	fmt.Printf("Created project: id=%s, name=%s\n", project.ID, project.Name)

	// 5a. Persist the cloned repo as a permanent workspace for this project.
	// Remove any previous workspace dir, then rename (fast, same-device) or copy.
	workDir := filepath.Join(s.workspaceRoot, project.ID)
	_ = os.RemoveAll(workDir)
	if renErr := os.Rename(repoDir, workDir); renErr != nil {
		// Rename failed (likely cross-device): fall back to a recursive copy.
		if cpErr := copyDir(repoDir, workDir); cpErr != nil {
			fmt.Printf("Warning: could not persist workspace for project %s: %v\n", project.ID, cpErr)
		} else {
			workspacePersisted = true
			os.RemoveAll(repoDir) // remove original temp after successful copy
		}
	} else {
		workspacePersisted = true
	}
	if workspacePersisted && s.services.DB != nil {
		ws := &models.Workspace{
			ProjectID: project.ID,
			RepoURL:   input.Body.RepoURL,
			Branch:    cloneBranch,
			CommitSHA: cloneCommit,
			Status:    models.WorkspaceStatusReady,
			Origin:    models.WorkspaceOriginImported,
		}
		if wsErr := s.services.DB.UpsertWorkspace(ws); wsErr != nil {
			fmt.Printf("Warning: failed to save workspace record for project %s: %v\n", project.ID, wsErr)
		}
	}

	// Async tooling detection — non-blocking; Resolve() handles missing manifest at run time.
	if workspacePersisted {
		go func() {
			dm, err := tooling.Detect(workDir, project.ID, pipelineResult.FileIndex.Framework)
			if err != nil {
				fmt.Printf("[tooling] detection failed for project %s: %v\n", project.ID, err)
				return
			}
			if err := tooling.WriteDetectionManifest(workDir, dm); err != nil {
				fmt.Printf("[tooling] could not write detection manifest for project %s: %v\n", project.ID, err)
			}
		}()
	}

	// 6. Persist suites and test cases from pipeline workflows
	var dbErrors []string
	for _, wf := range pipelineResult.Workflows {
		suite := &models.TestSuite{
			ProjectID:   project.ID,
			Name:        wf.SuiteName,
			Description: fmt.Sprintf("Imported from %s/%s", owner, repoName),
			Status:      "active",
		}
		if err := s.services.DB.CreateTestSuite(suite); err != nil {
			dbErrors = append(dbErrors, fmt.Sprintf("failed to create suite %s: %v", wf.SuiteName, err))
			continue
		}

		for _, tw := range wf.Tests {
			// Rewrite repo_dir in framework_runtime_required step metadata from
			// the temp clone path to the persistent workspace path, so that
			// PlaywrightCLIRunner can find the repo at execution time.
			steps := tw.Steps
			if workspacePersisted {
				for i, step := range steps {
					if step.Type == "framework_runtime_required" {
						if rd, ok := step.Metadata["repo_dir"].(string); ok && rd != "" && rd != workDir {
							if steps[i].Metadata == nil {
								steps[i].Metadata = make(map[string]interface{})
							}
							steps[i].Metadata["repo_dir"] = workDir
						}
					}
				}
			}
			tc := &models.TestCase{
				SuiteID:     suite.ID,
				Name:        tw.Name,
				Description: fmt.Sprintf("Imported from %s: %s", pipelineResult.Framework, tw.Name),
				Steps:       steps,
				Status:      "draft",
				Priority:    tw.Priority,
				Tags:        tw.Tags,
				TestType:    tw.TestType,
				SourceFile:  tw.SourceFile,
				SourceLine:  tw.SourceLine,
			}
			if err := s.services.DB.CreateTestCase(tc); err != nil {
				dbErrors = append(dbErrors, fmt.Sprintf("failed to create test %s: %v", tw.Name, err))
			}
		}
	}

	// 7. Auto-create variable records from classified data
	allDetected := importer.FlattenVariables(pipelineResult.ClassifiedData)
	for _, d := range allDetected {
		v := &models.Variable{
			ProjectID: project.ID,
			Name:      d.Name,
			VarType:   d.VarType,
			Required:  d.Required,
			Source:    "import",
		}
		if d.Default != "" {
			v.Value = d.Default
			v.Source = "github"
		}
		if err := s.services.DB.UpsertVariable(v); err != nil {
			dbErrors = append(dbErrors, fmt.Sprintf("failed to create variable %s: %v", d.Name, err))
		}
	}

	if len(allDetected) > 0 {
		fmt.Printf("Classified %d variables (%d secrets, %d runtime, %d derived headers, %d test data)\n",
			len(allDetected), len(pipelineResult.ClassifiedData.Secrets),
			len(pipelineResult.ClassifiedData.RuntimeVariables),
			len(pipelineResult.ClassifiedData.DerivedHeaders),
			len(pipelineResult.ClassifiedData.TestData))
	}

	// 8. Compute replayability status
	var replaySuiteRefs []models.ReplayabilitySuiteRef
	for _, wf := range pipelineResult.Workflows {
		suiteRef := models.ReplayabilitySuiteRef{SuiteName: wf.SuiteName}
		for _, tw := range wf.Tests {
			// Collect template vars used by this test
			usedVars := make(map[string]bool)
			for _, step := range tw.Steps {
				for _, m := range templateVarRe.FindAllStringSubmatch(step.URL+step.Value+step.Target, -1) {
					usedVars[m[1]] = true
				}
			}
			var usedVarList []string
			for v := range usedVars {
				usedVarList = append(usedVarList, v)
			}
			hasNetworkSteps := false
			for _, step := range tw.Steps {
				if step.Type == "network_route" {
					hasNetworkSteps = true
					break
				}
			}
			suiteRef.Tests = append(suiteRef.Tests, models.ReplayabilityTestRef{
				Name:      tw.Name,
				StepCount: len(tw.Steps),
				UsedVars:  usedVarList,
				HasUnresolved: len(tw.UnresolvedDeps) > 0 || len(tw.UnresolvedHelpers) > 0 ||
					tw.ImportState == importer.StatePartialImport || tw.ImportState == importer.StateSourceLinkedOnly || tw.ImportState == importer.StateNeedsConfig,
				HasNetworkSteps: hasNetworkSteps,
				Classification:  string(tw.Classification),
			})
		}
		replaySuiteRefs = append(replaySuiteRefs, suiteRef)
	}
	unresolvedCount := 0
	if pipelineResult.ClassifiedData != nil {
		unresolvedCount = len(pipelineResult.ClassifiedData.Unresolved)
	}
	replayability := services.AnalyzeReplayability(replaySuiteRefs, allDetected, unresolvedCount)

	// 9. Build response using pipeline results
	var suiteDetails []ImportedSuiteInfo
	for _, sd := range pipelineResult.SuiteDetails {
		info := ImportedSuiteInfo{
			Name:        sd.Name,
			SourceFile:  sd.SourceFile,
			TestCount:   sd.TestCount,
			StepCount:   sd.StepCount,
			SuiteHealth: sd.SuiteHealth,
		}
		for _, td := range sd.Tests {
			info.Tests = append(info.Tests, ImportedTestInfo{
				Name:                  td.Name,
				TestType:              td.TestType,
				Tags:                  td.Tags,
				StepCount:             td.StepCount,
				SourceFile:            td.SourceFile,
				SourceLine:            td.SourceLine,
				Priority:              td.Priority,
				Confidence:            td.Confidence,
				UnresolvedHelpers:     td.UnresolvedHelpers,
				ImportStatus:          td.ImportStatus,
				ImportState:           td.ImportState,
				EmptyReason:           td.EmptyReason,
				UnresolvedDeps:        td.UnresolvedDeps,
				ConfidenceExplanation: td.ConfidenceExplanation,
				Classification:        td.Classification,
				UnsupportedPatterns:   td.UnsupportedPatterns,
				RouteDetails:          td.RouteDetails,
			})
		}
		suiteDetails = append(suiteDetails, info)
	}

	result := &ImportFromGitHubOutput{}
	result.Body.Project = *project
	result.Body.Suites = pipelineResult.Stats.Suites
	result.Body.TestCases = pipelineResult.Stats.TestCases
	result.Body.Components = 0
	result.Body.APITests = pipelineResult.Stats.APITests
	result.Body.Steps = pipelineResult.Stats.Steps
	result.Body.Files = pipelineResult.Stats.Files
	result.Body.Skipped = pipelineResult.Stats.Files - pipelineResult.Stats.Suites
	result.Body.Language = pipelineResult.FileIndex.Language
	result.Body.ConfigFound = pipelineResult.FileIndex.ConfigFound
	result.Body.SuiteDetails = suiteDetails
	result.Body.TagSummary = pipelineResult.TagSummary
	result.Body.DetectedVariables = allDetected
	result.Body.ClassifiedVariables = pipelineResult.ClassifiedData
	result.Body.DetectedTestData = pipelineResult.DetectedTestData
	result.Body.ExecutionPlan = pipelineResult.ExecutionPlan
	result.Body.DependencyEdges = pipelineResult.DependencyGraph.Edges
	result.Body.Warnings = pipelineResult.Warnings
	result.Body.Errors = append(pipelineResult.Errors, dbErrors...)
	result.Body.Replayability = replayability
	result.Body.Validation = pipelineResult.Validation
	result.Body.Trace = pipelineResult.Trace
	result.Body.ProjectConfidence = pipelineResult.ProjectConfidence
	result.Body.ProjectState = pipelineResult.ProjectState
	result.Body.PipelineVersion = importer.PipelineVersion
	result.Body.AuthFlows = pipelineResult.AuthFlows
	result.Body.RunReadiness = pipelineResult.RunReadiness
	result.Body.OverallStatus = pipelineResult.OverallStatus
	result.Body.DetectedBaseURL = pipelineResult.DetectedBaseURL
	result.Body.BaseURLAutoDetected = pipelineResult.BaseURLAutoDetected
	result.Body.PartialImportDetails = pipelineResult.PartialDetails
	result.Body.Framework = pipelineResult.Framework
	result.Body.FallbackRuntimeCmd = pipelineResult.FallbackRuntimeCmd
	if pipelineResult.RunReadiness != nil {
		result.Body.ReplayabilitySummary = pipelineResult.RunReadiness.ReplayabilityLabel
		result.Body.TestsRequireReview = pipelineResult.RunReadiness.TestsRequireReview
	}
	return result, nil
}

// DeleteProjectTestRunsInput for clearing project test history
type DeleteProjectTestRunsInput struct {
	ID string `path:"id" doc:"Project ID"`
}

// HandleDeleteProjectTestRuns handles DELETE /api/v1/test-projects/{id}/runs
func (s *Server) HandleDeleteProjectTestRuns(ctx context.Context, input *DeleteProjectTestRunsInput) (*struct{}, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database service not available")
	}

	if err := s.services.DB.DeleteProjectTestRuns(input.ID); err != nil {
		return nil, fmt.Errorf("failed to delete project test runs: %w", err)
	}

	return nil, nil // 204 No Content
}
