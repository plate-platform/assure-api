package parser

import (
	"testing"

	"github.com/plate-platform/assure-api/internal/models"
)

func TestParseSimpleTest(t *testing.T) {
	content := `
import { test, expect } from '@playwright/test';

test('has title', async ({ page }) => {
  await page.goto('https://playwright.dev/');
  await expect(page).toHaveTitle(/Playwright/);
});
`
	suites, err := ParsePlaywrightScript(content, "example.spec.ts")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(suites) != 1 {
		t.Fatalf("expected 1 suite, got %d", len(suites))
	}
	if suites[0].Name != "example" {
		t.Errorf("expected suite name 'example', got '%s'", suites[0].Name)
	}
	if len(suites[0].TestCases) != 1 {
		t.Fatalf("expected 1 test case, got %d", len(suites[0].TestCases))
	}
	tc := suites[0].TestCases[0]
	if tc.Name != "has title" {
		t.Errorf("expected test name 'has title', got '%s'", tc.Name)
	}
	if len(tc.Steps) < 1 {
		t.Errorf("expected at least 1 step, got %d", len(tc.Steps))
	}
}

func TestParseDescribeBlock(t *testing.T) {
	content := `
import { test, expect } from '@playwright/test';

test.describe('Login', () => {
  test('should login', async ({ page }) => {
    await page.goto('/login');
    await page.fill('#username', 'user');
    await page.fill('#password', 'pass');
    await page.click('button[type="submit"]');
  });

  test('should fail with wrong password', async ({ page }) => {
    await page.goto('/login');
    await page.fill('#username', 'user');
    await page.fill('#password', 'wrong');
    await page.click('button[type="submit"]');
    await expect(page.locator('.error')).toBeVisible();
  });
});
`
	suites, err := ParsePlaywrightScript(content, "login.spec.ts")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(suites) != 1 {
		t.Fatalf("expected 1 suite, got %d", len(suites))
	}
	if suites[0].Name != "Login" {
		t.Errorf("expected suite name 'Login', got '%s'", suites[0].Name)
	}
	if len(suites[0].TestCases) != 2 {
		t.Fatalf("expected 2 test cases, got %d", len(suites[0].TestCases))
	}
	if suites[0].TestCases[0].Steps == nil || len(suites[0].TestCases[0].Steps) < 4 {
		t.Errorf("expected at least 4 steps for 'should login', got %d", len(suites[0].TestCases[0].Steps))
	}
	if suites[0].TestCases[1].Steps == nil || len(suites[0].TestCases[1].Steps) < 5 {
		t.Errorf("expected at least 5 steps for 'should fail with wrong password', got %d", len(suites[0].TestCases[1].Steps))
	}
}

func TestParseVariableLocators(t *testing.T) {
	content := `
import { test, expect } from '@playwright/test';

test.describe('Variable Locators', () => {
  test('should use variable locators', async ({ page }) => {
    const searchBox = page.getByPlaceholder('Search...');
    await searchBox.fill('hello');
    await searchBox.press('Enter');
    await expect(page.getByTestId('results')).toBeVisible();
  });
});
`
	suites, err := ParsePlaywrightScript(content, "var.spec.ts")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	tc := suites[0].TestCases[0]
	if len(tc.Steps) < 3 {
		t.Fatalf("expected at least 3 steps, got %d", len(tc.Steps))
	}
	// fill step
	if tc.Steps[0].Type != "fill" {
		t.Errorf("step 1: expected type 'fill', got '%s'", tc.Steps[0].Type)
	}
	if tc.Steps[0].Value != "hello" {
		t.Errorf("step 1: expected value 'hello', got '%s'", tc.Steps[0].Value)
	}
	// press step (mapped to press_key type for browser execution)
	if tc.Steps[1].Type != "press_key" {
		t.Errorf("step 2: expected type 'press_key', got '%s'", tc.Steps[1].Type)
	}
}

func TestParseConstArrays(t *testing.T) {
	content := `
import { test, expect } from '@playwright/test';

const ITEMS = [
  'buy cheese',
  'feed the cat',
  'book appointment'
];

test.describe('Todo', () => {
  test('should add items', async ({ page }) => {
    const newTodo = page.getByPlaceholder('What needs to be done?');
    await newTodo.fill(ITEMS[0]);
    await newTodo.press('Enter');
    await newTodo.fill(ITEMS[1]);
    await newTodo.press('Enter');
  });
});
`
	suites, err := ParsePlaywrightScript(content, "todo.spec.ts")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	tc := suites[0].TestCases[0]
	if len(tc.Steps) < 4 {
		t.Fatalf("expected at least 4 steps, got %d", len(tc.Steps))
	}
	// Check the fill steps resolved the array refs
	if tc.Steps[0].Value != "buy cheese" {
		t.Errorf("step 1: expected value 'buy cheese', got '%s'", tc.Steps[0].Value)
	}
	if tc.Steps[2].Value != "feed the cat" {
		t.Errorf("step 3: expected value 'feed the cat', got '%s'", tc.Steps[2].Value)
	}
}

func TestParseGetByRoleWithName(t *testing.T) {
	content := `
import { test, expect } from '@playwright/test';

test('get started link', async ({ page }) => {
  await page.goto('https://playwright.dev/');
  await page.getByRole('link', { name: 'Get started' }).click();
  await expect(page).toHaveURL(/.*intro/);
});
`
	suites, err := ParsePlaywrightScript(content, "example.spec.ts")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	tc := suites[0].TestCases[0]
	// Should have navigate, click, assert
	if len(tc.Steps) < 2 {
		t.Fatalf("expected at least 2 steps, got %d", len(tc.Steps))
	}
	// Find the click step
	found := false
	for _, s := range tc.Steps {
		if s.Type == "click" && s.Selector != "" {
			found = true
			break
		}
	}
	if !found {
		t.Error("expected a click step with a selector for getByRole('link', { name: 'Get started' })")
	}
}

func TestParseBeforeEach(t *testing.T) {
	content := `
import { test, expect } from '@playwright/test';

test.describe('App', () => {
  test.beforeEach(async ({ page }) => {
    await page.goto('/');
  });

  test('should load', async ({ page }) => {
    await expect(page.locator('h1')).toBeVisible();
  });
});
`
	suites, err := ParsePlaywrightScript(content, "app.spec.ts")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	tc := suites[0].TestCases[0]
	// beforeEach goto + assert = at least 2 steps
	if len(tc.Steps) < 2 {
		t.Errorf("expected at least 2 steps (including beforeEach), got %d", len(tc.Steps))
	}
	if tc.Steps[0].Type != "navigate" {
		t.Errorf("step 1: expected 'navigate' from beforeEach, got '%s'", tc.Steps[0].Type)
	}
}

func TestParseChainedLocators(t *testing.T) {
	content := `
import { test, expect } from '@playwright/test';

test.describe('Chained', () => {
  test('should check item', async ({ page }) => {
    await page.getByTestId('todo-item').nth(0).getByRole('checkbox').check();
  });
});
`
	suites, err := ParsePlaywrightScript(content, "chain.spec.ts")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	tc := suites[0].TestCases[0]
	if len(tc.Steps) < 1 {
		t.Fatalf("expected at least 1 step, got %d", len(tc.Steps))
	}
	// check action maps to click type for browser execution
	if tc.Steps[0].Type != "click" {
		t.Errorf("expected step type 'click', got '%s'", tc.Steps[0].Type)
	}
}

func TestParsePageActions(t *testing.T) {
	content := `
import { test, expect } from '@playwright/test';

test('navigation', async ({ page }) => {
  await page.goto('/page1');
  await page.goBack();
  await page.goForward();
  await page.reload();
});
`
	suites, err := ParsePlaywrightScript(content, "nav.spec.ts")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	tc := suites[0].TestCases[0]
	if len(tc.Steps) < 4 {
		t.Fatalf("expected at least 4 steps, got %d", len(tc.Steps))
	}
}

func TestParseTodoAppComprehensive(t *testing.T) {
	// Simulates the demo-todo-app.spec.ts structure from clarenceb/playwright-basic-demo
	content := `import { test, expect, type Page } from '@playwright/test';

test.describe('New Todo', () => {
  test('should allow me to add todo items', async ({ page }) => {
    const newTodo = page.getByPlaceholder('What needs to be done?');
    await newTodo.fill(TODO_ITEMS[0]);
    await newTodo.press('Enter');
    await expect(page.getByTestId('todo-title')).toHaveText([
      TODO_ITEMS[0]
    ]);
    await newTodo.fill(TODO_ITEMS[1]);
    await newTodo.press('Enter');
    await expect(page.getByTestId('todo-title')).toHaveText([
      TODO_ITEMS[0],
      TODO_ITEMS[1]
    ]);
  });

  test('should clear text input field when an item is added', async ({ page }) => {
    const newTodo = page.getByPlaceholder('What needs to be done?');
    await newTodo.fill(TODO_ITEMS[0]);
    await newTodo.press('Enter');
    await expect(newTodo).toBeEmpty();
  });

  test('should append new items to the bottom of the list', async ({ page }) => {
    await expect(page.getByTestId('todo-count')).toBeVisible();
    await expect(page.getByTestId('todo-title')).toHaveText(TODO_ITEMS);
    await expect(page.getByTestId('todo-title')).toContainText(TODO_ITEMS);
    await expect(page.getByTestId('todo-count')).toHaveText('3 items left');
    await expect(page.getByTestId('todo-count')).toHaveText('3');
  });
});

const TODO_ITEMS = [
  'buy some cheese',
  'feed the cat',
  'book a doctors appointment'
];
`
	suites, err := ParsePlaywrightScript(content, "demo-todo-app.spec.ts")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(suites) != 1 {
		t.Fatalf("expected 1 suite, got %d", len(suites))
	}
	suite := suites[0]
	if suite.Name != "New Todo" {
		t.Errorf("expected suite name 'New Todo', got '%s'", suite.Name)
	}
	if len(suite.TestCases) != 3 {
		t.Fatalf("expected 3 test cases, got %d", len(suite.TestCases))
	}

	// "should allow me to add todo items" — fill, press, assert, fill, press, assert = 6 steps
	tc0 := suite.TestCases[0]
	if len(tc0.Steps) < 6 {
		t.Errorf("test '%s': expected at least 6 steps, got %d", tc0.Name, len(tc0.Steps))
	}

	// "should clear text input field when an item is added" — fill, press, assert = 3 steps
	tc1 := suite.TestCases[1]
	if len(tc1.Steps) < 3 {
		t.Errorf("test '%s': expected at least 3 steps, got %d", tc1.Name, len(tc1.Steps))
	}

	// "should append new items to the bottom of the list" — 5 assert steps
	tc2 := suite.TestCases[2]
	if len(tc2.Steps) < 5 {
		t.Errorf("test '%s': expected at least 5 steps, got %d", tc2.Name, len(tc2.Steps))
	}
}

func TestParseNegationAsserts(t *testing.T) {
	content := `
import { test, expect } from '@playwright/test';

test.describe('Negation', () => {
  test('should not be checked', async ({ page }) => {
    await expect(page.getByTestId('toggle-all')).not.toBeChecked();
    await expect(page.getByTestId('clear-completed')).not.toBeVisible();
  });
});
`
	suites, err := ParsePlaywrightScript(content, "neg.spec.ts")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	tc := suites[0].TestCases[0]
	if len(tc.Steps) < 2 {
		t.Fatalf("expected at least 2 steps, got %d", len(tc.Steps))
	}
	for _, s := range tc.Steps {
		if s.Type != "assert" {
			t.Errorf("expected type 'assert', got '%s'", s.Type)
		}
	}
}

func TestParseEmptyContent(t *testing.T) {
	_, err := ParsePlaywrightScript("", "empty.spec.ts")
	if err == nil {
		t.Error("expected error for empty content")
	}
}

func TestParseNoTests(t *testing.T) {
	content := `
import { test } from '@playwright/test';
// No test blocks
const x = 42;
`
	_, err := ParsePlaywrightScript(content, "noop.spec.ts")
	if err == nil {
		t.Error("expected error for no tests found")
	}
}

func TestParseAPIRequests(t *testing.T) {
	content := `
import { test, expect } from '@playwright/test';

test('should create a bug report', async ({ request }, testInfo) => {
  const newIssue = await request.post('/repos/user/repo/issues', {
    data: {
      title: '[Bug] report 1',
      body: 'Bug description'
    }
  });
  expect(newIssue.ok()).toBeTruthy();

  const issues = await request.get('/repos/user/repo/issues');
  expect(issues.ok()).toBeTruthy();
  expect(await issues.json()).toContainEqual(expect.objectContaining({
    title: '[Bug] report 1'
  }));
});
`
	suites, err := ParsePlaywrightScript(content, "api.spec.ts")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	tc := suites[0].TestCases[0]

	// Should have: api post, assert ok, api get, assert ok, assert json = 5 steps
	if len(tc.Steps) < 5 {
		t.Fatalf("expected at least 5 steps, got %d", len(tc.Steps))
	}

	// Step 1: API POST
	if tc.Steps[0].Type != "api" {
		t.Errorf("step 1: expected type 'api', got '%s'", tc.Steps[0].Type)
	}
	if tc.Steps[0].Action != "api_post" {
		t.Errorf("step 1: expected action 'api_post', got '%s'", tc.Steps[0].Action)
	}

	// Step 2: Assert ok
	if tc.Steps[1].Type != "assert" {
		t.Errorf("step 2: expected type 'assert', got '%s'", tc.Steps[1].Type)
	}

	// Step 3: API GET
	if tc.Steps[2].Type != "api" {
		t.Errorf("step 3: expected type 'api', got '%s'", tc.Steps[2].Type)
	}
	if tc.Steps[2].Action != "api_get" {
		t.Errorf("step 3: expected action 'api_get', got '%s'", tc.Steps[2].Action)
	}

	// Step 4: Assert ok
	if tc.Steps[3].Type != "assert" {
		t.Errorf("step 4: expected type 'assert', got '%s'", tc.Steps[3].Type)
	}
}

func TestParseAPIWithEnvURL(t *testing.T) {
	content := `
import { test, expect } from '@playwright/test';

const API_URL = 'https://api.example.com';

test('should login via API', async ({ request }) => {
  const response = await request.post(API_URL + '/users/login', {
    data: {
      email: 'user@example.com',
      password: 'pass123'
    }
  });
  expect(response.ok()).toBeTruthy();
  expect(response.status()).toBe(200);
});
`
	suites, err := ParsePlaywrightScript(content, "auth-api.spec.ts")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	tc := suites[0].TestCases[0]

	// Should have: api post, assert ok, assert status = 3 steps
	if len(tc.Steps) < 3 {
		t.Fatalf("expected at least 3 steps, got %d", len(tc.Steps))
	}
	if tc.Steps[0].Type != "api" {
		t.Errorf("step 1: expected type 'api', got '%s'", tc.Steps[0].Type)
	}
	if tc.Steps[1].Action != "assert_api" {
		t.Errorf("step 2: expected action 'assert_api', got '%s'", tc.Steps[1].Action)
	}
	if tc.Steps[2].Action != "assert_api" {
		t.Errorf("step 3: expected action 'assert_api', got '%s'", tc.Steps[2].Action)
	}
}

func TestParseAPIMethods(t *testing.T) {
	content := `
import { test, expect } from '@playwright/test';

test('CRUD operations', async ({ request }) => {
  await request.post('/api/items', { data: { name: 'test' } });
  await request.get('/api/items');
  await request.put('/api/items/1', { data: { name: 'updated' } });
  await request.delete('/api/items/1');
});
`
	suites, err := ParsePlaywrightScript(content, "crud-api.spec.ts")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	tc := suites[0].TestCases[0]
	if len(tc.Steps) != 4 {
		t.Fatalf("expected 4 steps, got %d", len(tc.Steps))
	}

	expectedActions := []string{"api_post", "api_get", "api_put", "api_delete"}
	for i, expected := range expectedActions {
		if tc.Steps[i].Action != expected {
			t.Errorf("step %d: expected action '%s', got '%s'", i+1, expected, tc.Steps[i].Action)
		}
	}
}

func TestFileLevelBeforeEachPropagation(t *testing.T) {
	content := `
import { test, expect } from '@playwright/test';

test.beforeEach(async ({ page }) => {
  await page.goto('https://example.com/app');
});

test.describe('Feature A', () => {
  test('should show dashboard', async ({ page }) => {
    await expect(page.getByText('Dashboard')).toBeVisible();
  });
});

test.describe('Feature B', () => {
  test('should display items', async ({ page }) => {
    await page.click('#items-tab');
    await expect(page.getByText('Items')).toBeVisible();
  });
});
`
	suites, err := ParsePlaywrightScript(content, "features.spec.ts")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(suites) != 2 {
		t.Fatalf("expected 2 suites, got %d", len(suites))
	}

	// Feature A: beforeEach goto should be prepended
	tcA := suites[0].TestCases[0]
	if len(tcA.Steps) < 2 {
		t.Fatalf("Feature A test: expected at least 2 steps (goto + assert), got %d", len(tcA.Steps))
	}
	if tcA.Steps[0].Type != "navigate" {
		t.Errorf("Feature A step 1: expected 'navigate', got '%s'", tcA.Steps[0].Type)
	}

	// Feature B: beforeEach goto should be prepended too
	tcB := suites[1].TestCases[0]
	if len(tcB.Steps) < 2 {
		t.Fatalf("Feature B test: expected at least 2 steps (goto + click + assert), got %d", len(tcB.Steps))
	}
	if tcB.Steps[0].Type != "navigate" {
		t.Errorf("Feature B step 1: expected 'navigate', got '%s'", tcB.Steps[0].Type)
	}
}

func TestNestedBeforeEachMerge(t *testing.T) {
	content := `
import { test, expect } from '@playwright/test';

test.beforeEach(async ({ page }) => {
  await page.goto('https://example.com');
});

test.describe('Setup', () => {
  test.beforeEach(async ({ page }) => {
    await page.fill('#username', 'testuser');
  });

  test('should see profile', async ({ page }) => {
    await expect(page.getByText('Profile')).toBeVisible();
  });
});
`
	suites, err := ParsePlaywrightScript(content, "nested.spec.ts")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(suites) != 1 {
		t.Fatalf("expected 1 suite, got %d", len(suites))
	}
	tc := suites[0].TestCases[0]
	// Should have: file-level goto + describe-level fill + test-level assert
	if len(tc.Steps) < 3 {
		t.Fatalf("expected at least 3 steps (goto + fill + assert), got %d", len(tc.Steps))
	}
	if tc.Steps[0].Type != "navigate" {
		t.Errorf("step 1: expected 'navigate' from file-level beforeEach, got '%s'", tc.Steps[0].Type)
	}
	if tc.Steps[1].Type != "fill" {
		t.Errorf("step 2: expected 'fill' from describe-level beforeEach, got '%s'", tc.Steps[1].Type)
	}
	// Step numbers should be sequential
	for i, s := range tc.Steps {
		if s.StepNumber != i+1 {
			t.Errorf("step %d: expected StepNumber %d, got %d", i, i+1, s.StepNumber)
		}
	}
}

func TestClassifyTestCase(t *testing.T) {
	content := `
import { test, expect } from '@playwright/test';

test.describe('Mixed', () => {
  test('replayable test', async ({ page }) => {
    await page.goto('https://example.com');
    await page.click('#btn');
    await expect(page.getByText('Done')).toBeVisible();
  });

  test('assertion only test', async ({ page }) => {
    await expect(page.getByTestId('counter')).toHaveText('5');
    await expect(page.getByText('items')).toBeVisible();
  });
});
`
	suites, err := ParsePlaywrightScript(content, "mixed.spec.ts")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(suites) != 1 {
		t.Fatalf("expected 1 suite, got %d", len(suites))
	}
	if len(suites[0].TestCases) != 2 {
		t.Fatalf("expected 2 test cases, got %d", len(suites[0].TestCases))
	}

	replayable := suites[0].TestCases[0]
	if replayable.TestType == "component" {
		t.Errorf("replayable test should NOT be classified as 'component', got '%s'", replayable.TestType)
	}

	assertionOnly := suites[0].TestCases[1]
	if assertionOnly.TestType != "component" {
		t.Errorf("assertion-only test should be classified as 'component', got '%s'", assertionOnly.TestType)
	}
}

func TestHelperFunctionInlining(t *testing.T) {
	content := `
import { test, expect } from '@playwright/test';

const TODO_ITEMS = [
  'buy some cheese',
  'feed the cat',
  'book a doctors appointment'
];

test.describe('Mark all as completed', () => {
  test.beforeEach(async ({ page }) => {
    await page.goto('https://demo.playwright.dev/todomvc');
    await createDefaultTodos(page);
  });

  test('should allow me to mark all items as completed', async ({ page }) => {
    await page.getByLabel('Mark all as complete').check();
  });
});

async function createDefaultTodos(page) {
  const newTodo = page.getByPlaceholder('What needs to be done?');
  for (const item of TODO_ITEMS) {
    await newTodo.fill(item);
    await newTodo.press('Enter');
  }
}
`
	suites, err := ParsePlaywrightScript(content, "todo.spec.ts")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(suites) != 1 {
		t.Fatalf("expected 1 suite, got %d", len(suites))
	}
	tc := suites[0].TestCases[0]

	// Expected steps: navigate, fill x3, press x3, check = 8 steps
	if len(tc.Steps) < 7 {
		t.Errorf("expected at least 7 steps (navigate + 3 fill + 3 press), got %d", len(tc.Steps))
		for i, s := range tc.Steps {
			t.Logf("  step %d: type=%s action=%s target=%s value=%s", i+1, s.Type, s.Action, s.Target, s.Value)
		}
	}

	// First step should be navigate
	if tc.Steps[0].Type != "navigate" {
		t.Errorf("step 1 should be navigate, got type=%s", tc.Steps[0].Type)
	}

	// Check that fill steps exist with correct values
	fillValues := []string{"buy some cheese", "feed the cat", "book a doctors appointment"}
	fillIdx := 0
	for _, s := range tc.Steps {
		if s.Action == "fill" && fillIdx < len(fillValues) {
			if s.Value != fillValues[fillIdx] {
				t.Errorf("fill step %d: expected value '%s', got '%s'", fillIdx+1, fillValues[fillIdx], s.Value)
			}
			fillIdx++
		}
	}
	if fillIdx != 3 {
		t.Errorf("expected 3 fill steps, found %d", fillIdx)
	}

	// Last step should be check (mapped to action=click internally)
	lastStep := tc.Steps[len(tc.Steps)-1]
	if lastStep.Action != "click" {
		t.Errorf("last step should be click (check mapped to click), got action=%s", lastStep.Action)
	}
	if lastStep.Type != "click" {
		t.Errorf("last step should have type=click, got %s", lastStep.Type)
	}
}

func TestForOfLoopUnrolling(t *testing.T) {
	content := `
import { test } from '@playwright/test';

const ITEMS = ['alpha', 'beta', 'gamma'];

test('add items', async ({ page }) => {
  await page.goto('https://example.com');
  const input = page.getByPlaceholder('Enter item');
  for (const item of ITEMS) {
    await input.fill(item);
    await input.press('Enter');
  }
});
`
	suites, err := ParsePlaywrightScript(content, "loop.spec.ts")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	tc := suites[0].TestCases[0]

	// Expected: navigate + 3x(fill + press) = 7 steps
	if len(tc.Steps) != 7 {
		t.Errorf("expected 7 steps, got %d", len(tc.Steps))
		for i, s := range tc.Steps {
			t.Logf("  step %d: type=%s action=%s value=%s", i+1, s.Type, s.Action, s.Value)
		}
	}

	// Check fill values are correct
	expectedFills := []string{"alpha", "beta", "gamma"}
	fillIdx := 0
	for _, s := range tc.Steps {
		if s.Action == "fill" {
			if fillIdx < len(expectedFills) && s.Value != expectedFills[fillIdx] {
				t.Errorf("fill %d: expected '%s', got '%s'", fillIdx+1, expectedFills[fillIdx], s.Value)
			}
			fillIdx++
		}
	}
	if fillIdx != 3 {
		t.Errorf("expected 3 fill steps, got %d", fillIdx)
	}
}

func TestAPITestClassification(t *testing.T) {
	content := `
import { test, expect } from '@playwright/test';

test.describe('github-api', () => {
  test('should create a bug report', async ({ request }) => {
    const response = await request.post('/repos/user/repo/issues', {
      data: { title: 'Bug report' }
    });
    expect(response.ok()).toBeTruthy();
  });
});
`
	suites, err := ParsePlaywrightScript(content, "api.spec.ts")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(suites) != 1 {
		t.Fatalf("expected 1 suite, got %d", len(suites))
	}
	tc := suites[0].TestCases[0]
	if tc.TestType != "api" {
		t.Errorf("expected test_type='api', got '%s'", tc.TestType)
	}
}

func TestExpandBodyUnit(t *testing.T) {
	ctx := &parseContext{
		locators: make(map[string]locatorInfo),
		arrays:   map[string][]string{"ITEMS": {"one", "two"}},
		consts:   make(map[string]string),
		apiVars:  make(map[string]apiVarInfo),
		helpers: map[string]string{
			"addItems": `
  const inp = page.getByPlaceholder('Add');
  for (const x of ITEMS) {
    await inp.fill(x);
    await inp.press('Enter');
  }
`,
		},
	}

	body := "    await addItems(page);"
	expanded := expandBody(body, ctx)

	// Should inline the helper and unroll the loop
	if expanded == body {
		t.Errorf("expandBody did not modify the body")
	}

	// The expanded body should contain fill('one') and fill('two')
	if !containsStr(expanded, "'one'") || !containsStr(expanded, "'two'") {
		t.Errorf("expanded body should contain unrolled values, got:\n%s", expanded)
	}
}

func containsStr(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || len(s) > 0 && stringContains(s, sub))
}

func stringContains(s, sub string) bool {
	for i := 0; i <= len(s)-len(sub); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestAssertActionTypes(t *testing.T) {
	content := `
import { test, expect } from '@playwright/test';

test('assert types', async ({ page }) => {
  await page.goto('https://example.com');
  const count = page.locator('[data-testid="todo-count"]');
  await expect(count).toContainText('3');
  await expect(count).toHaveText('3 items left');
  await expect(count).toBeVisible();
  await expect(count).toBeHidden();
  await expect(count).toHaveCount(3);
  await expect(count).toBeEmpty();
});
`
	suites, err := ParsePlaywrightScript(content, "asserts.spec.ts")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(suites) != 1 || len(suites[0].TestCases) != 1 {
		t.Fatalf("expected 1 suite with 1 test case")
	}
	tc := suites[0].TestCases[0]

	// Map step descriptions to expected actions
	expected := map[string]string{
		"assert_contains": "toContainText",
		"assert_text":     "toHaveText",
		"assert_visible":  "toBeVisible",
		"assert_hidden":   "toBeHidden",
		"assert_count":    "toHaveCount",
		"assert_empty":    "toBeEmpty",
	}

	found := make(map[string]bool)
	for _, step := range tc.Steps {
		if step.Type == "assert" {
			found[step.Action] = true
		}
	}

	for action, method := range expected {
		if !found[action] {
			t.Errorf("expected action %q for Playwright method %s, but not found in steps", action, method)
		}
	}
}

func TestAssertActionFromMethod(t *testing.T) {
	tests := []struct {
		method string
		want   string
	}{
		{"toContainText", "assert_contains"},
		{"toHaveText", "assert_text"},
		{"toBeVisible", "assert_visible"},
		{"toBeHidden", "assert_hidden"},
		{"toHaveCount", "assert_count"},
		{"toBeEmpty", "assert_empty"},
		{"toHaveValue", "assert_value"},
		{"toBeChecked", "assert_checked"},
		{"toBeEnabled", "assert_enabled"},
		{"toBeDisabled", "assert_disabled"},
		{"toBeTruthy", "assert"},
		{"unknownMethod", "assert"},
	}
	for _, tt := range tests {
		got := assertActionFromMethod(tt.method)
		if got != tt.want {
			t.Errorf("assertActionFromMethod(%q) = %q, want %q", tt.method, got, tt.want)
		}
	}
}

func TestAPITemplateLiteralResolution(t *testing.T) {
	content := "import { test, expect } from '@playwright/test';\n\nconst REPO = 'test-repo-1';\nconst USER = 'octocat';\n\ntest.use({\n    baseURL: 'https://api.github.com',\n    extraHTTPHeaders: {\n      'Accept': 'application/vnd.github.v3+json',\n      'Authorization': 'token abc123'\n    },\n});\n\ntest('should create a bug report', async ({ request }) => {\n  const newIssue = await request.post(`/repos/${USER}/${REPO}/issues`, {\n    data: {\n      title: '[Bug] report 1',\n      body: 'Bug description'\n    }\n  });\n  expect(newIssue.ok()).toBeTruthy();\n\n  const issues = await request.get(`/repos/${USER}/${REPO}/issues`);\n  expect(issues.ok()).toBeTruthy();\n});\n"
	suites, err := ParsePlaywrightScript(content, "github-api.spec.ts")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(suites) != 1 {
		t.Fatalf("expected 1 suite, got %d", len(suites))
	}

	// Suite should have the API base URL
	if suites[0].BaseURL != "https://api.github.com" {
		t.Errorf("expected suite BaseURL 'https://api.github.com', got '%s'", suites[0].BaseURL)
	}

	tc := suites[0].TestCases[0]
	if tc.TestType != "api" {
		t.Errorf("expected test_type='api', got '%s'", tc.TestType)
	}

	// Step 1: API POST - should have fully resolved URL
	expectedURL := "https://api.github.com/repos/octocat/test-repo-1/issues"
	if tc.Steps[0].URL != expectedURL {
		t.Errorf("step 1 URL: expected '%s', got '%s'", expectedURL, tc.Steps[0].URL)
	}
	if tc.Steps[0].Action != "api_post" {
		t.Errorf("step 1 action: expected 'api_post', got '%s'", tc.Steps[0].Action)
	}

	// Check that default headers from test.use are merged into API steps
	if tc.Steps[0].Metadata != nil {
		if hdrs, ok := tc.Steps[0].Metadata["headers"].(map[string]interface{}); ok {
			if hdrs["Accept"] != "application/vnd.github.v3+json" {
				t.Errorf("expected Accept header, got %v", hdrs["Accept"])
			}
		} else {
			t.Error("expected headers in step metadata")
		}
	} else {
		t.Error("expected metadata with headers on API step")
	}

	// Check GET step also resolved
	var getStep *models.TestStep
	for i := range tc.Steps {
		if tc.Steps[i].Action == "api_get" {
			getStep = &tc.Steps[i]
			break
		}
	}
	if getStep == nil {
		t.Fatal("expected an api_get step")
	}
	if getStep.URL != expectedURL {
		t.Errorf("GET step URL: expected '%s', got '%s'", expectedURL, getStep.URL)
	}
}

func TestAPIBaseURLFromTestUse(t *testing.T) {
	content := "import { test, expect } from '@playwright/test';\n\ntest.use({\n    baseURL: 'https://jsonplaceholder.typicode.com',\n});\n\ntest('fetch posts', async ({ request }) => {\n  const response = await request.get('/posts');\n  expect(response.ok()).toBeTruthy();\n});\n"
	suites, err := ParsePlaywrightScript(content, "api-simple.spec.ts")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	tc := suites[0].TestCases[0]

	if tc.Steps[0].URL != "https://jsonplaceholder.typicode.com/posts" {
		t.Errorf("expected resolved URL, got '%s'", tc.Steps[0].URL)
	}
}
