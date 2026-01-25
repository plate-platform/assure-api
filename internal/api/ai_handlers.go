package api

import (
	"context"
	"fmt"
	"strings"
	"unicode"

	"github.com/plate-platform/assure-api/internal/models"
)

// generateScenarioTitle creates a clean title from description
func generateScenarioTitle(description string) string {
	title := strings.TrimSpace(description)

	// Capitalize first letter
	if len(title) > 0 {
		runes := []rune(title)
		runes[0] = unicode.ToUpper(runes[0])
		title = string(runes)
	}

	// Truncate if too long
	if len(title) > 80 {
		title = title[:77] + "..."
	}

	return title
}

// determinePriority assigns priority based on keywords in description
func determinePriority(description string) string {
	priority := "medium"
	descLower := strings.ToLower(description)

	// High priority: core flows, payment, booking, login, security
	if strings.Contains(descLower, "login") ||
		strings.Contains(descLower, "payment") ||
		strings.Contains(descLower, "book") ||
		strings.Contains(descLower, "checkout") ||
		strings.Contains(descLower, "security") ||
		strings.Contains(descLower, "authentication") ||
		strings.Contains(descLower, "cart") ||
		strings.Contains(descLower, "purchase") {
		priority = "high"
	}

	// Low priority: cosmetic, minor features, edge cases
	if strings.Contains(descLower, "language") ||
		strings.Contains(descLower, "promotional") ||
		strings.Contains(descLower, "help") ||
		strings.Contains(descLower, "faq") ||
		strings.Contains(descLower, "footer") ||
		strings.Contains(descLower, "cosmetic") {
		priority = "low"
	}

	return priority
}

// === AI Handlers ===

type GenerateTestInput struct {
	Body struct {
		Prompt    string `json:"prompt" required:"true" doc:"Natural language test description"`
		BaseURL   string `json:"base_url" required:"true" doc:"Base URL of the application"`
		ProjectID string `json:"project_id,omitempty" doc:"Project ID to associate the test with"`
	}
}

type GenerateTestOutput struct {
	Body struct {
		Steps       []models.TestStep `json:"steps"`
		Title       string            `json:"title,omitempty"`
		Description string            `json:"description,omitempty"`
	}
}

func (s *Server) GenerateTest(ctx context.Context, input *GenerateTestInput) (*GenerateTestOutput, error) {
	if s.services.AI == nil {
		fmt.Println("ERROR: AI service not configured")
		return nil, fmt.Errorf("AI service not configured")
	}

	fmt.Printf("GenerateTest called with prompt: %s, baseURL: %s\n", input.Body.Prompt, input.Body.BaseURL)

	steps, err := s.services.AI.GenerateTestSteps(ctx, input.Body.Prompt, input.Body.BaseURL, nil)
	if err != nil {
		fmt.Printf("ERROR generating test steps: %v\n", err)
		return nil, err
	}

	output := &GenerateTestOutput{}
	output.Body.Steps = steps
	output.Body.Description = input.Body.Prompt

	// Generate title
	if len(steps) > 0 {
		title, err := s.services.AI.GenerateTestTitle(ctx, steps)
		if err == nil {
			output.Body.Title = title
		}
	}

	return output, nil
}

type AnalyzeAppInput struct {
	Body struct {
		URL       string `json:"url" required:"true" doc:"URL of the application to analyze"`
		ProjectID string `json:"project_id,omitempty" doc:"Project ID to create scenarios for"`
	}
}

type AnalyzeAppOutput struct {
	Body struct {
		Suggestions []models.TestScenario `json:"suggestions"`
		URL         string                `json:"url"`
		Count       int                   `json:"count"`
	}
}

func (s *Server) AnalyzeApp(ctx context.Context, input *AnalyzeAppInput) (*AnalyzeAppOutput, error) {
	if s.services.AI == nil {
		return nil, fmt.Errorf("AI service not configured")
	}

	// Get URL from input or from project
	urlToAnalyze := input.Body.URL
	if urlToAnalyze == "" && input.Body.ProjectID != "" && s.services.DB != nil {
		project, err := s.services.DB.GetTestProject(input.Body.ProjectID)
		if err == nil && project.BaseURL != "" {
			urlToAnalyze = project.BaseURL
		}
	}

	if urlToAnalyze == "" {
		return nil, fmt.Errorf("no URL provided for analysis")
	}

	// Use AI service to analyze app and get suggestions (strings)
	suggestionStrings, err := s.services.AI.AnalyzeApp(ctx, urlToAnalyze, nil, "")
	if err != nil {
		return nil, err
	}

	// Limit to 5 suggestions
	if len(suggestionStrings) > 5 {
		suggestionStrings = suggestionStrings[:5]
	}

	// Convert suggestions to test scenarios
	createdScenarios := []models.TestScenario{}

	for idx, suggestionDesc := range suggestionStrings {
		// Determine priority based on keywords
		priority := determinePriority(suggestionDesc)

		// Generate test steps using AI
		fmt.Printf("Generating test steps for scenario: %s\n", suggestionDesc)
		steps, err := s.services.AI.GenerateTestSteps(ctx, suggestionDesc, urlToAnalyze, nil)
		if err != nil {
			fmt.Printf("Failed to generate steps for scenario %d: %v, using basic step\n", idx+1, err)
			steps = []models.TestStep{
				{
					Type:        "navigate",
					URL:         urlToAnalyze,
					Description: fmt.Sprintf("Navigate to %s", urlToAnalyze),
				},
			}
		}

		scenario := models.TestScenario{
			ProjectID:      input.Body.ProjectID,
			Name:           generateScenarioTitle(suggestionDesc),
			Description:    suggestionDesc,
			Status:         "draft",
			GeneratedSteps: steps,
			TestSteps:      steps,
			TestData:       models.TestData{"priority": priority, "is_suggestion": true},
		}

		// Save to database if project_id is provided
		if input.Body.ProjectID != "" && s.services.DB != nil {
			if err := s.services.DB.CreateTestScenario(&scenario); err != nil {
				fmt.Printf("Failed to create scenario: %v\n", err)
			} else {
				fmt.Printf("Created scenario with %d steps: %s\n", len(steps), scenario.Name)
			}
		}

		createdScenarios = append(createdScenarios, scenario)
	}

	output := &AnalyzeAppOutput{}
	output.Body.Suggestions = createdScenarios
	output.Body.URL = urlToAnalyze
	output.Body.Count = len(createdScenarios)
	return output, nil
}

type AIChatInput struct {
	Body struct {
		Message string `json:"message" required:"true" doc:"User message"`
		Context string `json:"context,omitempty" doc:"Additional context for the AI"`
	}
}

type AIChatOutput struct {
	Body struct {
		Response string `json:"response"`
	}
}

func (s *Server) AIChat(ctx context.Context, input *AIChatInput) (*AIChatOutput, error) {
	if s.services.AI == nil {
		return nil, fmt.Errorf("AI service not configured")
	}

	response, err := s.services.AI.Chat(ctx, input.Body.Message, input.Body.Context)
	if err != nil {
		return nil, err
	}

	output := &AIChatOutput{}
	output.Body.Response = response
	return output, nil
}

type ExecuteAutonomousInput struct {
	Body struct {
		URL         string `json:"url,omitempty" doc:"Starting URL (optional if project_id provided)"`
		Goal        string `json:"goal" required:"true" doc:"Goal to achieve"`
		ProjectID   string `json:"project_id,omitempty" doc:"Project ID to get URL from and save results"`
		TestCaseID  string `json:"test_case_id,omitempty" doc:"Test case ID to update with generated steps"`
		MaxSteps    int    `json:"max_steps,omitempty" doc:"Maximum number of steps (default 20)"`
		BrowserType string `json:"browser_type,omitempty" doc:"Browser type: 'local' for Chromium, 'cloud' for Browserbase"`
	}
}

type ExecuteAutonomousOutput struct {
	Body struct {
		TestRun        models.TestRun       `json:"test_run"`
		GeneratedSteps []models.TestStep    `json:"generated_steps"`
		Scenario       *models.TestScenario `json:"scenario,omitempty"`
		BrowserSession struct {
			ID        string `json:"id,omitempty"`
			StreamURL string `json:"stream_url,omitempty"`
			Status    string `json:"status,omitempty"`
			IsLocal   bool   `json:"is_local,omitempty"`
		} `json:"browser_session,omitempty"`
	}
}

func (s *Server) ExecuteAutonomous(ctx context.Context, input *ExecuteAutonomousInput) (*ExecuteAutonomousOutput, error) {
	if s.services.Browserbase == nil {
		return nil, fmt.Errorf("browser service not configured")
	}

	// Get URL from input or from project
	urlToExecute := input.Body.URL
	if urlToExecute == "" && input.Body.ProjectID != "" && s.services.DB != nil {
		project, err := s.services.DB.GetTestProject(input.Body.ProjectID)
		if err != nil {
			return nil, fmt.Errorf("project not found: %w", err)
		}
		urlToExecute = project.BaseURL
	}

	if urlToExecute == "" {
		return nil, fmt.Errorf("no URL provided for execution")
	}

	maxSteps := input.Body.MaxSteps
	if maxSteps == 0 {
		maxSteps = 20
	}

	fmt.Printf("Starting AUTONOMOUS execution for goal: %s at URL: %s\n", input.Body.Goal, urlToExecute)

	// Create test run early so UI can show it's running
	var testRunID string
	var suiteID string
	if input.Body.ProjectID != "" && s.services.DB != nil {
		// Get suite ID if test case provided
		if input.Body.TestCaseID != "" {
			tc, err := s.services.DB.GetTestCase(input.Body.TestCaseID)
			if err == nil && tc != nil {
				suiteID = tc.SuiteID
			}
		}

		// Create initial test run
		initialRun := &models.TestRun{
			Status:        "running",
			Environment:   "autonomous",
			ExecutionMode: "autonomous",
			SuiteID:       suiteID,
			Results: map[string]interface{}{
				"goal":         input.Body.Goal,
				"steps":        []map[string]interface{}{},
				"passed_steps": 0,
				"failed_steps": 0,
				"total_steps":  0,
			},
			TokenUsage: &models.TokenUsage{},
		}
		if err := s.services.DB.CreateTestRun(initialRun); err != nil {
			fmt.Printf("Warning: failed to create initial test run: %v\n", err)
		} else {
			testRunID = initialRun.ID
			fmt.Printf("Created test run %s in 'running' state\n", testRunID)
		}
	}

	// Create callback to update test run as steps complete
	onStepComplete := func(action *models.AgentAction) {
		if testRunID != "" && s.services.DB != nil {
			// Get current test run
			run, err := s.services.DB.GetTestRun(testRunID)
			if err == nil && run != nil {
				// Update results with new step
				if run.Results == nil {
					run.Results = make(map[string]interface{})
				}
				
				// Type assertion with safety check
				var steps []map[string]interface{}
				if existingSteps, ok := run.Results["steps"].([]map[string]interface{}); ok {
					steps = existingSteps
				} else if existingSteps, ok := run.Results["steps"].([]interface{}); ok {
					// Convert []interface{} to []map[string]interface{}
					for _, s := range existingSteps {
						if stepMap, ok := s.(map[string]interface{}); ok {
							steps = append(steps, stepMap)
						}
					}
				}
				
				stepResult := map[string]interface{}{
					"step_number": action.StepNumber,
					"action":      action.Action,
					"target":      action.Target,
					"value":       action.Value,
					"reasoning":   action.Reasoning,
					"status":      "passed",
				}
				if !action.Success {
					stepResult["status"] = "failed"
					stepResult["error"] = action.Error
				}
				
				steps = append(steps, stepResult)
				run.Results["steps"] = steps
				run.Results["total_steps"] = len(steps)
				
				// Count passed/failed steps
				passed := 0
				failed := 0
				for _, step := range steps {
					if status, ok := step["status"].(string); ok {
						if status == "passed" || status == "healed" {
							passed++
						} else if status == "failed" {
							failed++
						}
					}
				}
				run.Results["passed_steps"] = passed
				run.Results["failed_steps"] = failed
				
				// Update test run in DB
				s.services.DB.UpdateTestRun(testRunID, run)
				fmt.Printf("Updated test run %s with step %d (status: %s)\n", testRunID, action.StepNumber, stepResult["status"])
			}
		}
	}

	browserType := input.Body.BrowserType
	testRun, steps, err := s.services.Browserbase.ExecuteAutonomously(ctx, urlToExecute, input.Body.Goal, maxSteps, browserType, onStepComplete)
	if err != nil {
		// Update test run to failed if we created one
		if testRunID != "" && s.services.DB != nil {
			failedRun := &models.TestRun{
				Status:       "failed",
				ErrorMessage: err.Error(),
			}
			s.services.DB.UpdateTestRun(testRunID, failedRun)
		}
		return nil, err
	}
	
	// Use the ID we created earlier if available
	if testRunID != "" {
		testRun.ID = testRunID
	}

	fmt.Printf("ExecuteAutonomous completed with %d steps\n", len(steps))
	for i, step := range steps {
		fmt.Printf("  Step %d: action=%s, desc=%s, selector=%s, status=%s\n",
			i+1, step.Action, step.Description, step.Selector, step.Status)
	}

	output := &ExecuteAutonomousOutput{}
	output.Body.TestRun = *testRun
	output.Body.GeneratedSteps = steps

	// Save scenario and test run to database if project_id is provided
	if input.Body.ProjectID != "" && s.services.DB != nil {
		// Create a new scenario with the generated steps
		newScenario := &models.TestScenario{
			ProjectID:      input.Body.ProjectID,
			Name:           generateScenarioTitle(input.Body.Goal),
			Description:    input.Body.Goal,
			Status:         testRun.Status,
			GeneratedSteps: steps,
			TestSteps:      steps,
			TestData:       models.TestData{"priority": "medium"},
		}

		if err := s.services.DB.CreateTestScenario(newScenario); err != nil {
			fmt.Printf("Warning: failed to save generated scenario: %v\n", err)
		} else {
			testRun.ScenarioID = newScenario.ID
			output.Body.Scenario = newScenario
			fmt.Printf("Created scenario %s with %d autonomous steps\n", newScenario.ID, len(steps))
		}

		// Link to SuiteID if executing a specific Test Case
		if input.Body.TestCaseID != "" {
			tc, err := s.services.DB.GetTestCase(input.Body.TestCaseID)
			if err == nil && tc != nil {
				testRun.SuiteID = tc.SuiteID
				fmt.Printf("Linked TestRun to SuiteID: %s\n", tc.SuiteID)
			} else {
				fmt.Printf("Warning: failed to get test case for suite linkage: %v\n", err)
			}
		}

		// Update the test run we created earlier, or create new one if not created
		if testRunID != "" {
			// Update existing test run with final data
			if err := s.services.DB.UpdateTestRun(testRunID, testRun); err != nil {
				fmt.Printf("Warning: failed to update test run: %v\n", err)
			} else {
				fmt.Printf("Updated test run %s with final results\n", testRunID)
			}
		} else {
			// Create new test run (fallback)
			if err := s.services.DB.CreateTestRun(testRun); err != nil {
				fmt.Printf("Warning: failed to save test run: %v\n", err)
			}
		}

		// Update test case with generated steps if test_case_id provided
		if input.Body.TestCaseID != "" {
			updateTC := &models.TestCase{
				Steps:  steps,
				Status: testRun.Status,
			}
			if err := s.services.DB.UpdateTestCase(input.Body.TestCaseID, updateTC); err != nil {
				fmt.Printf("Warning: failed to update test case with steps: %v\n", err)
			} else {
				fmt.Printf("Updated test case %s with %d steps\n", input.Body.TestCaseID, len(steps))
			}
		}
	}

	// Get session info if available
	if testRun.SessionID != "" {
		output.Body.BrowserSession.ID = testRun.SessionID
		output.Body.BrowserSession.Status = testRun.Status
		// Stream URL would come from the session itself during execution
		output.Body.BrowserSession.StreamURL = testRun.SessionReplay
	}

	// Set IsLocal flag based on browser type
	output.Body.BrowserSession.IsLocal = browserType == "local" || browserType == ""

	return output, nil
}

// === Recording Handlers ===

type StartRecordingInput struct {
	Body struct {
		ProjectID string `json:"project_id,omitempty" doc:"Project ID to associate recording with"`
		URL       string `json:"url" required:"true" doc:"URL to start recording at"`
	}
}

type StartRecordingOutput struct {
	Body struct {
		SessionID string `json:"session_id"`
		LiveURL   string `json:"live_url"`
	}
}

func (s *Server) StartRecording(ctx context.Context, input *StartRecordingInput) (*StartRecordingOutput, error) {
	if s.services.Recorder == nil {
		return nil, fmt.Errorf("recorder service not configured")
	}

	sessionID, liveURL, err := s.services.Recorder.StartRecording(ctx, input.Body.ProjectID, input.Body.URL)
	if err != nil {
		return nil, err
	}

	output := &StartRecordingOutput{}
	output.Body.SessionID = sessionID
	output.Body.LiveURL = liveURL
	return output, nil
}

type StopRecordingInput struct {
	SessionID string `path:"sessionId" doc:"Recording session ID"`
}

type StopRecordingOutput struct {
	Body struct {
		Steps []models.TestStep `json:"steps"`
	}
}

func (s *Server) StopRecording(ctx context.Context, input *StopRecordingInput) (*StopRecordingOutput, error) {
	if s.services.Recorder == nil {
		return nil, fmt.Errorf("recorder service not configured")
	}

	steps, err := s.services.Recorder.StopRecording(input.SessionID)
	if err != nil {
		return nil, err
	}

	output := &StopRecordingOutput{}
	output.Body.Steps = steps
	return output, nil
}

// === Browser Session Handlers ===

type StartBrowserSessionInput struct {
	Body struct {
		URL string `json:"url,omitempty" doc:"Optional URL to navigate to"`
	}
}

type StartBrowserSessionOutput struct {
	Body struct {
		SessionID string `json:"session_id"`
		LiveURL   string `json:"live_url"`
	}
}

func (s *Server) StartBrowserSession(ctx context.Context, input *StartBrowserSessionInput) (*StartBrowserSessionOutput, error) {
	if s.services.Browserbase == nil {
		return nil, fmt.Errorf("browser service not configured")
	}

	session, err := s.services.Browserbase.CreateSession(ctx)
	if err != nil {
		return nil, err
	}

	output := &StartBrowserSessionOutput{}
	output.Body.SessionID = session.ID
	output.Body.LiveURL = session.LiveViewURL
	return output, nil
}

type StopBrowserSessionInput struct {
	Body struct {
		SessionID string `json:"session_id" required:"true" doc:"Session ID to stop"`
	}
}

type StopBrowserSessionOutput struct {
	Body struct {
		Success bool `json:"success"`
	}
}

func (s *Server) StopBrowserSession(ctx context.Context, input *StopBrowserSessionInput) (*StopBrowserSessionOutput, error) {
	if s.services.Browserbase == nil {
		return nil, fmt.Errorf("browser service not configured")
	}

	if err := s.services.Browserbase.StopSession(input.Body.SessionID); err != nil {
		return nil, err
	}

	output := &StopBrowserSessionOutput{}
	output.Body.Success = true
	return output, nil
}

type StopBrowserSessionByIDInput struct {
	ID string `path:"id" required:"true" doc:"Session ID to stop"`
}

type StopBrowserSessionByIDOutput struct {
	Body struct {
		Success bool `json:"success"`
	}
}

func (s *Server) StopBrowserSessionByID(ctx context.Context, input *StopBrowserSessionByIDInput) (*StopBrowserSessionByIDOutput, error) {
	if s.services.Browserbase == nil {
		return nil, fmt.Errorf("browser service not configured")
	}

	if err := s.services.Browserbase.StopSession(input.ID); err != nil {
		return nil, err
	}

	output := &StopBrowserSessionByIDOutput{}
	output.Body.Success = true
	return output, nil
}

// === RAG Source Handlers ===

type ListRAGSourcesInput struct {
	ProjectID string `query:"project_id" required:"true" doc:"Project ID to filter RAG sources"`
}

type ListRAGSourcesOutput struct {
	Body []models.RAGSource
}

func (s *Server) ListRAGSources(ctx context.Context, input *ListRAGSourcesInput) (*ListRAGSourcesOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}

	sources, err := s.services.DB.ListRAGSources(input.ProjectID)
	if err != nil {
		return nil, err
	}

	return &ListRAGSourcesOutput{Body: sources}, nil
}

type CreateRAGSourceInput struct {
	Body struct {
		ProjectID string `json:"project_id" required:"true"`
		Type      string `json:"type" required:"true" doc:"Source type (url, file, text)"`
		Name      string `json:"name" required:"true"`
		URL       string `json:"url,omitempty"`
		Content   string `json:"content,omitempty"`
	}
}

type CreateRAGSourceOutput struct {
	Body models.RAGSource
}

func (s *Server) CreateRAGSource(ctx context.Context, input *CreateRAGSourceInput) (*CreateRAGSourceOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}

	source := &models.RAGSource{
		ProjectID: input.Body.ProjectID,
		Type:      input.Body.Type,
		Name:      input.Body.Name,
		URL:       input.Body.URL,
		Content:   input.Body.Content,
		Status:    "pending",
	}

	if err := s.services.DB.CreateRAGSource(source); err != nil {
		return nil, err
	}

	return &CreateRAGSourceOutput{Body: *source}, nil
}

type DeleteRAGSourceInput struct {
	ID string `path:"id" doc:"RAG source ID"`
}

type DeleteRAGSourceOutput struct {
	Body struct {
		Success bool `json:"success"`
	}
}

func (s *Server) DeleteRAGSource(ctx context.Context, input *DeleteRAGSourceInput) (*DeleteRAGSourceOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}

	if err := s.services.DB.DeleteRAGSource(input.ID); err != nil {
		return nil, err
	}

	output := &DeleteRAGSourceOutput{}
	output.Body.Success = true
	return output, nil
}
