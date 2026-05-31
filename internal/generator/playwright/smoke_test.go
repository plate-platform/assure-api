package playwright

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/plate-platform/assure-api/models"
)

// TestRender_PlaywrightListSmoke runs `npx playwright test --list` against a
// freshly-generated workspace to prove the output is structurally valid
// Playwright TypeScript — `--list` parses the specs and prints test names
// without launching a browser, so it's fast (~10s) and network-bounded only by
// the one-time `npm install`.
//
// Disabled by default. Enable in CI by setting:
//
//	ASSURE_PLAYWRIGHT_SMOKE=1 go test ./internal/generator/playwright/...
//
// Requires npm + npx on PATH. Skips if either is missing.
func TestRender_PlaywrightListSmoke(t *testing.T) {
	if os.Getenv("ASSURE_PLAYWRIGHT_SMOKE") != "1" {
		t.Skip("set ASSURE_PLAYWRIGHT_SMOKE=1 to run the playwright --list smoke")
	}
	if _, err := exec.LookPath("npx"); err != nil {
		t.Skip("npx not available on PATH")
	}

	p := Project{
		BaseURL: "https://example.com",
		Suites: []Suite{
			suiteCase("Auth", "tc-login", "Login", "tc-login"),
			suiteCase("Auth", "tc-logout", "Logout", "tc-logout"),
			{
				ID:   "suite-orders",
				Name: "Orders",
				Cases: []models.TestCase{{
					ID:        "tc-checkout",
					Name:      "Checkout",
					CreatedAt: mkTime(0),
					Steps: []models.TestStep{
						{Type: "navigate", URL: "/cart"},
						{Type: "click", Selector: "[data-testid='checkout']"},
						{Type: "assert_visible", Selector: "h1"},
					},
				}},
			},
		},
	}
	files := mustRender(t, p)

	tmp := t.TempDir()
	for _, f := range files {
		dest := filepath.Join(tmp, filepath.FromSlash(f.Path))
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(dest, f.Content, 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}

	// `npm install` first — `--list` needs @playwright/test resolved.
	install := exec.Command("npm", "install", "--no-audit", "--no-fund")
	install.Dir = tmp
	if out, err := install.CombinedOutput(); err != nil {
		t.Fatalf("npm install: %v\n%s", err, out)
	}

	list := exec.Command("npx", "playwright", "test", "--list")
	list.Dir = tmp
	out, err := list.CombinedOutput()
	if err != nil {
		t.Fatalf("npx playwright test --list: %v\n%s", err, out)
	}
	t.Logf("playwright --list output:\n%s", out)
}
