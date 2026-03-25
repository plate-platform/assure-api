package parser

import (
	"testing"

	"github.com/plate-platform/assure-api/internal/models"
)

func TestDetectTestData_APIRequestBody(t *testing.T) {
	script := `
import { test, expect } from '@playwright/test';

test.use({
  baseURL: 'https://api.example.com',
  extraHTTPHeaders: {
    'Authorization': 'Bearer test-token-123',
    'Content-Type': 'application/json'
  }
});

test('create user', async ({ request }) => {
  const response = await request.post('/api/users', {
    data: { name: 'John Doe', email: 'john@example.com', age: 25 }
  });
  expect(response.ok()).toBeTruthy();
  expect(response.status()).toBe(201);
});
`
	suites, err := ParsePlaywrightScript(script, "api-test.spec.ts")
	if err != nil {
		t.Fatalf("parse error: %v", err)
	}
	if len(suites) == 0 {
		t.Fatal("no suites parsed")
	}

	data := suites[0].DetectedData
	if len(data) == 0 {
		t.Fatal("no test data detected")
	}

	// Should detect: BASE_URL, Authorization header, Content-Type header,
	// name/email/age body fields, expected status
	found := make(map[string]models.DetectedTestData)
	for _, d := range data {
		found[d.Category+":"+d.Name] = d
	}

	// Check BASE_URL
	if d, ok := found["runtime_config:BASE_URL"]; !ok {
		t.Error("expected BASE_URL in runtime_config")
	} else {
		if d.Value != "https://api.example.com" {
			t.Errorf("BASE_URL value = %q, want %q", d.Value, "https://api.example.com")
		}
		if d.Confidence != "high" {
			t.Errorf("BASE_URL confidence = %q, want high", d.Confidence)
		}
	}

	// Check Authorization header (should be runtime_config)
	if d, ok := found["runtime_config:Authorization"]; !ok {
		t.Error("expected Authorization in runtime_config")
	} else if d.Usage != "header" {
		t.Errorf("Authorization usage = %q, want header", d.Usage)
	}

	// Check body fields
	if d, ok := found["test_input:name"]; !ok {
		t.Error("expected name in test_input")
	} else {
		if d.Value != "John Doe" {
			t.Errorf("name value = %q, want %q", d.Value, "John Doe")
		}
		if d.Usage != "request_body" {
			t.Errorf("name usage = %q, want request_body", d.Usage)
		}
	}

	if d, ok := found["test_input:email"]; !ok {
		t.Error("expected email in test_input")
	} else if d.Value != "john@example.com" {
		t.Errorf("email value = %q, want %q", d.Value, "john@example.com")
	}
}

func TestDetectTestData_ProcessEnvReferences(t *testing.T) {
	script := `
import { test, expect } from '@playwright/test';

const API_KEY = process.env.API_KEY;
const baseUrl = process.env['BASE_URL'] || 'http://localhost:3000';

test('authenticated request', async ({ request }) => {
  const response = await request.get('/api/data', {
    headers: { 'X-API-Key': process.env.SECRET_TOKEN }
  });
  expect(response.ok()).toBeTruthy();
});
`
	suites, err := ParsePlaywrightScript(script, "env-test.spec.ts")
	if err != nil {
		t.Fatalf("parse error: %v", err)
	}

	data := suites[0].DetectedData
	envVars := make(map[string]models.DetectedTestData)
	for _, d := range data {
		if d.Source == "env_reference" {
			envVars[d.Name] = d
		}
	}

	// Should detect: API_KEY, BASE_URL, SECRET_TOKEN
	for _, name := range []string{"API_KEY", "BASE_URL", "SECRET_TOKEN"} {
		if d, ok := envVars[name]; !ok {
			t.Errorf("expected env var %s to be detected", name)
		} else {
			if d.Category != "runtime_config" {
				t.Errorf("%s category = %q, want runtime_config", name, d.Category)
			}
			if d.Confidence != "high" {
				t.Errorf("%s confidence = %q, want high", name, d.Confidence)
			}
			if d.Resolved {
				t.Errorf("%s should not be resolved", name)
			}
		}
	}
}

func TestDetectTestData_Constants(t *testing.T) {
	script := `
import { test, expect } from '@playwright/test';

const TODO_ITEMS = ['Buy groceries', 'Clean house', 'Walk dog'];
const BASE_API_URL = 'https://api.example.com/v1';
const USERNAME = 'testuser';
const PASSWORD = 'secret123';

test('add todos', async ({ page }) => {
  await page.goto('/');
  for (const item of TODO_ITEMS) {
    await page.getByPlaceholder('What needs to be done?').fill(item);
    await page.getByPlaceholder('What needs to be done?').press('Enter');
  }
  await expect(page.getByTestId('todo-count')).toHaveText('3 items left');
});
`
	suites, err := ParsePlaywrightScript(script, "constants-test.spec.ts")
	if err != nil {
		t.Fatalf("parse error: %v", err)
	}

	data := suites[0].DetectedData
	found := make(map[string]models.DetectedTestData)
	for _, d := range data {
		found[d.Name] = d
	}

	// TODO_ITEMS should be test_input (array)
	if d, ok := found["TODO_ITEMS"]; !ok {
		t.Error("expected TODO_ITEMS constant")
	} else {
		if d.Category != "test_input" {
			t.Errorf("TODO_ITEMS category = %q, want test_input", d.Category)
		}
		if d.Source != "const_declaration" {
			t.Errorf("TODO_ITEMS source = %q, want const_declaration", d.Source)
		}
	}

	// BASE_API_URL should be runtime_config (contains 'url')
	if d, ok := found["BASE_API_URL"]; !ok {
		t.Error("expected BASE_API_URL constant")
	} else if d.Category != "runtime_config" {
		t.Errorf("BASE_API_URL category = %q, want runtime_config", d.Category)
	}

	// PASSWORD should be runtime_config (auth-related)
	if d, ok := found["PASSWORD"]; !ok {
		t.Error("expected PASSWORD constant")
	} else if d.Category != "runtime_config" {
		t.Errorf("PASSWORD category = %q, want runtime_config", d.Category)
	}
}

func TestDetectTestData_FillData(t *testing.T) {
	script := `
import { test, expect } from '@playwright/test';

test('fill login form', async ({ page }) => {
  await page.goto('/login');
  await page.fill('#username', 'admin@test.com');
  await page.fill('#password', 'testpass123');
  await page.click('button[type="submit"]');
  await expect(page).toHaveURL('/dashboard');
});
`
	suites, err := ParsePlaywrightScript(script, "fill-test.spec.ts")
	if err != nil {
		t.Fatalf("parse error: %v", err)
	}

	data := suites[0].DetectedData
	uiInputs := []models.DetectedTestData{}
	for _, d := range data {
		if d.Category == "ui_input" {
			uiInputs = append(uiInputs, d)
		}
	}

	if len(uiInputs) < 2 {
		t.Errorf("expected at least 2 UI inputs, got %d", len(uiInputs))
	}

	// Check that fill values were captured
	for _, d := range uiInputs {
		if d.Usage != "page_fill" {
			t.Errorf("UI input usage = %q, want page_fill", d.Usage)
		}
		if d.Confidence != "high" {
			t.Errorf("UI input confidence = %q, want high", d.Confidence)
		}
	}
}

func TestDetectTestData_Assertions(t *testing.T) {
	script := `
import { test, expect } from '@playwright/test';

test('check page title', async ({ page }) => {
  await page.goto('/');
  await expect(page).toHaveTitle('My App');
  await expect(page).toHaveURL('https://example.com/');
  await expect(page.getByText('Welcome')).toBeVisible();
});
`
	suites, err := ParsePlaywrightScript(script, "assert-test.spec.ts")
	if err != nil {
		t.Fatalf("parse error: %v", err)
	}

	data := suites[0].DetectedData
	assertData := []models.DetectedTestData{}
	for _, d := range data {
		if d.Category == "expected_output" {
			assertData = append(assertData, d)
		}
	}

	if len(assertData) == 0 {
		t.Error("expected assertion data to be detected")
	}

	for _, d := range assertData {
		if d.Usage != "assertion" {
			t.Errorf("assertion usage = %q, want assertion", d.Usage)
		}
	}
}

func TestDetectTestData_HelperCalls(t *testing.T) {
	script := `
import { test, expect } from '@playwright/test';

test('with generated data', async ({ request }) => {
  const userData = await createTestUser();
  const response = await request.post('/api/users', {
    data: userData
  });
  expect(response.ok()).toBeTruthy();
});
`
	suites, err := ParsePlaywrightScript(script, "helper-test.spec.ts")
	if err != nil {
		t.Fatalf("parse error: %v", err)
	}

	data := suites[0].DetectedData
	var helperItems []models.DetectedTestData
	for _, d := range data {
		if d.Source == "helper_call" {
			helperItems = append(helperItems, d)
		}
	}

	if len(helperItems) == 0 {
		t.Error("expected helper call detection")
	}

	for _, d := range helperItems {
		if d.Confidence != "low" {
			t.Errorf("helper call confidence = %q, want low", d.Confidence)
		}
		if d.Resolved {
			t.Error("helper call should not be resolved")
		}
	}
}

func TestDetectTestData_TemplateVars(t *testing.T) {
	script := `
import { test, expect } from '@playwright/test';

test('template var in URL', async ({ request }) => {
  const response = await request.get('/api/users/${USER_ID}/profile');
  expect(response.ok()).toBeTruthy();
});
`
	// Note: template var won't resolve to a const, so it stays as ${USER_ID}
	suites, err := ParsePlaywrightScript(script, "template-test.spec.ts")
	if err != nil {
		t.Fatalf("parse error: %v", err)
	}

	data := suites[0].DetectedData
	for _, d := range data {
		if d.Name == "USER_ID" {
			if d.Category != "runtime_config" {
				t.Errorf("USER_ID category = %q, want runtime_config", d.Category)
			}
			if d.Resolved {
				t.Error("USER_ID should not be resolved")
			}
			return
		}
	}
	t.Error("expected USER_ID template variable to be detected")
}

func TestDetectTestData_MixedScenario(t *testing.T) {
	script := `
import { test, expect } from '@playwright/test';

const API_VERSION = 'v2';
const API_TOKEN = process.env.API_TOKEN;

test.use({
  baseURL: 'https://api.staging.example.com',
  extraHTTPHeaders: {
    'Authorization': 'Bearer ${API_TOKEN}',
    'Accept': 'application/json'
  }
});

test('full CRUD flow', async ({ request }) => {
  // Create
  const createResp = await request.post('/api/items', {
    data: { title: 'Test Item', description: 'A test description', priority: 'high' }
  });
  expect(createResp.status()).toBe(201);

  // Read
  const listResp = await request.get('/api/items');
  expect(listResp.ok()).toBeTruthy();
});
`
	suites, err := ParsePlaywrightScript(script, "mixed-test.spec.ts")
	if err != nil {
		t.Fatalf("parse error: %v", err)
	}

	data := suites[0].DetectedData

	categories := make(map[string]int)
	for _, d := range data {
		categories[d.Category]++
	}

	// Should have runtime_config (BASE_URL, API_TOKEN env, Authorization header, API_VERSION with url-like)
	if categories["runtime_config"] == 0 {
		t.Error("expected runtime_config items")
	}

	// Should have test_input (body fields: title, description, priority)
	if categories["test_input"] == 0 {
		t.Error("expected test_input items")
	}

	// Should have expected_output (status assertions)
	if categories["expected_output"] == 0 {
		t.Error("expected expected_output items")
	}
}

func TestAggregateTestData(t *testing.T) {
	suites := []ParsedSuite{
		{
			Name:       "Suite A",
			SourceFile: "a.spec.ts",
			TestCases: []ParsedTestCase{
				{Name: "test 1", Steps: []models.TestStep{{Type: "fill", Value: "hello"}}},
			},
			DetectedData: []models.DetectedTestData{
				{Name: "email", Value: "test@example.com", Category: "test_input", Usage: "request_body", Confidence: "high"},
				{Name: "API_KEY", Category: "runtime_config", Usage: "env_var", Confidence: "high"},
			},
		},
		{
			Name:       "Suite B",
			SourceFile: "b.spec.ts",
			TestCases: []ParsedTestCase{
				{Name: "test 2", Steps: []models.TestStep{{Type: "api", Value: `{ email: "test@example.com" }`}}},
			},
			DetectedData: []models.DetectedTestData{
				{Name: "email", Value: "test@example.com", Category: "test_input", Usage: "request_body", Confidence: "high"},
				{Name: "BASE_URL", Value: "https://api.example.com", Category: "runtime_config", Usage: "base_url", Confidence: "high"},
			},
		},
	}

	allData := make([][]models.DetectedTestData, len(suites))
	for i, s := range suites {
		allData[i] = s.DetectedData
	}
	result := AggregateTestData(allData, suites)

	if result == nil {
		t.Fatal("expected non-nil result")
	}

	// Should deduplicate: email appears in both suites
	emailCount := 0
	for _, item := range result.Items {
		if item.Name == "email" {
			emailCount++
		}
	}
	if emailCount != 1 {
		t.Errorf("expected 1 deduplicated email, got %d", emailCount)
	}

	// Summary should have correct counts
	if result.Summary.TotalItems != 3 { // email, API_KEY, BASE_URL
		t.Errorf("summary total = %d, want 3", result.Summary.TotalItems)
	}
	if result.Summary.RuntimeConfig != 2 {
		t.Errorf("summary runtime_config = %d, want 2", result.Summary.RuntimeConfig)
	}
	if result.Summary.TestInputs != 1 {
		t.Errorf("summary test_inputs = %d, want 1", result.Summary.TestInputs)
	}
}

func TestParseJSObjectFields(t *testing.T) {
	tests := []struct {
		input string
		want  map[string]string
	}{
		{
			input: `{ name: 'John', email: "test@example.com", age: 25 }`,
			want:  map[string]string{"name": "John", "email": "test@example.com", "age": "25"},
		},
		{
			input: `{ "title": "Test Item", description: 'A description' }`,
			want:  map[string]string{"title": "Test Item", "description": "A description"},
		},
		{
			input: `{}`,
			want:  map[string]string{},
		},
	}

	for _, tt := range tests {
		fields := parseJSObjectFields(tt.input)
		for key, wantVal := range tt.want {
			if gotVal, ok := fields[key]; !ok {
				t.Errorf("parseJSObjectFields(%q): missing key %q", tt.input, key)
			} else if gotVal != wantVal {
				t.Errorf("parseJSObjectFields(%q)[%q] = %q, want %q", tt.input, key, gotVal, wantVal)
			}
		}
	}
}

func TestInferFieldName(t *testing.T) {
	tests := []struct {
		selector string
		target   string
		want     string
	}{
		{`[data-testid="email-input"]`, "", "email_input"},
		{`#password`, "", "password"},
		{`[name="username"]`, "", "username"},
		{`[placeholder="Enter email"]`, "", "enter_email"},
		{"", "Email Address", "email_address"},
		{"", "", "input_value"},
	}

	for _, tt := range tests {
		got := inferFieldName(tt.selector, tt.target)
		if got != tt.want {
			t.Errorf("inferFieldName(%q, %q) = %q, want %q", tt.selector, tt.target, got, tt.want)
		}
	}
}

func TestClassifyConstantCategory(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  string
	}{
		{"BASE_URL", "https://example.com", "runtime_config"},
		{"API_TOKEN", "abc123", "runtime_config"},
		{"PASSWORD", "secret", "runtime_config"},
		{"TODO_ITEMS", "groceries", "test_input"},
		{"USERNAME", "admin", "test_input"},
		{"SOME_URL", "http://api.dev", "runtime_config"},
	}

	for _, tt := range tests {
		got := classifyConstantCategory(tt.name, tt.value)
		if got != tt.want {
			t.Errorf("classifyConstantCategory(%q, %q) = %q, want %q", tt.name, tt.value, got, tt.want)
		}
	}
}

func TestLooksLikeDataFactory(t *testing.T) {
	positives := []string{"createUser", "generateTestData", "buildPayload", "makeOrder", "getUserData", "fetchData", "loadFixture", "seedDatabase", "setupTestEnv", "initData", "preparePayment", "userFactory"}
	for _, name := range positives {
		if !looksLikeDataFactory(name) {
			t.Errorf("looksLikeDataFactory(%q) = false, want true", name)
		}
	}

	negatives := []string{"page", "expect", "test", "console", "document", "window"}
	for _, name := range negatives {
		if looksLikeDataFactory(name) {
			t.Errorf("looksLikeDataFactory(%q) = true, want false", name)
		}
	}
}

func TestDetectTestData_FixtureExtend(t *testing.T) {
	script := `
import { test as base, expect } from '@playwright/test';

type MyFixtures = {
  adminPage: Page;
  userPage: Page;
};

const test = base.extend<MyFixtures>({
  adminPage: async ({ browser }, use) => {
    const page = await browser.newPage();
    await page.goto('/admin');
    await use(page);
  },
});

test('admin dashboard', async ({ adminPage }) => {
  await expect(adminPage.getByText('Dashboard')).toBeVisible();
});
`
	suites, err := ParsePlaywrightScript(script, "fixture-test.spec.ts")
	if err != nil {
		t.Fatalf("parse error: %v", err)
	}

	data := suites[0].DetectedData
	for _, d := range data {
		if d.Name == "_fixtures" && d.Source == "helper_call" {
			if d.Confidence != "low" {
				t.Errorf("fixture confidence = %q, want low", d.Confidence)
			}
			return
		}
	}
	t.Error("expected _fixtures detection for test.extend<>")
}
