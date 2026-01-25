package database

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/plate-platform/assure-api/internal/models"
)

// SupabaseClient handles all database operations via Supabase REST API
type SupabaseClient struct {
	baseURL    string
	apiKey     string
	httpClient *http.Client
}

// NewSupabaseClient creates a new Supabase client
func NewSupabaseClient(url, key string) *SupabaseClient {
	return &SupabaseClient{
		baseURL:    url + "/rest/v1",
		apiKey:     key,
		httpClient: &http.Client{},
	}
}

func (c *SupabaseClient) makeRequest(method, endpoint string, body interface{}) (*http.Response, error) {
	var reqBody io.Reader
	if body != nil {
		jsonData, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal request body: %w", err)
		}
		reqBody = bytes.NewBuffer(jsonData)
	}

	url := fmt.Sprintf("%s/%s", c.baseURL, endpoint)
	req, err := http.NewRequest(method, url, reqBody)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("apikey", c.apiKey)
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Prefer", "return=representation")

	return c.httpClient.Do(req)
}

// ===== Test Project Operations =====

func (c *SupabaseClient) ListTestProjects() ([]models.TestProject, error) {
	resp, err := c.makeRequest("GET", "test_projects?select=*&order=created_at.desc", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("failed to list test projects: %s - %s", resp.Status, string(body))
	}

	var projects []models.TestProject
	if err := json.NewDecoder(resp.Body).Decode(&projects); err != nil {
		return nil, fmt.Errorf("failed to decode test projects: %w", err)
	}

	return projects, nil
}

func (c *SupabaseClient) GetTestProject(id string) (*models.TestProject, error) {
	endpoint := fmt.Sprintf("test_projects?id=eq.%s&select=*", id)
	resp, err := c.makeRequest("GET", endpoint, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("failed to get test project: %s - %s", resp.Status, string(body))
	}

	var projects []models.TestProject
	if err := json.NewDecoder(resp.Body).Decode(&projects); err != nil {
		return nil, fmt.Errorf("failed to decode test project: %w", err)
	}

	if len(projects) == 0 {
		return nil, fmt.Errorf("test project not found")
	}

	return &projects[0], nil
}

func (c *SupabaseClient) CreateTestProject(project *models.TestProject) error {
	payload := map[string]interface{}{
		"name":      project.Name,
		"base_url":  project.BaseURL,
		"framework": project.Framework,
		"language":  project.Language,
	}
	if project.Description != "" {
		payload["description"] = project.Description
	}
	if project.Status != "" {
		payload["status"] = project.Status
	} else {
		payload["status"] = "active"
	}

	resp, err := c.makeRequest("POST", "test_projects", payload)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("failed to create test project: %s - %s", resp.Status, string(body))
	}

	var created []models.TestProject
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		return fmt.Errorf("failed to decode created test project: %w", err)
	}

	if len(created) > 0 {
		*project = created[0]
	}

	return nil
}

func (c *SupabaseClient) UpdateTestProject(id string, project *models.TestProject) error {
	payload := map[string]interface{}{}
	if project.Name != "" {
		payload["name"] = project.Name
	}
	if project.Description != "" {
		payload["description"] = project.Description
	}
	if project.BaseURL != "" {
		payload["base_url"] = project.BaseURL
	}
	if project.Framework != "" {
		payload["framework"] = project.Framework
	}
	if project.Language != "" {
		payload["language"] = project.Language
	}
	if project.Status != "" {
		payload["status"] = project.Status
	}

	endpoint := fmt.Sprintf("test_projects?id=eq.%s", id)
	resp, err := c.makeRequest("PATCH", endpoint, payload)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("failed to update test project: %s - %s", resp.Status, string(body))
	}

	return nil
}

func (c *SupabaseClient) DeleteTestProject(id string) error {
	endpoint := fmt.Sprintf("test_projects?id=eq.%s", id)
	resp, err := c.makeRequest("DELETE", endpoint, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("failed to delete test project: %s - %s", resp.Status, string(body))
	}

	return nil
}

// ===== Test Suite Operations =====

func (c *SupabaseClient) ListTestSuites(projectID string) ([]models.TestSuite, error) {
	var endpoint string
	if projectID != "" {
		endpoint = fmt.Sprintf("test_suites?project_id=eq.%s&select=*&order=created_at.desc", projectID)
	} else {
		endpoint = "test_suites?select=*&order=created_at.desc"
	}
	resp, err := c.makeRequest("GET", endpoint, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusNotFound {
			return []models.TestSuite{}, nil
		}
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("failed to list test suites: %s - %s", resp.Status, string(body))
	}

	var suites []models.TestSuite
	if err := json.NewDecoder(resp.Body).Decode(&suites); err != nil {
		return nil, fmt.Errorf("failed to decode test suites: %w", err)
	}

	return suites, nil
}

func (c *SupabaseClient) GetTestSuite(id string) (*models.TestSuite, error) {
	endpoint := fmt.Sprintf("test_suites?id=eq.%s&select=*", id)
	resp, err := c.makeRequest("GET", endpoint, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("failed to get test suite: %s - %s", resp.Status, string(body))
	}

	var suites []models.TestSuite
	if err := json.NewDecoder(resp.Body).Decode(&suites); err != nil {
		return nil, fmt.Errorf("failed to decode test suite: %w", err)
	}

	if len(suites) == 0 {
		return nil, fmt.Errorf("test suite not found")
	}

	return &suites[0], nil
}

func (c *SupabaseClient) CreateTestSuite(suite *models.TestSuite) error {
	payload := map[string]interface{}{
		"project_id": suite.ProjectID,
		"name":       suite.Name,
	}
	if suite.Description != "" {
		payload["description"] = suite.Description
	}
	if suite.Status != "" {
		payload["status"] = suite.Status
	} else {
		payload["status"] = "draft"
	}

	resp, err := c.makeRequest("POST", "test_suites", payload)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("failed to create test suite: %s - %s", resp.Status, string(body))
	}

	var created []models.TestSuite
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		return fmt.Errorf("failed to decode created test suite: %w", err)
	}

	if len(created) > 0 {
		*suite = created[0]
	}

	return nil
}

func (c *SupabaseClient) UpdateTestSuite(id string, suite *models.TestSuite) error {
	payload := map[string]interface{}{}
	if suite.Name != "" {
		payload["name"] = suite.Name
	}
	if suite.Description != "" {
		payload["description"] = suite.Description
	}
	if suite.Status != "" {
		payload["status"] = suite.Status
	}

	endpoint := fmt.Sprintf("test_suites?id=eq.%s", id)
	resp, err := c.makeRequest("PATCH", endpoint, payload)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("failed to update test suite: %s - %s", resp.Status, string(body))
	}

	return nil
}

func (c *SupabaseClient) DeleteTestSuite(id string) error {
	endpoint := fmt.Sprintf("test_suites?id=eq.%s", id)
	resp, err := c.makeRequest("DELETE", endpoint, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("failed to delete test suite: %s - %s", resp.Status, string(body))
	}

	return nil
}

// ===== Test Case Operations =====

func (c *SupabaseClient) ListTestCases(suiteID string) ([]models.TestCase, error) {
	var endpoint string
	if suiteID != "" {
		endpoint = fmt.Sprintf("test_cases?suite_id=eq.%s&select=*&order=created_at.desc", suiteID)
	} else {
		endpoint = "test_cases?select=*&order=created_at.desc"
	}
	resp, err := c.makeRequest("GET", endpoint, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusNotFound {
			return []models.TestCase{}, nil
		}
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("failed to list test cases: %s - %s", resp.Status, string(body))
	}

	var cases []models.TestCase
	if err := json.NewDecoder(resp.Body).Decode(&cases); err != nil {
		return nil, fmt.Errorf("failed to decode test cases: %w", err)
	}

	return cases, nil
}

func (c *SupabaseClient) GetTestCase(id string) (*models.TestCase, error) {
	endpoint := fmt.Sprintf("test_cases?id=eq.%s&select=*", id)
	resp, err := c.makeRequest("GET", endpoint, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("failed to get test case: %s - %s", resp.Status, string(body))
	}

	var cases []models.TestCase
	if err := json.NewDecoder(resp.Body).Decode(&cases); err != nil {
		return nil, fmt.Errorf("failed to decode test case: %w", err)
	}

	if len(cases) == 0 {
		return nil, fmt.Errorf("test case not found")
	}

	return &cases[0], nil
}

func (c *SupabaseClient) CreateTestCase(testCase *models.TestCase) error {
	payload := map[string]interface{}{
		"suite_id": testCase.SuiteID,
		"name":     testCase.Name,
	}
	if testCase.Description != "" {
		payload["description"] = testCase.Description
	}
	if testCase.Priority != "" {
		payload["priority"] = testCase.Priority
	}
	if testCase.GeneratedCode != "" {
		payload["generated_code"] = testCase.GeneratedCode
	}
	if testCase.Status != "" {
		payload["status"] = testCase.Status
	} else {
		payload["status"] = "draft"
	}
	// Save the steps as JSONB
	if len(testCase.Steps) > 0 {
		payload["steps"] = testCase.Steps
	}

	resp, err := c.makeRequest("POST", "test_cases", payload)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("failed to create test case: %s - %s", resp.Status, string(body))
	}

	var created []models.TestCase
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		return fmt.Errorf("failed to decode created test case: %w", err)
	}

	if len(created) > 0 {
		*testCase = created[0]
	}

	return nil
}

func (c *SupabaseClient) UpdateTestCase(id string, testCase *models.TestCase) error {
	payload := map[string]interface{}{}
	if testCase.Name != "" {
		payload["name"] = testCase.Name
	}
	if testCase.Description != "" {
		payload["description"] = testCase.Description
	}
	if testCase.Priority != "" {
		payload["priority"] = testCase.Priority
	}
	if testCase.Status != "" {
		payload["status"] = testCase.Status
	}
	if testCase.GeneratedCode != "" {
		payload["generated_code"] = testCase.GeneratedCode
	}
	// Always update steps if provided (even if empty array)
	if testCase.Steps != nil {
		payload["steps"] = testCase.Steps
	}

	endpoint := fmt.Sprintf("test_cases?id=eq.%s", id)
	resp, err := c.makeRequest("PATCH", endpoint, payload)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("failed to update test case: %s - %s", resp.Status, string(body))
	}

	return nil
}

func (c *SupabaseClient) DeleteTestCase(id string) error {
	endpoint := fmt.Sprintf("test_cases?id=eq.%s", id)
	resp, err := c.makeRequest("DELETE", endpoint, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("failed to delete test case: %s - %s", resp.Status, string(body))
	}

	return nil
}

// ===== Test Scenario Operations =====

func (c *SupabaseClient) ListTestScenarios(projectID string) ([]models.TestScenario, error) {
	endpoint := fmt.Sprintf("test_scenarios?project_id=eq.%s&select=*&order=created_at.desc", projectID)
	resp, err := c.makeRequest("GET", endpoint, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("failed to list test scenarios: %s - %s", resp.Status, string(body))
	}

	var scenarios []models.TestScenario
	if err := json.NewDecoder(resp.Body).Decode(&scenarios); err != nil {
		return nil, fmt.Errorf("failed to decode test scenarios: %w", err)
	}

	// Ensure TestSteps alias
	for i := range scenarios {
		if len(scenarios[i].TestSteps) == 0 && len(scenarios[i].GeneratedSteps) > 0 {
			scenarios[i].TestSteps = scenarios[i].GeneratedSteps
		}
	}

	return scenarios, nil
}

func (c *SupabaseClient) GetTestScenario(id string) (*models.TestScenario, error) {
	endpoint := fmt.Sprintf("test_scenarios?id=eq.%s&select=*", id)
	resp, err := c.makeRequest("GET", endpoint, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("failed to get test scenario: %s - %s", resp.Status, string(body))
	}

	var scenarios []models.TestScenario
	if err := json.NewDecoder(resp.Body).Decode(&scenarios); err != nil {
		return nil, fmt.Errorf("failed to decode test scenario: %w", err)
	}

	if len(scenarios) == 0 {
		return nil, fmt.Errorf("test scenario not found")
	}

	scenario := &scenarios[0]
	if len(scenario.TestSteps) == 0 && len(scenario.GeneratedSteps) > 0 {
		scenario.TestSteps = scenario.GeneratedSteps
	}

	return scenario, nil
}

func (c *SupabaseClient) CreateTestScenario(scenario *models.TestScenario) error {
	stepsToSave := scenario.GeneratedSteps
	if len(stepsToSave) == 0 && len(scenario.TestSteps) > 0 {
		stepsToSave = scenario.TestSteps
	}

	testData := scenario.TestData
	if testData == nil {
		testData = make(models.TestData)
	}
	testData["self_healing_enabled"] = scenario.SelfHealingEnabled

	payload := map[string]interface{}{
		"project_id":      scenario.ProjectID,
		"name":            scenario.Name,
		"description":     scenario.Description,
		"generated_steps": stepsToSave,
		"test_data":       testData,
		"status":          "draft",
	}
	if scenario.Status != "" {
		payload["status"] = scenario.Status
	}

	resp, err := c.makeRequest("POST", "test_scenarios", payload)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("failed to create test scenario: %s - %s", resp.Status, string(body))
	}

	var created []models.TestScenario
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		return fmt.Errorf("failed to decode created test scenario: %w", err)
	}

	if len(created) > 0 {
		*scenario = created[0]
		if len(scenario.TestSteps) == 0 && len(scenario.GeneratedSteps) > 0 {
			scenario.TestSteps = scenario.GeneratedSteps
		}
	}

	return nil
}

func (c *SupabaseClient) UpdateTestScenario(id string, scenario *models.TestScenario) error {
	existing, err := c.GetTestScenario(id)
	var testData models.TestData
	if err == nil && existing != nil && existing.TestData != nil {
		testData = existing.TestData
	} else {
		testData = make(models.TestData)
	}

	if scenario.TestData != nil {
		for k, v := range scenario.TestData {
			testData[k] = v
		}
	}
	testData["self_healing_enabled"] = scenario.SelfHealingEnabled

	payload := map[string]interface{}{}
	if scenario.Name != "" {
		payload["name"] = scenario.Name
	}
	if scenario.Description != "" {
		payload["description"] = scenario.Description
	}

	stepsToSave := scenario.GeneratedSteps
	if len(stepsToSave) == 0 && len(scenario.TestSteps) > 0 {
		stepsToSave = scenario.TestSteps
	}
	if stepsToSave != nil {
		payload["generated_steps"] = stepsToSave
	}

	if scenario.Status != "" {
		payload["status"] = scenario.Status
	}
	payload["test_data"] = testData

	endpoint := fmt.Sprintf("test_scenarios?id=eq.%s", id)
	resp, err := c.makeRequest("PATCH", endpoint, payload)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("failed to update test scenario: %s - %s", resp.Status, string(body))
	}

	return nil
}

func (c *SupabaseClient) DeleteTestScenario(id string) error {
	endpoint := fmt.Sprintf("test_scenarios?id=eq.%s", id)
	resp, err := c.makeRequest("DELETE", endpoint, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("failed to delete test scenario: %s - %s", resp.Status, string(body))
	}

	return nil
}

// ===== Test Run Operations =====

func (c *SupabaseClient) ListTestRuns(suiteIDOrScenarioID string) ([]models.TestRun, error) {
	// Try suite_id first, then fall back to scenario_id
	endpoint := fmt.Sprintf("test_runs?suite_id=eq.%s&select=*&order=started_at.desc", suiteIDOrScenarioID)
	resp, err := c.makeRequest("GET", endpoint, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("failed to list test runs: %s - %s", resp.Status, string(body))
	}

	var runs []models.TestRun
	if err := json.NewDecoder(resp.Body).Decode(&runs); err != nil {
		return nil, fmt.Errorf("failed to decode test runs: %w", err)
	}

	return runs, nil
}

func (c *SupabaseClient) ListTestRunsByProject(projectID string) ([]models.TestRun, error) {
	// 1. Get runs for all SUITES
	suites, err := c.ListTestSuites(projectID)
	if err != nil {
		return nil, err
	}

	var allRuns []models.TestRun
	seenIDs := make(map[string]bool)

	for _, suite := range suites {
		runs, err := c.ListTestRuns(suite.ID) // Queries suite_id=...
		if err != nil {
			continue
		}
		for _, run := range runs {
			if !seenIDs[run.ID] {
				allRuns = append(allRuns, run)
				seenIDs[run.ID] = true
			}
		}
	}

	// 2. Get runs for all SCENARIOS (Autonomous runs)
	scenarios, err := c.ListTestScenarios(projectID)
	if err != nil {
		return allRuns, nil // Return what we have if scenarios fail
	}

	for _, scenario := range scenarios {
		// New helper function or modified query needed here?
		// We can reuse ListTestRuns but we need to query by scenario_id
		// The current ListTestRuns queries "suite_id=eq.X".
		// We need "scenario_id=eq.X".

		endpoint := fmt.Sprintf("test_runs?scenario_id=eq.%s&select=*&order=started_at.desc", scenario.ID)
		resp, err := c.makeRequest("GET", endpoint, nil)
		if err != nil {
			continue
		}
		defer resp.Body.Close()

		if resp.StatusCode == http.StatusOK {
			var runs []models.TestRun
			if err := json.NewDecoder(resp.Body).Decode(&runs); err == nil {
				for _, run := range runs {
					if !seenIDs[run.ID] {
						allRuns = append(allRuns, run)
						seenIDs[run.ID] = true
					}
				}
			}
		}
	}

	// Sort by started_at desc using bubble sort or sort.Slice (need import)
	// For now, let's just return the combined list. The UI usually sorts.
	return allRuns, nil
}

func (c *SupabaseClient) GetTestRun(id string) (*models.TestRun, error) {
	endpoint := fmt.Sprintf("test_runs?id=eq.%s&select=*", id)
	resp, err := c.makeRequest("GET", endpoint, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("failed to get test run: %s - %s", resp.Status, string(body))
	}

	var runs []models.TestRun
	if err := json.NewDecoder(resp.Body).Decode(&runs); err != nil {
		return nil, fmt.Errorf("failed to decode test run: %w", err)
	}

	if len(runs) == 0 {
		return nil, fmt.Errorf("test run not found")
	}

	return &runs[0], nil
}

func (c *SupabaseClient) CreateTestRun(run *models.TestRun) error {
	payload := map[string]interface{}{
		"status":         run.Status,
		"steps_executed": run.StepsExecuted,
	}

	// Support both suite_id and scenario_id
	if run.SuiteID != "" {
		payload["suite_id"] = run.SuiteID
	}
	if run.ScenarioID != "" {
		payload["scenario_id"] = run.ScenarioID
	}
	if run.ErrorMessage != "" {
		payload["error_message"] = run.ErrorMessage
	}
	if run.DurationMs > 0 {
		payload["duration_ms"] = run.DurationMs
	}
	if run.SessionReplay != "" {
		payload["session_replay"] = run.SessionReplay
	}
	if run.ExecutionMode != "" {
		payload["execution_mode"] = run.ExecutionMode
	}
	if run.Environment != "" {
		payload["environment"] = run.Environment
	}
	if run.SessionID != "" {
		payload["session_id"] = run.SessionID
	}
	if run.Results != nil {
		payload["results"] = run.Results
	}

	resp, err := c.makeRequest("POST", "test_runs", payload)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("failed to create test run: %s - %s", resp.Status, string(body))
	}

	var created []models.TestRun
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		return fmt.Errorf("failed to decode created test run: %w", err)
	}

	if len(created) > 0 {
		*run = created[0]
	}

	return nil
}

func (c *SupabaseClient) UpdateTestRun(id string, run *models.TestRun) error {
	payload := map[string]interface{}{}
	if run.Status != "" {
		payload["status"] = run.Status
	}
	if run.StepsExecuted != nil {
		payload["steps_executed"] = run.StepsExecuted
	}
	if run.ErrorMessage != "" {
		payload["error_message"] = run.ErrorMessage
	}
	if run.DurationMs > 0 {
		payload["duration_ms"] = run.DurationMs
	}
	if run.SessionReplay != "" {
		payload["session_replay"] = run.SessionReplay
	}
	if run.CompletedAt != nil {
		payload["completed_at"] = run.CompletedAt
	}
	if run.Results != nil {
		payload["results"] = run.Results
	}

	endpoint := fmt.Sprintf("test_runs?id=eq.%s", id)
	resp, err := c.makeRequest("PATCH", endpoint, payload)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("failed to update test run: %s - %s", resp.Status, string(body))
	}

	return nil
}

// ===== RAG Source Operations =====

func (c *SupabaseClient) ListRAGSources(projectID string) ([]models.RAGSource, error) {
	endpoint := fmt.Sprintf("rag_sources?project_id=eq.%s&select=*&order=created_at.desc", projectID)
	resp, err := c.makeRequest("GET", endpoint, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusNotFound {
			return []models.RAGSource{}, nil
		}
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("failed to list RAG sources: %s - %s", resp.Status, string(body))
	}

	var sources []models.RAGSource
	if err := json.NewDecoder(resp.Body).Decode(&sources); err != nil {
		return nil, fmt.Errorf("failed to decode RAG sources: %w", err)
	}

	return sources, nil
}

func (c *SupabaseClient) GetRAGSource(id string) (*models.RAGSource, error) {
	endpoint := fmt.Sprintf("rag_sources?id=eq.%s&select=*", id)
	resp, err := c.makeRequest("GET", endpoint, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("failed to get RAG source: %s - %s", resp.Status, string(body))
	}

	var sources []models.RAGSource
	if err := json.NewDecoder(resp.Body).Decode(&sources); err != nil {
		return nil, fmt.Errorf("failed to decode RAG source: %w", err)
	}

	if len(sources) == 0 {
		return nil, fmt.Errorf("RAG source not found")
	}

	return &sources[0], nil
}

func (c *SupabaseClient) CreateRAGSource(source *models.RAGSource) error {
	payload := map[string]interface{}{
		"project_id": source.ProjectID,
		"type":       source.Type,
		"name":       source.Name,
	}
	if source.URL != "" {
		payload["url"] = source.URL
	}
	if source.FilePath != "" {
		payload["file_path"] = source.FilePath
	}
	if source.Status != "" {
		payload["status"] = source.Status
	}

	resp, err := c.makeRequest("POST", "rag_sources", payload)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("failed to create RAG source: %s - %s", resp.Status, string(body))
	}

	var created []models.RAGSource
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		return fmt.Errorf("failed to decode created RAG source: %w", err)
	}

	if len(created) > 0 {
		*source = created[0]
	}

	return nil
}

func (c *SupabaseClient) DeleteRAGSource(id string) error {
	endpoint := fmt.Sprintf("rag_sources?id=eq.%s", id)
	resp, err := c.makeRequest("DELETE", endpoint, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("failed to delete RAG source: %s - %s", resp.Status, string(body))
	}

	return nil
}

// ===== Cost Management Operations =====

func (c *SupabaseClient) GetCostMetrics(startDate, endDate string, projectID string) (map[string]interface{}, error) {
	// Build date filter string
	dateParams := ""
	if startDate != "" {
		dateParams += "&started_at=gte." + startDate
	}
	if endDate != "" {
		if len(endDate) == 10 {
			dateParams += "&started_at=lte." + endDate + "T23:59:59"
		} else {
			dateParams += "&started_at=lte." + endDate
		}
	}

	var allRuns []models.TestRun
	seenRunIDs := make(map[string]bool)

	addRuns := func(runs []models.TestRun) {
		for _, run := range runs {
			if !seenRunIDs[run.ID] {
				allRuns = append(allRuns, run)
				seenRunIDs[run.ID] = true
			}
		}
	}

	// Fetch logic depends on scope
	if projectID == "" {
		// Global Scope: Fetch everything
		query := "test_runs?select=id,status,token_usage,steps_executed,started_at" + dateParams + "&order=started_at.desc"

		resp, err := c.makeRequest("GET", query, nil)
		if err == nil {
			defer resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				var runs []models.TestRun
				if err := json.NewDecoder(resp.Body).Decode(&runs); err == nil {
					addRuns(runs)
				}
			}
		}
	} else {
		// Project Scope: Fetch Suites + Scenarios + Orphans

		// 1. Suite Runs
		suiteQuery := "test_runs?select=id,status,token_usage,steps_executed,started_at,test_suites!inner(project_id)&test_suites.project_id=eq." + projectID + dateParams
		if resp, err := c.makeRequest("GET", suiteQuery, nil); err == nil {
			defer resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				var runs []models.TestRun
				if err := json.NewDecoder(resp.Body).Decode(&runs); err == nil {
					addRuns(runs)
				}
			}
		}

		// 2. Scenario Runs
		scenarioQuery := "test_runs?select=id,status,token_usage,steps_executed,started_at,test_scenarios!inner(project_id)&test_scenarios.project_id=eq." + projectID + dateParams
		if resp, err := c.makeRequest("GET", scenarioQuery, nil); err == nil {
			defer resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				var runs []models.TestRun
				if err := json.NewDecoder(resp.Body).Decode(&runs); err == nil {
					addRuns(runs)
				}
			}
		}

		// 3. Orphan/Direct Runs
		orphanQuery := "test_runs?select=id,status,token_usage,steps_executed,started_at&results->>project_id=eq." + projectID + dateParams
		if resp, err := c.makeRequest("GET", orphanQuery, nil); err == nil {
			defer resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				var runs []models.TestRun
				if err := json.NewDecoder(resp.Body).Decode(&runs); err == nil {
					addRuns(runs)
				}
			}
		}
	}

	// Aggregate metrics
	var totalTokens, promptTokens, completionTokens int
	var totalExecutions, totalSteps int

	// Cost constants for Gemini 1.5 Pro (per 1M tokens)
	const (
		InputCostPer1M  = 3.50
		OutputCostPer1M = 10.50
	)
	var totalEstimatedCost float64

	totalExecutions = len(allRuns)

	var executionsWithSteps int

	for _, run := range allRuns {
		if run.TokenUsage != nil {
			totalTokens += run.TokenUsage.TotalTokens
			promptTokens += run.TokenUsage.PromptTokens
			completionTokens += run.TokenUsage.CompletionTokens

			// Calculate cost for this run
			runCost := (float64(run.TokenUsage.PromptTokens)*InputCostPer1M + float64(run.TokenUsage.CompletionTokens)*OutputCostPer1M) / 1_000_000
			totalEstimatedCost += runCost
		}
		// StepsExecuted is a list, count it
		if run.StepsExecuted != nil {
			count := len(run.StepsExecuted)
			if count > 0 {
				totalSteps += count
				executionsWithSteps++
			}
		}
	}

	avgTokensPerTest := 0.0
	if totalExecutions > 0 {
		avgTokensPerTest = float64(totalTokens) / float64(totalExecutions)
	}

	avgStepsPerTest := 0.0
	if executionsWithSteps > 0 {
		avgStepsPerTest = float64(totalSteps) / float64(executionsWithSteps)
	}

	return map[string]interface{}{
		"total_tokens":         totalTokens,
		"prompt_tokens":        promptTokens,
		"completion_tokens":    completionTokens,
		"total_executions":     totalExecutions,
		"avg_tokens_per_test":  avgTokensPerTest,
		"avg_steps_per_test":   avgStepsPerTest,
		"total_estimated_cost": totalEstimatedCost,
		"model_name":           "Gemini 1.5 Pro",
	}, nil
}

// DeleteProjectTestRuns deletes all test runs for a specific project
func (c *SupabaseClient) DeleteProjectTestRuns(projectID string) error {
	var errs []string

	// 1. Delete runs by Suite ID
	// Get all test suites for this project
	suiteQuery := fmt.Sprintf("test_suites?project_id=eq.%s&select=id", projectID)
	suiteResp, err := c.makeRequest("GET", suiteQuery, nil)
	if err == nil && suiteResp.StatusCode == http.StatusOK {
		var suites []struct {
			ID string `json:"id"`
		}
		if err := json.NewDecoder(suiteResp.Body).Decode(&suites); err == nil && len(suites) > 0 {
			var suiteIDs []string
			for _, s := range suites {
				suiteIDs = append(suiteIDs, s.ID)
			}
			// Delete runs
			idsParam := strings.Join(suiteIDs, ",")
			delQuery := fmt.Sprintf("test_runs?suite_id=in.(%s)", idsParam)
			if resp, err := c.makeRequest("DELETE", delQuery, nil); err != nil {
				errs = append(errs, fmt.Sprintf("failed to delete suite runs: %v", err))
			} else {
				resp.Body.Close()
			}
		}
		suiteResp.Body.Close()
	}

	// 2. Delete runs by Scenario ID
	// Get all test scenarios
	scenarioQuery := fmt.Sprintf("test_scenarios?project_id=eq.%s&select=id", projectID)
	scenarioResp, err := c.makeRequest("GET", scenarioQuery, nil)
	if err == nil && scenarioResp.StatusCode == http.StatusOK {
		var scenarios []struct {
			ID string `json:"id"`
		}
		if err := json.NewDecoder(scenarioResp.Body).Decode(&scenarios); err == nil && len(scenarios) > 0 {
			var scenarioIDs []string
			for _, s := range scenarios {
				scenarioIDs = append(scenarioIDs, s.ID)
			}
			// Delete runs
			idsParam := strings.Join(scenarioIDs, ",")
			delQuery := fmt.Sprintf("test_runs?scenario_id=in.(%s)", idsParam)
			if resp, err := c.makeRequest("DELETE", delQuery, nil); err != nil {
				errs = append(errs, fmt.Sprintf("failed to delete scenario runs: %v", err))
			} else {
				resp.Body.Close()
			}
		}
		scenarioResp.Body.Close()
	}

	// 3. Delete runs by Metadata (results->>project_id)
	// This captures autonomous runs or others manually tagged
	orphanQuery := fmt.Sprintf("test_runs?results->>project_id=eq.%s", projectID)
	if resp, err := c.makeRequest("DELETE", orphanQuery, nil); err != nil {
		errs = append(errs, fmt.Sprintf("failed to delete orphan runs: %v", err))
	} else {
		resp.Body.Close()
	}

	if len(errs) > 0 {
		return fmt.Errorf("errors during project history cleanup: %s", strings.Join(errs, "; "))
	}

	return nil
}

// DeleteOrphanTestRuns deletes test runs with no suite, no scenario, and no project_id in results
func (c *SupabaseClient) DeleteOrphanTestRuns() (int64, error) {
	// Identify orphans: suite_id IS NULL, scenario_id IS NULL, and results->project_id IS NULL
	query := "test_runs?select=id&suite_id=is.null&scenario_id=is.null"

	resp, err := c.makeRequest("GET", query, nil)
	if err != nil {
		return 0, fmt.Errorf("failed to fetch potential orphans: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("failed to fetch potential orphans: %s", resp.Status)
	}

	var potentialOrphans []struct {
		ID      string                 `json:"id"`
		Results map[string]interface{} `json:"results"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&potentialOrphans); err != nil {
		return 0, fmt.Errorf("failed to decode potential orphans: %w", err)
	}

	// Filter to true orphans (no project_id in results either)
	var orphanIDs []string
	for _, run := range potentialOrphans {
		if run.Results == nil {
			orphanIDs = append(orphanIDs, run.ID)
			continue
		}
		if projectID, ok := run.Results["project_id"]; !ok || projectID == nil || projectID == "" {
			orphanIDs = append(orphanIDs, run.ID)
		}
	}

	if len(orphanIDs) == 0 {
		return 0, nil
	}

	// Delete in batches
	batchSize := 50
	var deletedCount int64

	for i := 0; i < len(orphanIDs); i += batchSize {
		end := i + batchSize
		if end > len(orphanIDs) {
			end = len(orphanIDs)
		}
		batch := orphanIDs[i:end]

		// Build delete query with IN clause
		deleteQuery := fmt.Sprintf("test_runs?id=in.(%s)", strings.Join(batch, ","))
		delResp, err := c.makeRequest("DELETE", deleteQuery, nil)
		if err != nil {
			fmt.Printf("Error deleting batch of orphans: %v\n", err)
			continue
		}
		delResp.Body.Close()

		deletedCount += int64(len(batch))
	}

	return deletedCount, nil
}
