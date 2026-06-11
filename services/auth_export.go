package services

import (
	"fmt"
	"sort"
	"strings"

	"github.com/plate-platform/assure-api/models"
)

// PlaywrightAuthFixture renders a Playwright authentication fixture for a
// login-gated project (Issue 2b). It returns the contents of two files:
//
//	auth.setup.ts        — a Playwright setup project that runs the configured
//	                       login steps and saves storageState to .auth/user.json.
//	playwright.config.ts — wires the setup project as a dependency and applies the
//	                       saved storageState to the test project, so the exported
//	                       test bodies (which contain NO inline login, consistent
//	                       with the runner auto-login design) run authenticated.
//
// Credentials are NEVER embedded: every login value that references a variable
// key resolves to process.env[KEY]. The caller supplies them as env vars.
// Returns empty strings when the project is not login-gated.
func (e *ExporterService) PlaywrightAuthFixture(cfg *models.ProjectAuthConfig) (authSetupTS string, playwrightConfigTS string) {
	if !cfg.IsAuthEnabled() {
		return "", ""
	}

	// Collect the env keys the fixture needs, for the header comment.
	keySet := map[string]bool{}
	for _, st := range cfg.LoginSteps {
		if st.ValueKey != "" {
			keySet[st.ValueKey] = true
		}
	}
	keys := make([]string, 0, len(keySet))
	for k := range keySet {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var b strings.Builder
	b.WriteString("import { test as setup, expect } from '@playwright/test';\n")
	b.WriteString("import path from 'path';\n\n")
	b.WriteString("// Authentication setup — generated from the project's auth_config (Issue 2b).\n")
	b.WriteString("// Credentials are read from environment variables, never hard-coded.\n")
	if len(keys) > 0 {
		b.WriteString("// Required env vars: " + strings.Join(keys, ", ") + "\n")
		b.WriteString("//   e.g.  " + envExample(keys) + " npx playwright test\n")
	}
	b.WriteString("\nconst authFile = path.join(__dirname, '.auth', 'user.json');\n\n")
	b.WriteString("setup('authenticate', async ({ page }) => {\n")
	for _, st := range cfg.LoginSteps {
		b.WriteString(authStepToPlaywrightTS(st))
	}
	// Success detection — mirrors the runtime ApplyAuth ordering.
	if cfg.PostLoginURLPattern != "" {
		b.WriteString(fmt.Sprintf("  await page.waitForURL(new RegExp('%s'));\n", escapeString(cfg.PostLoginURLPattern)))
	}
	if cfg.SuccessSelector != "" {
		b.WriteString(fmt.Sprintf("  await expect(page.locator('%s')).toBeVisible();\n", escapeString(cfg.SuccessSelector)))
	}
	if cfg.PostLoginURLPattern == "" && cfg.SuccessSelector == "" {
		b.WriteString("  // No success selector / post-login URL configured — wait for the network to settle.\n")
		b.WriteString("  await page.waitForLoadState('networkidle');\n")
	}
	b.WriteString("  await page.context().storageState({ path: authFile });\n")
	b.WriteString("});\n")

	playwrightConfigTS = `import { defineConfig, devices } from '@playwright/test';
import path from 'path';

// Generated for a login-gated project (Issue 2b). The 'setup' project runs
// auth.setup.ts once to establish a session (saved as storageState); the test
// project depends on it and reuses that session, so test bodies need no login.
const authFile = path.join(__dirname, '.auth', 'user.json');

export default defineConfig({
  projects: [
    { name: 'setup', testMatch: /auth\.setup\.ts/ },
    {
      name: 'chromium',
      use: { ...devices['Desktop Chrome'], storageState: authFile },
      dependencies: ['setup'],
    },
  ],
});
`
	return b.String(), playwrightConfigTS
}

// authStepToPlaywrightTS renders one auth_config login step as a Playwright line.
// fill/select credential values resolve to process.env[KEY] — never literals.
func authStepToPlaywrightTS(st models.AuthStep) string {
	const indent = "  "
	switch st.Action {
	case models.AuthActionNavigate:
		return fmt.Sprintf("%sawait page.goto('%s');\n", indent, escapeString(st.Value))
	case models.AuthActionFill:
		return fmt.Sprintf("%sawait page.locator('%s').fill(%s);\n", indent, escapeString(st.Selector), authValueExprTS(st))
	case models.AuthActionClick:
		return fmt.Sprintf("%sawait page.locator('%s').click();\n", indent, escapeString(st.Selector))
	case models.AuthActionPress:
		return fmt.Sprintf("%sawait page.keyboard.press('%s');\n", indent, escapeString(st.Value))
	case models.AuthActionSelect:
		return fmt.Sprintf("%sawait page.locator('%s').selectOption(%s);\n", indent, escapeString(st.Selector), authValueExprTS(st))
	case models.AuthActionWaitForSelector:
		return fmt.Sprintf("%sawait page.locator('%s').waitFor({ state: 'visible' });\n", indent, escapeString(st.Selector))
	default:
		return fmt.Sprintf("%s// unsupported auth action: %s\n", indent, st.Action)
	}
}

// authValueExprTS returns the TS value expression for a step: an env lookup when
// the step references a variable key (credentials), else an escaped literal.
func authValueExprTS(st models.AuthStep) string {
	if st.ValueKey != "" {
		return fmt.Sprintf("process.env['%s'] ?? ''", escapeString(st.ValueKey))
	}
	return fmt.Sprintf("'%s'", escapeString(st.Value))
}

func envExample(keys []string) string {
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + "=..."
	}
	return strings.Join(parts, " ")
}
