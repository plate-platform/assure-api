package playwright

import (
	"strings"
	"testing"
	"time"

	"github.com/plate-platform/assure-api/models"
)

// mkTime returns a stable *time.Time so test cases produce deterministic
// ordering without depending on real wall-clock values.
func mkTime(min int) *time.Time {
	t := time.Date(2026, 5, 24, 12, min, 0, 0, time.UTC)
	return &t
}

// mustRender wraps Render and fails the test on error.
func mustRender(t *testing.T, p Project) []File {
	t.Helper()
	files, err := Render(p)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	return files
}

// findFile returns the byte body of the first file matching path, or fails.
func findFile(t *testing.T, files []File, path string) string {
	t.Helper()
	for _, f := range files {
		if f.Path == path {
			return string(f.Content)
		}
	}
	var paths []string
	for _, f := range files {
		paths = append(paths, f.Path)
	}
	t.Fatalf("file %q not found; got: %v", path, paths)
	return ""
}

func TestRender_BaseURLRequired(t *testing.T) {
	t.Parallel()
	if _, err := Render(Project{BaseURL: ""}); err == nil {
		t.Fatal("expected error when BaseURL is empty; got nil")
	}
}

func TestRender_StaticFiles(t *testing.T) {
	t.Parallel()
	files := mustRender(t, Project{BaseURL: "https://example.com"})
	// Static files appear in every workspace, even with zero test cases.
	want := []string{"package.json", "playwright.config.ts", "README.md"}
	got := map[string]bool{}
	for _, f := range files {
		got[f.Path] = true
	}
	for _, w := range want {
		if !got[w] {
			t.Errorf("missing required file: %s", w)
		}
	}
}

func TestRender_PackageJSONDeterministic(t *testing.T) {
	t.Parallel()
	a := mustRender(t, Project{BaseURL: "https://example.com"})
	b := mustRender(t, Project{BaseURL: "https://example.com"})
	if findFile(t, a, "package.json") != findFile(t, b, "package.json") {
		t.Error("package.json differs across runs")
	}
}

func TestRender_NavigationStep(t *testing.T) {
	t.Parallel()
	files := mustRender(t, projectWith(t,
		"Auth", "login",
		[]models.TestStep{
			{Type: "navigate", URL: "/login"},
		},
	))
	body := findFile(t, files, "tests/auth/login.spec.ts")
	if !strings.Contains(body, "await page.goto('/login');") {
		t.Errorf("expected navigate goto in body:\n%s", body)
	}
	if !strings.Contains(body, "// assure-test-case-id: tc-login") {
		t.Errorf("expected assure-test-case-id comment in body:\n%s", body)
	}
}

func TestRender_LoginFlow(t *testing.T) {
	t.Parallel()
	files := mustRender(t, projectWith(t,
		"Auth", "login",
		[]models.TestStep{
			{Type: "navigate", URL: "/login"},
			{Type: "fill", Selector: "#email", SelectorType: "css", Value: "user@example.com"},
			{Type: "fill", Selector: "#password", SelectorType: "css", ValueSource: models.StepValueSourceEnv, ValueKey: "PASSWORD"},
			{Type: "click", Selector: "[data-testid='login']", SelectorType: "css"},
			{Type: "assert_text", Selector: "h1", SelectorType: "css", Value: "Dashboard"},
		},
	))
	body := findFile(t, files, "tests/auth/login.spec.ts")
	wantLines := []string{
		"await page.goto('/login');",
		"await page.locator('#email').fill('user@example.com');",
		"await page.locator('#password').fill(process.env.PASSWORD ?? '');",
		"await page.locator('[data-testid=\\'login\\']').click();",
		"await expect(page.locator('h1')).toHaveText('Dashboard');",
	}
	for _, line := range wantLines {
		if !strings.Contains(body, line) {
			t.Errorf("missing line %q in body:\n%s", line, body)
		}
	}
}

func TestRender_VerbCoverage(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		step models.TestStep
		want string
	}{
		{"check", models.TestStep{Type: "check", Selector: "#agree"}, "await page.locator('#agree').check();"},
		{"press_key", models.TestStep{Type: "press_key", Selector: "input", Value: "Enter"}, "await page.locator('input').press('Enter');"},
		{"select", models.TestStep{Type: "select", Selector: "select", Value: "us"}, "await page.locator('select').selectOption('us');"},
		{"assert_contains", models.TestStep{Type: "assert_contains", Selector: ".msg", Value: "welcome"}, "await expect(page.locator('.msg')).toContainText('welcome');"},
		{"assert_visible", models.TestStep{Type: "assert_visible", Selector: ".banner"}, "await expect(page.locator('.banner')).toBeVisible();"},
		{"assert_hidden", models.TestStep{Type: "assert_hidden", Selector: ".loading"}, "await expect(page.locator('.loading')).toBeHidden();"},
		{"wait_for_visible_no_timeout", models.TestStep{Type: "wait_for_visible", Selector: ".ready"}, "await expect(page.locator('.ready')).toBeVisible();"},
		{"wait_for_visible_with_timeout", models.TestStep{Type: "wait_for_visible", Selector: ".ready", Timeout: 5000}, "await expect(page.locator('.ready')).toBeVisible({ timeout: 5000 });"},
		{"assert_title", models.TestStep{Type: "assert_title", Value: "Home"}, "await expect(page).toHaveTitle('Home');"},
		{"screenshot", models.TestStep{Type: "screenshot", Value: "checkout.png"}, "await page.screenshot({ path: 'checkout.png' });"},
		{"double_click", models.TestStep{Type: "double_click", Selector: ".file"}, "await page.locator('.file').dblclick();"},
		{"right_click", models.TestStep{Type: "right_click", Selector: ".menu"}, "await page.locator('.menu').click({ button: 'right' });"},
		{"wait_timeout", models.TestStep{Type: "wait", Timeout: 1000}, "await page.waitForTimeout(1000);"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			files := mustRender(t, projectWith(t, "Verbs", "test", []models.TestStep{tc.step}))
			body := findFile(t, files, "tests/verbs/test.spec.ts")
			if !strings.Contains(body, tc.want) {
				t.Errorf("missing emitted line %q in body:\n%s", tc.want, body)
			}
		})
	}
}

func TestRender_AssertURL(t *testing.T) {
	t.Parallel()
	// URL with regex metacharacters must be escaped.
	files := mustRender(t, projectWith(t, "URL", "test", []models.TestStep{
		{Type: "assert_url_contains", Value: "/login?next=/home.html"},
	}))
	body := findFile(t, files, "tests/url/test.spec.ts")
	if !strings.Contains(body, `new RegExp('/login\\?next=/home\\.html')`) {
		t.Errorf("expected escaped regex; body:\n%s", body)
	}
}

func TestRender_EnvValueOnly(t *testing.T) {
	t.Parallel()
	// ValueSource=env emits process.env.<KEY> ?? '' regardless of Value.
	files := mustRender(t, projectWith(t, "Auth", "pw", []models.TestStep{
		{Type: "fill", Selector: "#pw", ValueSource: models.StepValueSourceEnv, ValueKey: "SECRET"},
	}))
	body := findFile(t, files, "tests/auth/pw.spec.ts")
	if !strings.Contains(body, "process.env.SECRET ?? ''") {
		t.Errorf("env value source not emitted:\n%s", body)
	}
}

func TestRender_MultiSuiteLayout(t *testing.T) {
	t.Parallel()
	p := Project{
		BaseURL: "https://example.com",
		Suites: []Suite{
			suiteCase("Auth", "tc1", "Login", "tc-1"),
			suiteCase("Billing", "tc2", "Checkout", "tc-2"),
		},
	}
	files := mustRender(t, p)
	if findFile(t, files, "tests/auth/login.spec.ts") == "" {
		t.Fatal("auth/login.spec.ts missing")
	}
	if findFile(t, files, "tests/billing/checkout.spec.ts") == "" {
		t.Fatal("billing/checkout.spec.ts missing")
	}
}

func TestRender_NameCollision(t *testing.T) {
	t.Parallel()
	// Two test cases in the same suite with identical names must produce
	// distinct deterministic filenames suffixed with their case IDs.
	p := Project{
		BaseURL: "https://example.com",
		Suites: []Suite{{
			ID:   "suite-1",
			Name: "Smoke",
			Cases: []models.TestCase{
				{ID: "tc-a", Name: "Login", CreatedAt: mkTime(0), Steps: []models.TestStep{{Type: "navigate", URL: "/a"}}},
				{ID: "tc-b", Name: "Login", CreatedAt: mkTime(1), Steps: []models.TestStep{{Type: "navigate", URL: "/b"}}},
			},
		}},
	}
	files := mustRender(t, p)
	// Both colliding files must be present (the unsuffixed "login.spec.ts" must NOT).
	hasSuffix := 0
	hasUnsuffixed := false
	for _, f := range files {
		if f.Path == "tests/smoke/login.spec.ts" {
			hasUnsuffixed = true
		}
		if strings.HasPrefix(f.Path, "tests/smoke/login-") && strings.HasSuffix(f.Path, ".spec.ts") {
			hasSuffix++
		}
	}
	if hasUnsuffixed {
		t.Error("unsuffixed file should not exist when collision detected")
	}
	if hasSuffix != 2 {
		t.Errorf("expected 2 suffixed files; got %d", hasSuffix)
	}
}

func TestRender_OrphanSuite(t *testing.T) {
	t.Parallel()
	// A test case in a suite with an empty Name should land under
	// tests/_uncategorized/.
	p := Project{
		BaseURL: "https://example.com",
		Suites: []Suite{{ID: "suite-orphan", Name: "", Cases: []models.TestCase{
			{ID: "tc-x", Name: "Solo", Steps: []models.TestStep{{Type: "navigate", URL: "/"}}},
		}}},
	}
	files := mustRender(t, p)
	if findFile(t, files, "tests/_uncategorized/solo.spec.ts") == "" {
		t.Fatal("expected solo spec under _uncategorized/")
	}
}

func TestRender_Determinism(t *testing.T) {
	t.Parallel()
	// Running Render twice on the same input must produce byte-identical
	// output across all files.
	p := Project{
		BaseURL: "https://example.com",
		Suites: []Suite{
			suiteCase("Auth", "tc-login", "Login", "tc-login"),
			suiteCase("Auth", "tc-logout", "Logout", "tc-logout"),
		},
	}
	a := mustRender(t, p)
	b := mustRender(t, p)
	if len(a) != len(b) {
		t.Fatalf("file count differs: %d vs %d", len(a), len(b))
	}
	for i := range a {
		if a[i].Path != b[i].Path {
			t.Errorf("file %d path drift: %q vs %q", i, a[i].Path, b[i].Path)
		}
		if string(a[i].Content) != string(b[i].Content) {
			t.Errorf("file %s content drift", a[i].Path)
		}
	}
}

func TestRender_PathTraversalInSuiteName(t *testing.T) {
	t.Parallel()
	// A maliciously-crafted suite name shouldn't be able to escape tests/.
	p := Project{
		BaseURL: "https://example.com",
		Suites: []Suite{{ID: "s1", Name: "../../etc/passwd", Cases: []models.TestCase{
			{ID: "tc1", Name: "x", Steps: []models.TestStep{{Type: "navigate", URL: "/"}}},
		}}},
	}
	files := mustRender(t, p)
	for _, f := range files {
		if strings.Contains(f.Path, "..") {
			t.Errorf("file path %q must not contain ..", f.Path)
		}
	}
}

// projectWith builds a single-suite, single-test-case project around the given
// step list. Suite/test slugs are derived from suiteName/testName so callers
// can use them to look up the rendered file.
func projectWith(t *testing.T, suiteName, testName string, steps []models.TestStep) Project {
	t.Helper()
	return Project{
		BaseURL: "https://example.com",
		Suites: []Suite{{
			ID:   "suite-" + suiteName,
			Name: suiteName,
			Cases: []models.TestCase{{
				ID:        "tc-" + testName,
				Name:      testName,
				CreatedAt: mkTime(0),
				Steps:     steps,
			}},
		}},
	}
}

// suiteCase builds a Suite containing one TestCase.
func suiteCase(suiteName, caseID, caseName, fallback string) Suite {
	return Suite{
		ID:   "suite-" + suiteName,
		Name: suiteName,
		Cases: []models.TestCase{{
			ID:        caseID,
			Name:      caseName,
			CreatedAt: mkTime(0),
			Steps:     []models.TestStep{{Type: "navigate", URL: "/"}},
		}},
	}
}
