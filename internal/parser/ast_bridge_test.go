package parser

import (
	"testing"
)

// TestRunASTParser tests the Node.js AST parser bridge end-to-end.
func TestRunASTParser(t *testing.T) {
	script := `
import { test, expect } from '@playwright/test';

const API_BASE = 'https://api.github.com';

test.use({
  baseURL: 'https://api.github.com',
  extraHTTPHeaders: {
    'Authorization': ` + "`Bearer ${process.env.GITHUB_TOKEN}`" + `,
    'Accept': 'application/vnd.github.v3+json',
  },
});

test.describe('GitHub API', () => {
  test('should list repos', async ({ request }) => {
    const resp = await request.get('/user/repos');
    expect(resp.status()).toBe(200);
  });
});
`
	result, err := RunASTParser(script, "github-api.spec.ts")
	if err != nil {
		t.Fatalf("RunASTParser failed: %v", err)
	}

	if result.Filename != "github-api.spec.ts" {
		t.Errorf("Filename = %q, want github-api.spec.ts", result.Filename)
	}

	// Should detect the constant
	if len(result.Constants) == 0 {
		t.Error("Expected at least one constant (API_BASE)")
	}
	found := false
	for _, c := range result.Constants {
		if c.Name == "API_BASE" {
			found = true
			if c.Value != "https://api.github.com" {
				t.Errorf("API_BASE value = %v, want https://api.github.com", c.Value)
			}
		}
	}
	if !found {
		t.Error("Constant API_BASE not found")
	}

	// Should detect the env ref
	if len(result.EnvRefs) == 0 {
		t.Error("Expected at least one env ref (GITHUB_TOKEN)")
	}
	foundEnv := false
	for _, ref := range result.EnvRefs {
		if ref.Name == "GITHUB_TOKEN" {
			foundEnv = true
		}
	}
	if !foundEnv {
		t.Error("Env ref GITHUB_TOKEN not found")
	}

	// Should detect test.use config
	if result.TestUseConfig.BaseURL != "https://api.github.com" {
		t.Errorf("TestUseConfig.BaseURL = %q, want https://api.github.com", result.TestUseConfig.BaseURL)
	}

	// Should have at least one suite with one test
	if len(result.Suites) == 0 {
		t.Fatal("Expected at least one suite")
	}
	if len(result.Suites[0].Tests) == 0 {
		t.Fatal("Expected at least one test in the suite")
	}
	if result.Suites[0].Name != "GitHub API" {
		t.Errorf("Suite name = %q, want 'GitHub API'", result.Suites[0].Name)
	}
}

// TestAST_DynamicPatterns verifies detection of Date.now(), faker, uuid, etc.
func TestAST_DynamicPatterns(t *testing.T) {
	script := `
import { test, expect } from '@playwright/test';
import { faker } from '@faker-js/faker';
import { v4 as uuidv4 } from 'uuid';

test('dynamic data', async ({ request }) => {
  const id = uuidv4();
  const ts = Date.now();
  const email = faker.internet.email();
  const num = Math.random();
  await request.post('/api/users', {
    data: { id, ts, email, num }
  });
});
`
	result, err := RunASTParser(script, "dynamic.spec.ts")
	if err != nil {
		t.Fatalf("RunASTParser failed: %v", err)
	}

	expectedPatterns := map[string]bool{
		"timestamp": false,
		"uuid":      false,
		"faker":     false,
		"random":    false,
	}

	for _, dp := range result.DynamicPatterns {
		if _, ok := expectedPatterns[dp.Type]; ok {
			expectedPatterns[dp.Type] = true
		}
	}

	for ptype, found := range expectedPatterns {
		if !found {
			t.Errorf("Expected dynamic pattern type %q not detected. Got patterns: %v", ptype, result.DynamicPatterns)
		}
	}
}

// TestAST_PageActions verifies correct page action extraction.
func TestAST_PageActions(t *testing.T) {
	script := `
import { test, expect } from '@playwright/test';

test('login flow', async ({ page }) => {
  await page.goto('https://myapp.com/login');
  await page.getByTestId('email').fill('admin@test.com');
  await page.getByRole('button', { name: 'Sign In' }).click();
  await expect(page.getByText('Dashboard')).toBeVisible();
});
`
	result, err := RunASTParser(script, "login.spec.ts")
	if err != nil {
		t.Fatalf("RunASTParser failed: %v", err)
	}

	if len(result.Suites) == 0 || len(result.Suites[0].Tests) == 0 {
		t.Fatal("Expected at least one test")
	}

	steps := result.Suites[0].Tests[0].Steps
	if len(steps) < 4 {
		t.Fatalf("Expected at least 4 steps, got %d", len(steps))
	}

	// Step 1: navigate
	if steps[0].Type != "navigate" {
		t.Errorf("Step 1 type = %q, want navigate", steps[0].Type)
	}
	if steps[0].URL != "https://myapp.com/login" {
		t.Errorf("Step 1 URL = %q, want https://myapp.com/login", steps[0].URL)
	}

	// Step 2: fill
	if steps[1].Type != "fill" {
		t.Errorf("Step 2 type = %q, want fill", steps[1].Type)
	}
	if steps[1].Value != "admin@test.com" {
		t.Errorf("Step 2 value = %q, want admin@test.com", steps[1].Value)
	}

	// Step 3: click
	if steps[2].Type != "click" {
		t.Errorf("Step 3 type = %q, want click", steps[2].Type)
	}

	// Step 4: assert
	if steps[3].Type != "assert" {
		t.Errorf("Step 4 type = %q, want assert", steps[3].Type)
	}
}

// TestAST_APICallExtraction verifies API call steps and header merging.
func TestAST_APICallExtraction(t *testing.T) {
	script := `
import { test, expect } from '@playwright/test';

test.use({
  baseURL: 'https://api.example.com',
  extraHTTPHeaders: {
    'Authorization': 'Bearer ${process.env.API_TOKEN}',
  },
});

test('create item', async ({ request }) => {
  const resp = await request.post('/items', {
    data: {
      name: 'New Item',
      price: 29.99,
    },
    headers: {
      'Content-Type': 'application/json',
    },
  });
  expect(resp.status()).toBe(201);
});
`
	result, err := RunASTParser(script, "api.spec.ts")
	if err != nil {
		t.Fatalf("RunASTParser failed: %v", err)
	}

	if len(result.APICalls) == 0 {
		t.Fatal("Expected at least one API call")
	}

	apiCall := result.APICalls[0]
	if apiCall.Method != "POST" {
		t.Errorf("API method = %q, want POST", apiCall.Method)
	}
	if apiCall.URL != "/items" {
		t.Errorf("API URL = %q, want /items", apiCall.URL)
	}
}

// TestAST_BeforeEachMerging verifies that beforeEach steps are prepended to tests.
func TestAST_BeforeEachMerging(t *testing.T) {
	script := `
import { test, expect } from '@playwright/test';

test.beforeEach(async ({ page }) => {
  await page.goto('https://myapp.com');
});

test.describe('Dashboard', () => {
  test.beforeEach(async ({ page }) => {
    await page.getByTestId('nav-dashboard').click();
  });

  test('shows stats', async ({ page }) => {
    await expect(page.getByText('Statistics')).toBeVisible();
  });
});
`
	result, err := RunASTParser(script, "dashboard.spec.ts")
	if err != nil {
		t.Fatalf("RunASTParser failed: %v", err)
	}

	if len(result.Suites) == 0 || len(result.Suites[0].Tests) == 0 {
		t.Fatal("Expected at least one suite with tests")
	}

	steps := result.Suites[0].Tests[0].Steps
	// Should have: file-lvl beforeEach(goto) + describe-lvl beforeEach(click) + test assert = 3 steps
	if len(steps) < 3 {
		t.Errorf("Expected at least 3 steps (file beforeEach + describe beforeEach + test), got %d", len(steps))
	}

	// First step should be the file-level beforeEach goto
	if steps[0].Type != "navigate" {
		t.Errorf("First step type = %q, want navigate (from file-level beforeEach)", steps[0].Type)
	}
}

// TestASTDerivedHeaders tests extraction of derived headers from test.use config.
func TestASTDerivedHeaders(t *testing.T) {
	script := `
import { test } from '@playwright/test';

test.use({
  baseURL: 'https://api.example.com',
  extraHTTPHeaders: {
    'Authorization': ` + "`Bearer ${process.env.API_TOKEN}`" + `,
    'X-Custom': 'static-value',
  },
});

test('noop', async ({ request }) => {});
`
	result, err := RunASTParser(script, "headers.spec.ts")
	if err != nil {
		t.Fatalf("RunASTParser failed: %v", err)
	}

	headers := ASTDerivedHeaders(result)
	if len(headers) == 0 {
		t.Fatal("Expected at least one derived header")
	}

	found := false
	for _, h := range headers {
		if h.Name == "Authorization" && h.DependsOn == "API_TOKEN" && h.Scheme == "Bearer" {
			found = true
		}
	}
	if !found {
		t.Errorf("Expected Authorization derived header depending on API_TOKEN, got %+v", headers)
	}
}

// TestConvertASTToSuites verifies the conversion from AST output to ParsedSuite model.
func TestConvertASTToSuites(t *testing.T) {
	script := `
import { test, expect } from '@playwright/test';

test.use({
  baseURL: 'https://api.example.com',
});

test.describe('Users API', () => {
  test('list users', async ({ request }) => {
    const resp = await request.get('/users');
    expect(resp.status()).toBe(200);
  });

  test('create user', async ({ request }) => {
    const resp = await request.post('/users', {
      data: { name: 'Test User' },
    });
    expect(resp.status()).toBe(201);
  });
});
`
	astResult, err := RunASTParser(script, "users-api.spec.ts")
	if err != nil {
		t.Fatalf("RunASTParser failed: %v", err)
	}

	suites := ConvertASTToSuites(astResult)
	if len(suites) == 0 {
		t.Fatal("Expected at least one suite")
	}

	suite := suites[0]
	if suite.Name != "Users API" {
		t.Errorf("Suite name = %q, want 'Users API'", suite.Name)
	}
	if suite.BaseURL != "https://api.example.com" {
		t.Errorf("Suite baseURL = %q, want 'https://api.example.com'", suite.BaseURL)
	}
	if len(suite.TestCases) != 2 {
		t.Fatalf("Expected 2 test cases, got %d", len(suite.TestCases))
	}

	// Verify test type classification
	for _, tc := range suite.TestCases {
		if tc.TestType != "api" {
			t.Errorf("Test %q type = %q, want api", tc.Name, tc.TestType)
		}
	}
}
