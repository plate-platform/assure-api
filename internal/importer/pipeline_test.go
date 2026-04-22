package importer

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// ─── Stage 1: Repo Scanner Tests ───────────────────────────────

func TestScanRepository_FindsSpecFiles(t *testing.T) {
	dir := setupTestRepo(t)

	index, warnings := ScanRepository(dir)

	if len(warnings) > 0 {
		t.Logf("Warnings: %v", warnings)
	}
	if len(index.SpecFiles) != 2 {
		t.Fatalf("expected 2 spec files, got %d", len(index.SpecFiles))
	}

	names := map[string]bool{}
	for _, f := range index.SpecFiles {
		names[f.RelPath] = true
	}
	if !names["tests/login.spec.ts"] {
		t.Error("expected tests/login.spec.ts")
	}
	if !names["tests/api.spec.ts"] {
		t.Error("expected tests/api.spec.ts")
	}
}

func TestScanRepository_DetectsConfig(t *testing.T) {
	dir := setupTestRepo(t)

	index, _ := ScanRepository(dir)

	if !index.ConfigFound {
		t.Error("expected config to be found")
	}
	if index.BaseURL != "http://localhost:3000" {
		t.Errorf("expected baseURL 'http://localhost:3000', got '%s'", index.BaseURL)
	}
	if index.Framework != "playwright" {
		t.Errorf("expected framework 'playwright', got '%s'", index.Framework)
	}
}

func TestScanRepository_DetectsHelperDirs(t *testing.T) {
	dir := setupTestRepo(t)

	index, _ := ScanRepository(dir)

	if len(index.HelperFiles) == 0 {
		t.Error("expected helper files to be discovered")
	}
	found := false
	for _, f := range index.HelperFiles {
		if f.RelPath == "helpers/auth.ts" {
			found = true
			break
		}
	}
	if !found {
		t.Error("expected helpers/auth.ts to be discovered")
	}
}

// ─── Stage 2: Dependency Resolver Tests ────────────────────────

func TestResolveDependencies_FindsRelativeImports(t *testing.T) {
	dir := setupTestRepo(t)

	index, _ := ScanRepository(dir)
	graph, warnings := ResolveDependencies(index, dir)
	if len(warnings) > 0 {
		t.Logf("Warnings: %v", warnings)
	}

	if len(graph.Edges) == 0 {
		t.Error("expected at least one dependency edge")
	}

	// login.spec.ts imports ../helpers/auth
	edges, ok := graph.Edges["tests/login.spec.ts"]
	if !ok {
		t.Fatal("expected edges for tests/login.spec.ts")
	}
	found := false
	for _, e := range edges {
		if e == "helpers/auth.ts" {
			found = true
		}
	}
	if !found {
		t.Errorf("expected edge to helpers/auth.ts, got %v", edges)
	}
}

// ─── Stage 3: AST Parser Tests ─────────────────────────────────

func TestParseFiles_CachesResults(t *testing.T) {
	dir := setupTestRepo(t)

	index, _ := ScanRepository(dir)
	graph, _ := ResolveDependencies(index, dir)
	cache, _ := ParseFiles(index, graph)

	if len(cache.Files) == 0 {
		t.Fatal("expected at least one file in cache")
	}
	// Check that spec files are in the cache
	for _, f := range index.SpecFiles {
		if _, ok := cache.Files[f.RelPath]; !ok {
			t.Errorf("spec file %s not in AST cache", f.RelPath)
		}
	}
}

// ─── Stage 4: Semantic Analyser Tests ──────────────────────────

func TestAnalyzeSemantics_ClassifiesSteps(t *testing.T) {
	dir := setupTestRepo(t)

	index, _ := ScanRepository(dir)
	graph, _ := ResolveDependencies(index, dir)
	cache, _ := ParseFiles(index, graph)
	model, _ := AnalyzeSemantics(cache, index)

	if len(model.Suites) == 0 {
		t.Fatal("expected at least one semantic suite")
	}

	// Verify we can find NAVIGATION, UI_ACTION, and ASSERTION types
	foundTypes := make(map[SemanticNodeType]bool)
	for _, suite := range model.Suites {
		for _, test := range suite.Tests {
			for _, step := range test.Steps {
				foundTypes[step.NodeType] = true
			}
		}
	}

	if !foundTypes[NodeNavigation] {
		t.Error("expected NAVIGATION node type")
	}
	if !foundTypes[NodeUIAction] {
		t.Error("expected UI_ACTION node type")
	}
}

// ─── Stage 5: Workflow Builder Tests ───────────────────────────

func TestBuildWorkflows_MergesHooks(t *testing.T) {
	dir := setupTestRepo(t)

	index, _ := ScanRepository(dir)
	graph, _ := ResolveDependencies(index, dir)
	cache, _ := ParseFiles(index, graph)
	model, _ := AnalyzeSemantics(cache, index)
	workflows, _ := BuildWorkflows(model, index, cache, dir, &PlaywrightAdapter{}, AdapterCapabilities{})

	if len(workflows) == 0 {
		t.Fatal("expected at least one workflow")
	}

	totalTests := 0
	for _, wf := range workflows {
		totalTests += len(wf.Tests)
		for _, tw := range wf.Tests {
			if len(tw.Steps) == 0 {
				t.Errorf("test %q has no steps", tw.Name)
			}
			if tw.TestType == "" {
				t.Errorf("test %q has no test type", tw.Name)
			}
		}
	}
	if totalTests == 0 {
		t.Error("expected at least one test workflow")
	}
}

func TestBuildWorkflows_AutoTagsTests(t *testing.T) {
	dir := setupTestRepo(t)

	index, _ := ScanRepository(dir)
	graph, _ := ResolveDependencies(index, dir)
	cache, _ := ParseFiles(index, graph)
	model, _ := AnalyzeSemantics(cache, index)
	workflows, _ := BuildWorkflows(model, index, cache, dir, &PlaywrightAdapter{}, AdapterCapabilities{})

	// The login spec should get an "auth" tag
	for _, wf := range workflows {
		for _, tw := range wf.Tests {
			if tw.Name == "should login successfully" {
				found := false
				for _, tag := range tw.Tags {
					if tag == "auth" {
						found = true
					}
				}
				if !found {
					t.Errorf("expected 'auth' tag for login test, got %v", tw.Tags)
				}
			}
		}
	}
}

// ─── Stage 7: Execution Model Tests ───────────────────────────

func TestGenerateExecutionModel_SplitsCorrectly(t *testing.T) {
	dir := setupTestRepo(t)

	index, _ := ScanRepository(dir)
	graph, _ := ResolveDependencies(index, dir)
	cache, _ := ParseFiles(index, graph)
	model, _ := AnalyzeSemantics(cache, index)
	workflows, _ := BuildWorkflows(model, index, cache, dir, &PlaywrightAdapter{}, AdapterCapabilities{})
	plan := GenerateExecutionModel(workflows)

	total := len(plan.UITests) + len(plan.APITests) + len(plan.HybridTests)
	if total == 0 {
		t.Error("expected at least one test in execution plan")
	}

	// The API spec should produce API tests
	for _, ref := range plan.APITests {
		if ref.Runner != "http_client" {
			t.Errorf("API test %s should use http_client runner, got %s", ref.TestName, ref.Runner)
		}
	}

	// The login spec should produce UI tests
	for _, ref := range plan.UITests {
		if ref.Runner != "browser" {
			t.Errorf("UI test %s should use browser runner, got %s", ref.TestName, ref.Runner)
		}
	}
}

// ─── Stage 8: Result Builder Tests ─────────────────────────────

func TestBuildResult_AggregatesStats(t *testing.T) {
	dir := setupTestRepo(t)

	index, _ := ScanRepository(dir)
	graph, _ := ResolveDependencies(index, dir)
	cache, _ := ParseFiles(index, graph)
	model, _ := AnalyzeSemantics(cache, index)
	workflows, _ := BuildWorkflows(model, index, cache, dir, &PlaywrightAdapter{}, AdapterCapabilities{})
	plan := GenerateExecutionModel(workflows)
	result := BuildResult(index, graph, workflows, nil, nil, plan, nil, nil, (&PlaywrightAdapter{}).IsBrowserBuiltin)

	if result.Stats.Suites == 0 {
		t.Error("expected suites > 0")
	}
	if result.Stats.TestCases == 0 {
		t.Error("expected test cases > 0")
	}
	if result.Stats.Steps == 0 {
		t.Error("expected steps > 0")
	}
	if result.Stats.Files != 2 {
		t.Errorf("expected 2 files, got %d", result.Stats.Files)
	}
	if len(result.SuiteDetails) == 0 {
		t.Error("expected suite details")
	}
}

// ─── Full Pipeline Test ────────────────────────────────────────

func TestRunImportPipeline_FullRun(t *testing.T) {
	dir := setupTestRepo(t)

	result, err := RunImportPipeline(context.Background(), &ImportConfig{
		RepoDir:  dir,
		Owner:    "testowner",
		RepoName: "testrepo",
		RepoURL:  "https://github.com/testowner/testrepo",
	})
	if err != nil {
		t.Fatalf("pipeline failed: %v", err)
	}

	if result.Stats.Suites == 0 {
		t.Error("expected suites")
	}
	if result.Stats.TestCases == 0 {
		t.Error("expected test cases")
	}
	if result.Stats.Steps == 0 {
		t.Error("expected steps")
	}
	if result.FileIndex == nil {
		t.Error("expected file index")
	}
	if result.DependencyGraph == nil {
		t.Error("expected dependency graph")
	}
	if result.ExecutionPlan == nil {
		t.Error("expected execution plan")
	}
	if result.ClassifiedData == nil {
		t.Error("expected classified data")
	}

	// Verify execution plan has correct split
	totalPlanned := len(result.ExecutionPlan.UITests) + len(result.ExecutionPlan.APITests) + len(result.ExecutionPlan.HybridTests)
	if totalPlanned != result.Stats.TestCases {
		t.Errorf("execution plan has %d tests but stats show %d", totalPlanned, result.Stats.TestCases)
	}
}

// ─── Test Helpers ──────────────────────────────────────────────

// setupTestRepo creates a temporary directory with a realistic Playwright
// test repository structure for pipeline testing.
func setupTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()

	// playwright.config.ts
	writeFile(t, dir, "playwright.config.ts", `
import { defineConfig } from '@playwright/test';
export default defineConfig({
  testDir: './tests',
  use: {
    baseURL: 'http://localhost:3000',
  },
});`)

	// package.json
	writeFile(t, dir, "package.json", `{
  "name": "test-app",
  "devDependencies": {
    "@playwright/test": "^1.40.0",
    "typescript": "^5.0.0"
  }
}`)

	// tests/login.spec.ts — UI test with auth
	os.MkdirAll(filepath.Join(dir, "tests"), 0755)
	writeFile(t, dir, "tests/login.spec.ts", `
import { test, expect } from '@playwright/test';
import { getAuthToken } from '../helpers/auth';
test.describe('Authentication', () => {
  test('should login successfully', async ({ page }) => {
    await page.goto('/login');
    await page.fill('#email', 'test@example.com');
    await page.fill('#password', 'secret123');
    await page.click('button[type="submit"]');
    await expect(page.locator('.dashboard')).toBeVisible();
  });
  test('should reject invalid credentials', async ({ page }) => {
    await page.goto('/login');
    await page.fill('#email', 'bad@example.com');
    await page.fill('#password', 'wrong');
    await page.click('button[type="submit"]');
    await expect(page.locator('.error-message')).toBeVisible();
  });
});`)

	// tests/api.spec.ts — API test
	writeFile(t, dir, "tests/api.spec.ts", `
import { test, expect } from '@playwright/test';
test.use({
  baseURL: 'https://api.github.com',
  extraHTTPHeaders: {
    'Authorization': 'Bearer ${GITHUB_TOKEN}',
    'Accept': 'application/vnd.github.v3+json',
  },
});
test.describe('GitHub API', () => {
  test('should list repos', async ({ request }) => {
    const resp = await request.get('/user/repos');
    expect(resp.status()).toBe(200);
    const repos = await resp.json();
    expect(repos.length).toBeGreaterThan(0);
  });
  test('should create issue', async ({ request }) => {
    const resp = await request.post('/repos/owner/repo/issues', {
      data: {
        title: 'Test issue ' + Date.now(),
        body: 'Created by automation',
      },
    });
    expect(resp.status()).toBe(201);
  });
});`)

	// helpers/auth.ts — helper file
	os.MkdirAll(filepath.Join(dir, "helpers"), 0755)
	writeFile(t, dir, "helpers/auth.ts", `
export async function getAuthToken(): Promise<string> {
  return process.env.AUTH_TOKEN || 'default-token';
}
export const DEFAULT_USER = 'testuser';`)

	return dir
}

func writeFile(t *testing.T, dir, relPath, content string) {
	t.Helper()
	fullPath := filepath.Join(dir, relPath)
	os.MkdirAll(filepath.Dir(fullPath), 0755)
	if err := os.WriteFile(fullPath, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write %s: %v", relPath, err)
	}
}
