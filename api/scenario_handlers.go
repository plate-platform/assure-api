package api

import (
	"context"
	"fmt"

	"github.com/plate-platform/assure-api/internal/costreporter"
	"github.com/plate-platform/assure-api/models"
)

// === Health Check ===

type HealthCheckOutput struct {
	Body struct {
		Status   string `json:"status"`
		Database string `json:"database"`
		AI       string `json:"ai"`
	}
}

func (s *Server) HealthCheck(ctx context.Context, input *struct{}) (*HealthCheckOutput, error) {
	output := &HealthCheckOutput{}
	output.Body.Status = "healthy"
	
	if s.services.DB != nil {
		output.Body.Database = "connected"
	} else {
		output.Body.Database = "not configured"
	}
	
	if s.services.AI != nil {
		output.Body.AI = "configured"
	} else {
		output.Body.AI = "not configured"
	}
	
	return output, nil
}

// === Test Scenario Handlers ===

type ListTestScenariosInput struct {
	ProjectID string `query:"project_id" doc:"Project ID to filter scenarios"`
}

type ListTestScenariosOutput struct {
	Body []models.TestScenario
}

func (s *Server) ListTestScenarios(ctx context.Context, input *ListTestScenariosInput) (*ListTestScenariosOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}

	scenarios, err := s.services.DB.ListTestScenarios(input.ProjectID)
	if err != nil {
		return nil, err
	}

	return &ListTestScenariosOutput{Body: scenarios}, nil
}

type CreateTestScenarioInput struct {
	Body struct {
		ProjectID          string             `json:"project_id" required:"true"`
		Name               string             `json:"name,omitempty"`
		Description        string             `json:"description,omitempty"`
		GeneratedSteps     []models.TestStep  `json:"generated_steps,omitempty"`
		SelfHealingEnabled bool               `json:"self_healing_enabled,omitempty"`
		GenerateSteps      bool               `json:"generate_steps,omitempty" doc:"If true, use AI to generate test steps from description"`
		Priority           string             `json:"priority,omitempty"`
	}
}

type CreateTestScenarioOutput struct {
	Body models.TestScenario
}

func (s *Server) CreateTestScenario(ctx context.Context, input *CreateTestScenarioInput) (*CreateTestScenarioOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}

	scenario := &models.TestScenario{
		ProjectID:          input.Body.ProjectID,
		Name:               input.Body.Name,
		Description:        input.Body.Description,
		GeneratedSteps:     input.Body.GeneratedSteps,
		SelfHealingEnabled: input.Body.SelfHealingEnabled,
		Status:             "draft",
	}

	// Set priority
	priority := input.Body.Priority
	if priority == "" {
		priority = "medium"
	}
	scenario.TestData = models.TestData{"priority": priority}

	// If generate_steps is true and description is provided, use AI to generate steps
	if input.Body.GenerateSteps && input.Body.Description != "" && s.services.AI != nil {
		fmt.Printf("Generating steps for: %s\n", input.Body.Description)

		// Get project context for URL
		var appURL string
		if input.Body.ProjectID != "" {
			project, err := s.services.DB.GetTestProject(input.Body.ProjectID)
			if err == nil && project.BaseURL != "" {
				appURL = project.BaseURL
			}
		}

		// Generate smart title from description if name not provided
		if scenario.Name == "" {
			scenario.Name = generateScenarioTitle(input.Body.Description)
		}

		// Cost attribution (Phase 7.5 review). No test run exists yet at
		// scenario-creation time, so only project_id is plumbed.
		aiCtx := costreporter.NewContext(ctx, costreporter.CostContext{
			ProjectID: input.Body.ProjectID,
		})

		// Generate test steps using AI — Plan 03 registry routing
		steps, err := s.generateTestStepsViaRegistry(aiCtx, input.Body.Description, appURL, nil)
		if err != nil {
			fmt.Printf("Failed to generate steps: %v\n", err)
			// Continue without steps rather than failing
		} else {
			fmt.Printf("AI generated %d steps\n", len(steps))
			scenario.GeneratedSteps = steps
			scenario.TestSteps = steps
		}
	}

	if err := s.services.DB.CreateTestScenario(scenario); err != nil {
		return nil, err
	}

	return &CreateTestScenarioOutput{Body: *scenario}, nil
}

type GetTestScenarioInput struct {
	ID string `path:"id" doc:"Test scenario ID"`
}

type GetTestScenarioOutput struct {
	Body models.TestScenario
}

func (s *Server) GetTestScenario(ctx context.Context, input *GetTestScenarioInput) (*GetTestScenarioOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}

	scenario, err := s.services.DB.GetTestScenario(input.ID)
	if err != nil {
		return nil, err
	}

	return &GetTestScenarioOutput{Body: *scenario}, nil
}

type UpdateTestScenarioInput struct {
	ID   string `path:"id" doc:"Test scenario ID"`
	Body struct {
		Name               string            `json:"name,omitempty"`
		Description        string            `json:"description,omitempty"`
		GeneratedSteps     []models.TestStep `json:"generated_steps,omitempty"`
		SelfHealingEnabled *bool             `json:"self_healing_enabled,omitempty"`
		Status             string            `json:"status,omitempty"`
	}
}

type UpdateTestScenarioOutput struct {
	Body struct {
		Success bool `json:"success"`
	}
}

func (s *Server) UpdateTestScenario(ctx context.Context, input *UpdateTestScenarioInput) (*UpdateTestScenarioOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}

	scenario := &models.TestScenario{
		Name:           input.Body.Name,
		Description:    input.Body.Description,
		GeneratedSteps: input.Body.GeneratedSteps,
		Status:         input.Body.Status,
	}
	if input.Body.SelfHealingEnabled != nil {
		scenario.SelfHealingEnabled = *input.Body.SelfHealingEnabled
	}

	if err := s.services.DB.UpdateTestScenario(input.ID, scenario); err != nil {
		return nil, err
	}

	output := &UpdateTestScenarioOutput{}
	output.Body.Success = true
	return output, nil
}

type DeleteTestScenarioInput struct {
	ID string `path:"id" doc:"Test scenario ID"`
}

type DeleteTestScenarioOutput struct {
	Body struct {
		Success bool `json:"success"`
	}
}

func (s *Server) DeleteTestScenario(ctx context.Context, input *DeleteTestScenarioInput) (*DeleteTestScenarioOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}

	if err := s.services.DB.DeleteTestScenario(input.ID); err != nil {
		return nil, err
	}

	output := &DeleteTestScenarioOutput{}
	output.Body.Success = true
	return output, nil
}

type ExecuteTestScenarioInput struct {
	ID          string `path:"id" doc:"Test scenario ID to execute"`
	Stream      bool   `query:"stream" default:"false" doc:"Enable SSE streaming"`
	SelfHealing string `query:"self_healing" doc:"Enable self-healing: true, false, or empty for default"`
	Body        struct {
		Environment string `json:"environment,omitempty" doc:"Execution environment"`
	}
}

type ExecuteTestScenarioOutput struct {
	Body models.TestRun
}

func (s *Server) ExecuteTestScenario(ctx context.Context, input *ExecuteTestScenarioInput) (*ExecuteTestScenarioOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}

	scenario, err := s.services.DB.GetTestScenario(input.ID)
	if err != nil {
		return nil, err
	}

	// Override self-healing from query param if present
	if input.SelfHealing == "true" {
		scenario.SelfHealingEnabled = true
	} else if input.SelfHealing == "false" {
		scenario.SelfHealingEnabled = false
	} else if !scenario.SelfHealingEnabled {
		// Default to true for better UX if not set
		scenario.SelfHealingEnabled = true
	}

	fmt.Printf("DEBUG: Executing Scenario ID=%s (Stream=%v). Steps count: %d\n", input.ID, input.Stream, len(scenario.TestSteps))

	// Plan 03 Carry-over 1 — registry-driven runner path. We route through it
	// when the operator has opted in AND every step in the scenario maps to a
	// driver-supported step type. Anything else falls back to the legacy
	// engine. This is the deletion-prerequisite for services/browserbase.go.
	var testRun *models.TestRun
	useRegistry := s.services.Config.Execution.UseRegistryRunner &&
		s.services.ScenarioRunner != nil &&
		s.services.ScenarioRunner.CanRunScenario(scenario)

	// Cost attribution (Phase 7.5 review). testRun.ID isn't assigned until
	// the underlying runner finishes, so we can only thread project_id at
	// this layer — AI events from inside ExecuteTestScenario / attemptSelfHeal
	// land with project_id populated and run_id empty. Fixing the latter
	// requires creating the test run row before execution starts.
	execCtx := costreporter.NewContext(ctx, costreporter.CostContext{
		ProjectID: scenario.ProjectID,
	})

	switch {
	case useRegistry:
		fmt.Printf("Execution path: registry runner (Carry-over 1)\n")
		testRun, err = s.services.ScenarioRunner.ExecuteTestScenario(execCtx, scenario, "", nil)
	case s.services.Browserbase != nil:
		fmt.Printf("Execution path: legacy services.BrowserbaseService\n")
		testRun, err = s.services.Browserbase.ExecuteTestScenario(execCtx, scenario, nil)
	default:
		return nil, fmt.Errorf("no execution path available: registry runner not enabled and Browserbase service not configured")
	}
	if err != nil {
		return nil, err
	}

	// Save test run to database
	if err := s.services.DB.CreateTestRun(testRun); err != nil {
		fmt.Printf("Warning: failed to save test run: %v\n", err)
	}

	return &ExecuteTestScenarioOutput{Body: *testRun}, nil
}

type ExportTestScenarioInput struct {
	ID        string `path:"id" doc:"Test scenario ID to export"`
	Framework string `query:"framework" default:"playwright" doc:"Export framework"`
	Language  string `query:"language" default:"typescript" doc:"Programming language"`
}

type ExportTestScenarioOutput struct {
	Body struct {
		Code      string `json:"code"`
		Framework string `json:"framework"`
		Language  string `json:"language"`
	}
}

func (s *Server) ExportTestScenario(ctx context.Context, input *ExportTestScenarioInput) (*ExportTestScenarioOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}

	scenario, err := s.services.DB.GetTestScenario(input.ID)
	if err != nil {
		return nil, err
	}

	var code string
	framework := input.Framework
	if framework == "" {
		framework = "playwright"
	}
	language := input.Language
	if language == "" {
		language = "typescript"
	}

	switch framework {
	case "playwright":
		code, err = s.services.Exporter.ExportToPlaywright(scenario, language)
	case "cypress":
		code, err = s.services.Exporter.ExportToCypress(scenario)
	default:
		return nil, fmt.Errorf("unsupported framework: %s. Use: playwright, cypress", framework)
	}

	if err != nil {
		return nil, fmt.Errorf("failed to export test: %w", err)
	}

	output := &ExportTestScenarioOutput{}
	output.Body.Code = code
	output.Body.Framework = framework
	output.Body.Language = language
	return output, nil
}

// === Feature Toggle Handlers ===

type UpdateFeatureTogglesInput struct {
	ID   string `path:"id" doc:"Test scenario or test case ID"`
	Body struct {
		SelfHealingEnabled     bool `json:"self_healing_enabled"`
		VisualValidationEnabled bool `json:"visual_validation_enabled"`
		RobustClickEnabled     bool `json:"robust_click_enabled"`
	}
}

type UpdateFeatureTogglesOutput struct {
	Body struct {
		SelfHealingEnabled     bool `json:"self_healing_enabled"`
		VisualValidationEnabled bool `json:"visual_validation_enabled"`
		RobustClickEnabled     bool `json:"robust_click_enabled"`
		Updated               bool `json:"updated"`
	}
}

func (s *Server) UpdateScenarioFeatureToggles(ctx context.Context, input *UpdateFeatureTogglesInput) (*UpdateFeatureTogglesOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}

	// Update scenario in database
	scenario, err := s.services.DB.GetTestScenario(input.ID)
	if err != nil {
		return nil, fmt.Errorf("scenario not found: %w", err)
	}

	scenario.SelfHealingEnabled = input.Body.SelfHealingEnabled
	scenario.VisualValidationEnabled = input.Body.VisualValidationEnabled  
	scenario.RobustClickEnabled = input.Body.RobustClickEnabled

	// Create or update feature toggles config
	if scenario.FeatureToggles == nil {
		scenario.FeatureToggles = &models.FeatureToggleConfig{}
	}
	scenario.FeatureToggles.SelfHealingEnabled = input.Body.SelfHealingEnabled
	scenario.FeatureToggles.VisualValidationEnabled = input.Body.VisualValidationEnabled
	scenario.FeatureToggles.RobustClickEnabled = input.Body.RobustClickEnabled

	err = s.services.DB.UpdateTestScenario(input.ID, scenario)
	if err != nil {
		return nil, fmt.Errorf("failed to update feature toggles: %w", err)
	}

	return &UpdateFeatureTogglesOutput{
		Body: struct {
			SelfHealingEnabled     bool `json:"self_healing_enabled"`
			VisualValidationEnabled bool `json:"visual_validation_enabled"`
			RobustClickEnabled     bool `json:"robust_click_enabled"`
			Updated               bool `json:"updated"`
		}{
			SelfHealingEnabled:     scenario.SelfHealingEnabled,
			VisualValidationEnabled: scenario.VisualValidationEnabled,
			RobustClickEnabled:     scenario.RobustClickEnabled,
			Updated:               true,
		},
	}, nil
}

type GetClickStrategiesOutput struct {
	Body []models.ClickStrategy
}

func (s *Server) GetClickStrategies(ctx context.Context, input *struct{}) (*GetClickStrategiesOutput, error) {
	if s.services.RobustClick == nil {
		// Return default strategies if service not available
		strategies := []models.ClickStrategy{
			{Type: "standard", Priority: 1, Enabled: true, Name: "Standard Click", Description: "Standard ChromeDP click action"},
			{Type: "search", Priority: 2, Enabled: true, Name: "Fuzzy Search Click", Description: "Find element by fuzzy text matching and click"},
			{Type: "javascript", Priority: 3, Enabled: true, Name: "JavaScript Injection", Description: "Bypass overlays using JavaScript to trigger click events"},
			{Type: "text_spatial", Priority: 4, Enabled: true, Name: "Text-Based Spatial Search", Description: "Find element by visible text and spatial position"},
		}
		return &GetClickStrategiesOutput{Body: strategies}, nil
	}

	strategies := s.services.RobustClick.GetClickStrategies()
	return &GetClickStrategiesOutput{Body: strategies}, nil
}

type UpdateClickStrategyInput struct {
	Type string `path:"type" doc:"Click strategy type"`
	Body struct {
		Enabled bool `json:"enabled"`
	}
}

type UpdateClickStrategyOutput struct {
	Body struct {
		Type    string `json:"type"`
		Enabled bool   `json:"enabled"`
		Updated bool   `json:"updated"`
	}
}

func (s *Server) UpdateClickStrategy(ctx context.Context, input *UpdateClickStrategyInput) (*UpdateClickStrategyOutput, error) {
	if s.services.RobustClick == nil {
		return nil, fmt.Errorf("robust click service not available")
	}

	s.services.RobustClick.SetStrategyEnabled(input.Type, input.Body.Enabled)

	return &UpdateClickStrategyOutput{
		Body: struct {
			Type    string `json:"type"`
			Enabled bool   `json:"enabled"`
			Updated bool   `json:"updated"`
		}{
			Type:    input.Type,
			Enabled: input.Body.Enabled,
			Updated: true,
		},
	}, nil
}
