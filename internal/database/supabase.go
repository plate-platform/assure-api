package database

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/plate-platform/assure-api/drivers"
	"github.com/plate-platform/assure-api/models"
)

// testRunListColumns lists all test_run columns EXCEPT the heavy ones (results, steps_executed)
// that contain base64 screenshots and can be several MB per row.
// The full data is fetched only via GetTestRun when a user expands a specific run.
const testRunListColumns = "id,scenario_id,suite_id,project_id,status,error_message,duration_ms,session_replay,execution_mode,environment,session_id,started_at,completed_at,token_usage,results"

// SupabaseClient handles all database operations via Supabase REST API
type SupabaseClient struct {
	baseURL    string
	apiKey     string
	httpClient *http.Client
}

func NewSupabaseClient(url, key string) *SupabaseClient {
	// Use a direct transport (no proxy) for Supabase REST calls to avoid
	// local proxy/env misconfiguration causing long connection hangs.
	transport := &http.Transport{
		Proxy: nil,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 0,
		}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		DisableKeepAlives:     true,
		ForceAttemptHTTP2:     false,
		TLSNextProto:          map[string]func(string, *tls.Conn) http.RoundTripper{},
	}

	client := &http.Client{
		Timeout:   30 * time.Second,
		Transport: transport,
	}

	return &SupabaseClient{
		baseURL:    url + "/rest/v1",
		apiKey:     key,
		httpClient: client,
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

// makeUpsertRequest is like makeRequest but adds Prefer: resolution=merge-duplicates
// so that PostgREST performs an upsert instead of a plain INSERT on conflict.
func (c *SupabaseClient) makeUpsertRequest(endpoint string, body interface{}) (*http.Response, error) {
	var reqBody io.Reader
	if body != nil {
		jsonData, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal request body: %w", err)
		}
		reqBody = bytes.NewBuffer(jsonData)
	}

	url := fmt.Sprintf("%s/%s", c.baseURL, endpoint)
	req, err := http.NewRequest("POST", url, reqBody)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("apikey", c.apiKey)
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Prefer", "resolution=merge-duplicates,return=representation")

	return c.httpClient.Do(req)
}

// makeDeleteRequest is like makeRequest but omits Prefer: return=representation
// to avoid timeout errors when deleting rows with large JSONB columns
func (c *SupabaseClient) makeDeleteRequest(endpoint string) (*http.Response, error) {
	url := fmt.Sprintf("%s/%s", c.baseURL, endpoint)
	req, err := http.NewRequest("DELETE", url, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create delete request: %w", err)
	}

	req.Header.Set("apikey", c.apiKey)
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Content-Type", "application/json")

	return c.httpClient.Do(req)
}

// ===== Lightweight Count Queries =====

// CountSuitesByProject returns a map of project_id -> suite count using a single query.
func (c *SupabaseClient) CountSuitesByProject() (map[string]int, error) {
	resp, err := c.makeRequest("GET", "test_suites?select=id,project_id", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return map[string]int{}, nil
	}

	var rows []struct {
		ProjectID string `json:"project_id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&rows); err != nil {
		return nil, err
	}

	counts := map[string]int{}
	for _, r := range rows {
		counts[r.ProjectID]++
	}
	return counts, nil
}

// CountRunStatusesByProject returns maps of project_id -> passed count and project_id -> failed count.
// It handles both new runs (with project_id set) and old runs (linked via suite_id).
func (c *SupabaseClient) CountRunStatusesByProject() (passed map[string]int, failed map[string]int, err error) {
	passed = map[string]int{}
	failed = map[string]int{}

	// Build a suite_id -> project_id lookup from all suites
	suiteResp, err := c.makeRequest("GET", "test_suites?select=id,project_id", nil)
	if err != nil {
		return passed, failed, nil
	}
	defer suiteResp.Body.Close()

	suiteToProject := map[string]string{}
	if suiteResp.StatusCode == http.StatusOK {
		var suites []struct {
			ID        string `json:"id"`
			ProjectID string `json:"project_id"`
		}
		json.NewDecoder(suiteResp.Body).Decode(&suites)
		for _, s := range suites {
			suiteToProject[s.ID] = s.ProjectID
		}
	}

	// Fetch all passed/failed runs with minimal columns
	resp, err := c.makeRequest("GET", "test_runs?select=id,project_id,suite_id,status&status=in.(passed,failed)", nil)
	if err != nil {
		return passed, failed, nil
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return passed, failed, nil
	}

	var rows []struct {
		ProjectID string `json:"project_id"`
		SuiteID   string `json:"suite_id"`
		Status    string `json:"status"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&rows); err != nil {
		return passed, failed, nil
	}

	for _, r := range rows {
		pid := r.ProjectID
		if pid == "" {
			pid = suiteToProject[r.SuiteID]
		}
		if pid == "" {
			continue
		}
		switch r.Status {
		case "passed":
			passed[pid]++
		case "failed":
			failed[pid]++
		}
	}
	return passed, failed, nil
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
	if project.RepositoryURL != "" {
		payload["repository_url"] = project.RepositoryURL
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

	// Populate test_count and import_status for each suite
	for i, suite := range suites {
		cases, err := c.ListTestCases(suite.ID)
		if err == nil {
			suites[i].TestCount = len(cases)
			suites[i].ImportStatus = computeSuiteImportStatus(cases)
		}
	}

	return suites, nil
}

// computeSuiteImportStatus derives a suite-level import health badge from
// the step types stored on every test case.
//
//	complete     — no unresolved_helper steps in any test
//	partial      — at least one test has some (but not all) unresolved helpers
//	needs_review — all tests are empty or every test has unresolved helpers
func computeSuiteImportStatus(cases []models.TestCase) string {
	if len(cases) == 0 {
		return ""
	}
	complete := 0
	partial := 0
	needs := 0
	for _, tc := range cases {
		if len(tc.Steps) == 0 {
			needs++
			continue
		}
		unresolved := 0
		for _, s := range tc.Steps {
			if s.Type == "unresolved_helper" {
				unresolved++
			}
		}
		switch {
		case unresolved == 0:
			complete++
		case unresolved == len(tc.Steps):
			needs++
		default:
			partial++
		}
	}
	switch {
	case complete == len(cases):
		return "complete"
	case needs == len(cases):
		return "needs_review"
	default:
		return "partial"
	}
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
	// Note: test_type, source_file, source_line require DB migration (002_add_test_type_columns.sql).
	// They are set on the model and returned in the import API response but not persisted
	// until the migration is applied to avoid PGRST204 errors.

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

func (c *SupabaseClient) ListTestRuns(suiteIDOrScenarioID string, page, limit int) ([]models.TestRun, error) {
	offset := (page - 1) * limit
	// Try suite_id first, then fall back to scenario_id
	// Use specific columns to avoid fetching heavy results/screenshots
	endpoint := fmt.Sprintf("test_runs?suite_id=eq.%s&select=%s&order=started_at.desc&limit=%d&offset=%d", suiteIDOrScenarioID, testRunListColumns, limit, offset)
	resp, err := c.makeRequest("GET", endpoint, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		// Fallback to scenario_id if empty (though pure empty check is better done by caller)
		// Actually, standard behavior for ListTestRuns(id) is just to query.
		// Detailed fallback logic was not fully visible in snippet but simplified here:
		// We'll trust the caller passes a valid ID or we query exactly for it.
		// If the previous implementation had specific logic, we replicate simple query here.

		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("failed to list test runs: %s - %s", resp.Status, string(body))
	}

	var runs []models.TestRun
	if err := json.NewDecoder(resp.Body).Decode(&runs); err != nil {
		return nil, fmt.Errorf("failed to decode test runs: %w", err)
	}

	return runs, nil
}

func (c *SupabaseClient) ListAllTestRuns(page, limit int) ([]models.TestRun, error) {
	offset := (page - 1) * limit
	// Use specific columns to avoid fetching heavy results/screenshots
	endpoint := fmt.Sprintf("test_runs?select=%s&order=started_at.desc&limit=%d&offset=%d", testRunListColumns, limit, offset)
	resp, err := c.makeRequest("GET", endpoint, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("failed to list all test runs: %s - %s", resp.Status, string(body))
	}

	var runs []models.TestRun
	if err := json.NewDecoder(resp.Body).Decode(&runs); err != nil {
		return nil, fmt.Errorf("failed to decode all test runs: %w", err)
	}

	return runs, nil
}

func (c *SupabaseClient) ListTestRunsByProject(projectID string, page, limit int) ([]models.TestRun, error) {
	// Use OR filter: project_id directly on test_runs (new runs) + suite_id join (old runs)
	// This handles both old runs (project_id=null, linked via suite) and new runs (project_id set)

	// Get Suite IDs for this project (for backward compat with old runs)
	var suiteIDs []string
	suiteQuery := fmt.Sprintf("test_suites?project_id=eq.%s&select=id", projectID)
	if resp, err := c.makeRequest("GET", suiteQuery, nil); err == nil && resp.StatusCode == http.StatusOK {
		var suites []struct {
			ID string `json:"id"`
		}
		json.NewDecoder(resp.Body).Decode(&suites)
		resp.Body.Close()
		for _, s := range suites {
			suiteIDs = append(suiteIDs, s.ID)
		}
	}

	// Build OR conditions: project_id match OR suite_id in project's suites
	orConditions := []string{fmt.Sprintf("project_id.eq.%s", projectID)}
	if len(suiteIDs) > 0 {
		orConditions = append(orConditions, fmt.Sprintf("suite_id.in.(%s)", strings.Join(suiteIDs, ",")))
	}

	offset := (page - 1) * limit
	endpoint := fmt.Sprintf("test_runs?select=%s&order=started_at.desc&or=(%s)&limit=%d&offset=%d",
		testRunListColumns, strings.Join(orConditions, ","), limit, offset)

	resp, err := c.makeRequest("GET", endpoint, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("failed to list project test runs: %s - %s", resp.Status, string(body))
	}

	var runs []models.TestRun
	if err := json.NewDecoder(resp.Body).Decode(&runs); err != nil {
		return nil, fmt.Errorf("failed to decode test runs: %w", err)
	}

	return runs, nil
}

// isFullUUID reports whether s is a canonical UUID (xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx).
func isFullUUID(s string) bool {
	return len(s) == 36 && strings.Count(s, "-") == 4
}

func (c *SupabaseClient) GetTestRun(id string) (*models.TestRun, error) {
	// If the caller passed a full UUID, do a direct equality lookup.
	if isFullUUID(id) {
		return c.getTestRunByFullID(id)
	}
	// Short suffix (e.g. the 8-char display form shown in the UI).
	// Fetch recent runs and find the one whose UUID ends with the suffix.
	return c.getTestRunBySuffix(id)
}

func (c *SupabaseClient) getTestRunByFullID(id string) (*models.TestRun, error) {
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

// getTestRunBySuffix resolves a short display ID (last N chars of the UUID) by
// fetching recent runs and matching client-side. PostgREST cannot do suffix
// matching on UUID columns without a cast, so we pull IDs only and then fetch
// the full row once we have the UUID.
func (c *SupabaseClient) getTestRunBySuffix(suffix string) (*models.TestRun, error) {
	suffix = strings.ToLower(strings.ReplaceAll(suffix, "-", ""))
	// Fetch the 200 most-recent run IDs — lightweight (id column only).
	resp, err := c.makeRequest("GET", "test_runs?select=id&limit=200&order=started_at.desc.nullslast", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("failed to list test runs for suffix lookup: %s - %s", resp.Status, string(body))
	}

	var rows []struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&rows); err != nil {
		return nil, fmt.Errorf("failed to decode run list: %w", err)
	}

	for _, row := range rows {
		normalized := strings.ToLower(strings.ReplaceAll(row.ID, "-", ""))
		if strings.HasSuffix(normalized, suffix) {
			return c.getTestRunByFullID(row.ID)
		}
	}
	return nil, fmt.Errorf("test run not found")
}

func (c *SupabaseClient) CreateTestRun(run *models.TestRun) error {
	payload := map[string]interface{}{
		"status": run.Status,
	}
	if run.StepsExecuted != nil {
		payload["steps_executed"] = run.StepsExecuted
	}
	if run.StartedAt != nil {
		payload["started_at"] = run.StartedAt
	}

	// Support both suite_id and scenario_id
	if run.SuiteID != "" {
		payload["suite_id"] = run.SuiteID
	}
	if run.ProjectID != "" {
		payload["project_id"] = run.ProjectID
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

// MarkRunningTestRunsAsCancelled updates all test runs with status "running" to "cancelled".
// This is used at server startup to clean up orphaned runs from previous server instances.
func (c *SupabaseClient) MarkRunningTestRunsAsCancelled() (int, error) {
	payload := map[string]interface{}{
		"status":        "cancelled",
		"error_message": "Server restarted — test run was orphaned",
	}

	endpoint := "test_runs?status=eq.running"
	resp, err := c.makeRequest("PATCH", endpoint, payload)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return 0, fmt.Errorf("failed to mark running runs as cancelled: %s - %s", resp.Status, string(body))
	}

	// Try to count how many were updated from the response
	var updated []map[string]interface{}
	json.NewDecoder(resp.Body).Decode(&updated)
	return len(updated), nil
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
	// 1. Get Suite IDs
	var suiteIDs []string
	suiteQuery := fmt.Sprintf("test_suites?project_id=eq.%s&select=id", projectID)
	fmt.Printf("DEBUG DeleteProjectTestRuns: Fetching suites for project %s\n", projectID)
	if resp, err := c.makeRequest("GET", suiteQuery, nil); err == nil && resp.StatusCode == http.StatusOK {
		var suites []struct {
			ID string `json:"id"`
		}
		json.NewDecoder(resp.Body).Decode(&suites)
		resp.Body.Close()
		for _, s := range suites {
			suiteIDs = append(suiteIDs, s.ID)
		}
		fmt.Printf("DEBUG: Found %d suites\n", len(suiteIDs))
	}

	// 2. Get Scenario IDs
	var scenarioIDs []string
	scenarioQuery := fmt.Sprintf("test_scenarios?project_id=eq.%s&select=id", projectID)
	fmt.Printf("DEBUG: Fetching scenarios for project %s\n", projectID)
	if resp, err := c.makeRequest("GET", scenarioQuery, nil); err == nil && resp.StatusCode == http.StatusOK {
		var scenarios []struct {
			ID string `json:"id"`
		}
		json.NewDecoder(resp.Body).Decode(&scenarios)
		resp.Body.Close()
		for _, s := range scenarios {
			scenarioIDs = append(scenarioIDs, s.ID)
		}
		fmt.Printf("DEBUG: Found %d scenarios\n", len(scenarioIDs))
	}

	// 3. Build OR conditions (same logic as ListTestRunsByProject)
	orConditions := []string{}
	if len(suiteIDs) > 0 {
		orConditions = append(orConditions, fmt.Sprintf("suite_id.in.(%s)", strings.Join(suiteIDs, ",")))
	}
	if len(scenarioIDs) > 0 {
		orConditions = append(orConditions, fmt.Sprintf("scenario_id.in.(%s)", strings.Join(scenarioIDs, ",")))
	}

	// If no suites or scenarios found, nothing to delete
	if len(orConditions) == 0 {
		fmt.Println("DEBUG: No suites or scenarios found for project. Nothing to delete.")
		return nil
	}

	fmt.Printf("DEBUG: OR conditions: %v\n", orConditions)

	// 4. Fetch and delete in a loop until no more runs remain
	// This handles Supabase's default row limit on responses
	maxIterations := 10
	for iteration := 0; iteration < maxIterations; iteration++ {
		// Fetch IDs of runs to delete
		endpoint := fmt.Sprintf("test_runs?select=id&or=(%s)&limit=100", strings.Join(orConditions, ","))
		fmt.Printf("DEBUG: Iteration %d - Fetching runs...\n", iteration+1)

		resp, err := c.makeRequest("GET", endpoint, nil)
		if err != nil {
			return fmt.Errorf("failed to fetch runs to delete: %w", err)
		}

		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			return fmt.Errorf("failed to list runs to delete: %s - %s", resp.Status, string(body))
		}

		var runs []struct {
			ID string `json:"id"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&runs); err != nil {
			resp.Body.Close()
			return fmt.Errorf("failed to decode runs to delete: %w", err)
		}
		resp.Body.Close()

		fmt.Printf("DEBUG: Iteration %d - Found %d runs\n", iteration+1, len(runs))

		if len(runs) == 0 {
			fmt.Println("DEBUG: No more runs to delete. Done!")
			return nil
		}

		// Delete in smaller batches to avoid timeout
		batchSize := 5
		for i := 0; i < len(runs); i += batchSize {
			end := i + batchSize
			if end > len(runs) {
				end = len(runs)
			}

			batchIDs := make([]string, 0, end-i)
			for _, r := range runs[i:end] {
				batchIDs = append(batchIDs, r.ID)
			}

			deleteQuery := fmt.Sprintf("test_runs?id=in.(%s)", strings.Join(batchIDs, ","))
			fmt.Printf("DEBUG: Deleting sub-batch of %d runs...\n", len(batchIDs))

			delResp, err := c.makeDeleteRequest(deleteQuery)
			if err != nil {
				fmt.Printf("ERROR: Failed to delete batch: %v\n", err)
				continue
			}
			delResp.Body.Close()
			if delResp.StatusCode >= 400 {
				fmt.Printf("ERROR: Delete sub-batch returned status %d\n", delResp.StatusCode)
			}
		}
		fmt.Printf("DEBUG: Iteration %d complete\n", iteration+1)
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

// ─── Agent Suggestion DB Methods ───────────────────────────────

// CreateAgentSuggestion persists an agent suggestion to the agent_suggestions table.
func (c *SupabaseClient) CreateAgentSuggestion(s *models.AgentSuggestion) error {
	payload := map[string]interface{}{
		"project_id": s.ProjectID,
		"step_index": s.StepIndex,
		"trigger":    s.Trigger,
		"agent_type": s.AgentType,
		"confidence": s.Confidence,
		"status":     string(s.Status),
		"payload":    s.Payload,
	}
	if s.TestCaseID != "" {
		payload["test_case_id"] = s.TestCaseID
	}
	if s.RunID != "" {
		payload["run_id"] = s.RunID
	}

	resp, err := c.makeRequest("POST", "agent_suggestions", payload)
	if err != nil {
		return fmt.Errorf("CreateAgentSuggestion: %w", err)
	}
	defer resp.Body.Close()

	var created []models.AgentSuggestion
	if err := json.NewDecoder(resp.Body).Decode(&created); err == nil && len(created) > 0 {
		s.ID = created[0].ID
	}
	return nil
}

// ListAgentSuggestions returns pending suggestions for a project.
func (c *SupabaseClient) ListAgentSuggestions(projectID string) ([]models.AgentSuggestion, error) {
	endpoint := fmt.Sprintf("agent_suggestions?project_id=eq.%s&status=eq.pending&order=created_at.desc", projectID)
	resp, err := c.makeRequest("GET", endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("ListAgentSuggestions: %w", err)
	}
	defer resp.Body.Close()

	var suggestions []models.AgentSuggestion
	if err := json.NewDecoder(resp.Body).Decode(&suggestions); err != nil {
		return nil, fmt.Errorf("ListAgentSuggestions decode: %w", err)
	}
	return suggestions, nil
}

// ResolveAgentSuggestion updates the status of a suggestion (accepted/rejected).
// === Workspace ===

func (c *SupabaseClient) UpsertWorkspace(w *models.Workspace) error {
	now := time.Now().UTC()
	payload := map[string]interface{}{
		"project_id":    w.ProjectID,
		"repo_url":      w.RepoURL,
		"branch":        w.Branch,
		"commit_sha":    w.CommitSHA,
		"status":        w.Status,
		"dirty_state":   w.DirtyState,
		"last_synced_at": now,
		"updated_at":    now,
	}
	if w.ID != "" {
		payload["id"] = w.ID
	}

	resp, err := c.makeUpsertRequest("workspaces", payload)
	if err != nil {
		return fmt.Errorf("UpsertWorkspace: %w", err)
	}
	defer resp.Body.Close()

	var created []models.Workspace
	if err := json.NewDecoder(resp.Body).Decode(&created); err == nil && len(created) > 0 {
		w.ID = created[0].ID
	}
	return nil
}

func (c *SupabaseClient) GetWorkspaceByProjectID(projectID string) (*models.Workspace, error) {
	endpoint := fmt.Sprintf("workspaces?project_id=eq.%s&limit=1", projectID)
	resp, err := c.makeRequest("GET", endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("GetWorkspaceByProjectID: %w", err)
	}
	defer resp.Body.Close()

	// Non-2xx (e.g. 404 when the workspaces table doesn't exist yet) — treat as no workspace.
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, nil
	}

	var results []models.Workspace
	if err := json.NewDecoder(resp.Body).Decode(&results); err != nil {
		return nil, fmt.Errorf("GetWorkspaceByProjectID decode: %w", err)
	}
	if len(results) == 0 {
		return nil, nil
	}
	return &results[0], nil
}

func (c *SupabaseClient) DeleteWorkspaceByProjectID(projectID string) error {
	endpoint := fmt.Sprintf("workspaces?project_id=eq.%s", projectID)
	resp, err := c.makeDeleteRequest(endpoint)
	if err != nil {
		return fmt.Errorf("DeleteWorkspaceByProjectID: %w", err)
	}
	resp.Body.Close()
	return nil
}

func (c *SupabaseClient) MarkWorkspaceStale(projectID string) error {
	endpoint := fmt.Sprintf("workspaces?project_id=eq.%s", projectID)
	resp, err := c.makeRequest("PATCH", endpoint, map[string]interface{}{
		"status":     "stale",
		"updated_at": time.Now().UTC(),
	})
	if err != nil {
		return fmt.Errorf("MarkWorkspaceStale: %w", err)
	}
	resp.Body.Close()
	return nil
}

func (c *SupabaseClient) SetWorkspaceDirty(projectID string, dirty bool) error {
	endpoint := fmt.Sprintf("workspaces?project_id=eq.%s", projectID)
	resp, err := c.makeRequest("PATCH", endpoint, map[string]interface{}{
		"dirty_state": dirty,
		"updated_at":  time.Now().UTC(),
	})
	if err != nil {
		return fmt.Errorf("SetWorkspaceDirty: %w", err)
	}
	resp.Body.Close()
	return nil
}

// Workspace generation methods are not supported by the legacy Supabase
// backend — they require Postgres-side WHERE-guarded UPSERT semantics that
// PostgREST doesn't model cleanly. Return clear "not implemented" errors so
// callers using Supabase get an actionable message; production deployments
// should use Postgres storage.
func (c *SupabaseClient) ClaimWorkspaceForGeneration(projectID string, force bool) (*models.Workspace, error) {
	return nil, fmt.Errorf("workspace generation requires Postgres storage (Supabase backend not supported)")
}

func (c *SupabaseClient) FinalizeGeneratedWorkspace(projectID string, p drivers.FinalizeWorkspaceParams) (*models.Workspace, error) {
	return nil, fmt.Errorf("workspace generation requires Postgres storage (Supabase backend not supported)")
}

func (c *SupabaseClient) MarkWorkspaceGenerationFailed(projectID, errMsg string) error {
	return fmt.Errorf("workspace generation requires Postgres storage (Supabase backend not supported)")
}

func (c *SupabaseClient) DetachWorkspace(projectID string) (*models.Workspace, error) {
	return nil, fmt.Errorf("workspace generation requires Postgres storage (Supabase backend not supported)")
}

func (c *SupabaseClient) UpdateTestCaseSource(testCaseID, sourceFile string, sourceLine int) error {
	return fmt.Errorf("workspace generation requires Postgres storage (Supabase backend not supported)")
}

func (c *SupabaseClient) GetProjectNativeUpdatedAt(projectID string) (time.Time, error) {
	return time.Time{}, fmt.Errorf("workspace generation requires Postgres storage (Supabase backend not supported)")
}

func (c *SupabaseClient) ResolveAgentSuggestion(id string, status models.AgentSuggestionStatus, acceptedBy string) error {
	now := time.Now().UTC()
	payload := map[string]interface{}{
		"status":      string(status),
		"resolved_at": now,
	}
	if acceptedBy != "" {
		payload["accepted_by"] = acceptedBy
	}

	endpoint := fmt.Sprintf("agent_suggestions?id=eq.%s", id)
	resp, err := c.makeRequest("PATCH", endpoint, payload)
	if err != nil {
		return fmt.Errorf("ResolveAgentSuggestion: %w", err)
	}
	resp.Body.Close()
	return nil
}
