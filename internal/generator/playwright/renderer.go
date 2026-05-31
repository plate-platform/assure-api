// Package playwright renders a project's native test cases into a Playwright
// TypeScript workspace tree. The output is byte-deterministic given identical
// inputs — same project + steps produce the same WorkspaceChecksum.
package playwright

import (
	"fmt"
	"sort"
	"strings"

	"github.com/plate-platform/assure-api/models"
)

// GeneratorID is stamped into the workspaces row on finalize and into the
// per-spec header comment so post-MVP tooling can detect generator drift.
const GeneratorID = "playwright_ts_v1"

// File is one entry in the rendered workspace tree. Path is workspace-relative
// with forward slashes; Content is the byte-exact file body.
type File struct {
	Path    string
	Content []byte
}

// Project is the input the renderer needs. It's a flat snapshot loaded by the
// caller before disk work begins (the renderer must not touch the DB).
type Project struct {
	BaseURL string
	Suites  []Suite
}

// Suite groups TestCases under a stable sort key.
type Suite struct {
	ID        string
	Name      string
	SortOrder int
	CreatedAt string // RFC3339 string for stable lexicographic sort fallback
	Cases     []models.TestCase
}

// Render returns the file tree (workspace-relative paths, byte-exact content)
// for the supplied project. The output is deterministic and includes:
//
//   - package.json
//   - playwright.config.ts
//   - README.md
//   - tests/<suite-slug>/<test-slug>.spec.ts (one per test case)
//
// Slug collisions within a suite are resolved by appending a stable 6-char
// hash suffix to ALL colliding siblings.
func Render(p Project) ([]File, error) {
	if strings.TrimSpace(p.BaseURL) == "" {
		// Defence in depth — the API layer should already block this.
		return nil, fmt.Errorf("project base_url is required for generation")
	}

	files := []File{
		{Path: "package.json", Content: []byte(packageJSON)},
		{Path: "playwright.config.ts", Content: []byte(playwrightConfig)},
		{Path: "README.md", Content: []byte(readme)},
		{Path: "assure-steps-reporter.cjs", Content: []byte(stepReporter)},
	}

	suites := make([]Suite, len(p.Suites))
	copy(suites, p.Suites)
	sort.SliceStable(suites, func(i, j int) bool {
		if suites[i].SortOrder != suites[j].SortOrder {
			return suites[i].SortOrder < suites[j].SortOrder
		}
		if suites[i].CreatedAt != suites[j].CreatedAt {
			return suites[i].CreatedAt < suites[j].CreatedAt
		}
		return suites[i].ID < suites[j].ID
	})

	// Build a parent slug → set-of-base-slugs map so we can detect collisions
	// in two passes: first to count, then to suffix every member of a
	// colliding group.
	suiteSlugCounts := map[string]int{}
	suiteSlugByID := make(map[string]string, len(suites))
	for _, s := range suites {
		base := suiteSlug(s)
		suiteSlugByID[s.ID] = base
		suiteSlugCounts[base]++
	}

	for _, s := range suites {
		base := suiteSlugByID[s.ID]
		dir := base
		if suiteSlugCounts[base] > 1 {
			dir = AppendCollisionSuffix(base, s.ID)
		}

		// Validate, sort, and slug test cases in this suite.
		cases := make([]models.TestCase, len(s.Cases))
		copy(cases, s.Cases)
		sort.SliceStable(cases, func(i, j int) bool {
			// Prefer CreatedAt; fall back to ID for absolute determinism.
			if cases[i].CreatedAt != nil && cases[j].CreatedAt != nil &&
				!cases[i].CreatedAt.Equal(*cases[j].CreatedAt) {
				return cases[i].CreatedAt.Before(*cases[j].CreatedAt)
			}
			return cases[i].ID < cases[j].ID
		})

		caseSlugCounts := map[string]int{}
		caseSlugByID := make(map[string]string, len(cases))
		for _, tc := range cases {
			base := Slug(tc.Name, tc.ID)
			caseSlugByID[tc.ID] = base
			caseSlugCounts[base]++
		}

		for _, tc := range cases {
			for i := range tc.Steps {
				if err := models.ValidateStep(&tc.Steps[i]); err != nil {
					return nil, fmt.Errorf("suite %q test %q step %d: %s",
						s.Name, tc.Name, i+1, err.Error())
				}
			}
			base := caseSlugByID[tc.ID]
			file := base
			if caseSlugCounts[base] > 1 {
				file = AppendCollisionSuffix(base, tc.ID)
			}
			path := "tests/" + dir + "/" + file + ".spec.ts"
			body, err := renderSpec(tc)
			if err != nil {
				return nil, fmt.Errorf("render spec %q: %w", tc.Name, err)
			}
			files = append(files, File{Path: path, Content: []byte(body)})
		}
	}

	// Sort the file list for deterministic checksum input ordering. The
	// generator's caller hashes (path, sha256(content)) pairs in this order.
	sort.SliceStable(files, func(i, j int) bool {
		return files[i].Path < files[j].Path
	})

	return files, nil
}

func suiteSlug(s Suite) string {
	if strings.TrimSpace(s.Name) == "" {
		return "_uncategorized"
	}
	return Slug(s.Name, s.ID)
}

// renderSpec returns the byte-exact contents of a single .spec.ts file for the
// given test case. The header includes a stable assure-test-case-id comment so
// post-MVP JSON-reporter ingestion can match results back to native records.
func renderSpec(tc models.TestCase) (string, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "// assure-test-case-id: %s\n", tc.ID)
	b.WriteString("// Generated by Assure (")
	b.WriteString(GeneratorID)
	b.WriteString("). Do not edit unless the workspace is detached.\n\n")
	b.WriteString("import { test, expect } from '@playwright/test';\n\n")
	fmt.Fprintf(&b, "test(%s, async ({ page }) => {\n", tsString(tc.Name))
	body, err := renderStepBody(tc.Steps)
	if err != nil {
		return "", err
	}
	if body == "" {
		b.WriteString("  // No steps defined for this test case.\n")
	} else {
		b.WriteString(body)
	}
	b.WriteString("});\n")
	return b.String(), nil
}

// renderStepBody produces the indented body of the test() function. Each line
// is prefixed with two spaces. Steps are emitted in the order they appear in
// the slice — the caller has already validated.
func renderStepBody(steps []models.TestStep) (string, error) {
	var b strings.Builder
	for i, step := range steps {
		line, err := renderStep(&step)
		if err != nil {
			return "", fmt.Errorf("step %d: %w", i+1, err)
		}
		if line == "" {
			continue
		}
		lines := strings.Split(strings.TrimRight(line, "\n"), "\n")
		// Comment-only output (unsupported-verb TODO, skipped wait) is emitted
		// directly — wrapping a no-op in test.step() would add an empty step to
		// the run report.
		if strings.HasPrefix(strings.TrimSpace(lines[0]), "//") {
			for _, s := range lines {
				b.WriteString("  ")
				b.WriteString(s)
				b.WriteString("\n")
			}
			continue
		}
		// Wrap each real action in test.step() so the runner's step reporter
		// records per-action status, labelled by the native step description.
		// The label is the only thing the report ties back to the native step.
		fmt.Fprintf(&b, "  await test.step(%s, async () => {\n", tsString(stepLabel(&step, i)))
		for _, s := range lines {
			b.WriteString("    ")
			b.WriteString(s)
			b.WriteString("\n")
		}
		b.WriteString("  });\n")
	}
	return b.String(), nil
}

// stepLabel is the human-readable label for a test.step() wrapper — the native
// step's Description, falling back to a positional label when none is set.
func stepLabel(step *models.TestStep, idx int) string {
	if d := strings.TrimSpace(step.Description); d != "" {
		return d
	}
	return fmt.Sprintf("Step %d", idx+1)
}

// renderStep maps a single TestStep to its Playwright TypeScript equivalent.
// Returns the empty string for steps that intentionally produce no code (e.g.
// an unrecognised verb in MVP just emits a TODO comment so the test stays
// structurally valid).
func renderStep(step *models.TestStep) (string, error) {
	verb := models.NormalizeStepVerb(step)
	loc := renderLocator(step)
	val := renderValue(step)

	switch verb {
	case models.StepNavigate:
		target := step.URL
		if target == "" {
			target = step.Value
		}
		if target == "" {
			target = "/"
		}
		return fmt.Sprintf("await page.goto(%s);", tsString(target)), nil

	case models.StepClick:
		if loc == "" {
			return "", fmt.Errorf("click step requires a selector")
		}
		return fmt.Sprintf("await %s.click();", loc), nil

	case models.StepDoubleClick:
		if loc == "" {
			return "", fmt.Errorf("double_click step requires a selector")
		}
		return fmt.Sprintf("await %s.dblclick();", loc), nil

	case models.StepRightClick:
		if loc == "" {
			return "", fmt.Errorf("right_click step requires a selector")
		}
		return fmt.Sprintf("await %s.click({ button: 'right' });", loc), nil

	case models.StepFill:
		if loc == "" {
			return "", fmt.Errorf("fill step requires a selector")
		}
		return fmt.Sprintf("await %s.fill(%s);", loc, val), nil

	case models.StepSelect:
		if loc == "" {
			return "", fmt.Errorf("select step requires a selector")
		}
		return fmt.Sprintf("await %s.selectOption(%s);", loc, val), nil

	case models.StepCheck:
		if loc == "" {
			return "", fmt.Errorf("check step requires a selector")
		}
		return fmt.Sprintf("await %s.check();", loc), nil

	case models.StepPressKey:
		if loc == "" {
			loc = "page"
		}
		if val == "''" {
			return "", fmt.Errorf("press_key step requires a value")
		}
		return fmt.Sprintf("await %s.press(%s);", loc, val), nil

	case models.StepGetText:
		// get_text captures an element's text into a variable (the step's Value
		// holds the variable name, not a literal). A later assert may reference
		// it; if not, an unused const is harmless under Playwright's esbuild
		// loader.
		if loc == "" {
			return todoComment(step, verb), nil
		}
		if ident := tsIdent(step.Value); ident != "" {
			return fmt.Sprintf("const %s = await %s.textContent();", ident, loc), nil
		}
		return fmt.Sprintf("await %s.textContent();", loc), nil

	case models.StepWait:
		if step.Timeout > 0 {
			return fmt.Sprintf("await page.waitForTimeout(%d);", step.Timeout), nil
		}
		if loc != "" {
			// Defensive: a wait with a selector but no timeout becomes a
			// visibility wait at Playwright's default timeout.
			return fmt.Sprintf("await expect(%s).toBeVisible();", loc), nil
		}
		return "// wait step skipped: no timeout or selector", nil

	case models.StepWaitForVisible:
		if loc == "" {
			return "", fmt.Errorf("wait_for_visible step requires a selector")
		}
		if step.Timeout > 0 {
			return fmt.Sprintf("await expect(%s).toBeVisible({ timeout: %d });", loc, step.Timeout), nil
		}
		return fmt.Sprintf("await expect(%s).toBeVisible();", loc), nil

	case models.StepAssertText:
		if loc == "" {
			return "", fmt.Errorf("assert_text step requires a selector")
		}
		return fmt.Sprintf("await expect(%s).toHaveText(%s);", loc, val), nil

	case models.StepAssertContains:
		if loc == "" {
			return "", fmt.Errorf("assert_contains step requires a selector")
		}
		return fmt.Sprintf("await expect(%s).toContainText(%s);", loc, val), nil

	case models.StepAssertVisible:
		if loc == "" {
			return "", fmt.Errorf("assert_visible step requires a selector")
		}
		return fmt.Sprintf("await expect(%s).toBeVisible();", loc), nil

	case models.StepAssertHidden:
		if loc == "" {
			return "", fmt.Errorf("assert_hidden step requires a selector")
		}
		return fmt.Sprintf("await expect(%s).toBeHidden();", loc), nil

	case models.StepAssertURL:
		needle := step.Value
		if needle == "" {
			needle = step.URL
		}
		return fmt.Sprintf("await expect(page).toHaveURL(new RegExp(%s));", tsString(escapeRegex(needle))), nil

	case models.StepAssertTitle:
		return fmt.Sprintf("await expect(page).toHaveTitle(%s);", val), nil

	case models.StepScreenshot:
		name := step.Value
		if name == "" {
			name = "screenshot.png"
		}
		return fmt.Sprintf("await page.screenshot({ path: %s });", tsString(name)), nil

	default:
		return todoComment(step, verb), nil
	}
}

// todoComment renders an actionable TODO for a step the generator can't ground
// into Playwright code (unknown verb, or a verb that needs a selector it
// doesn't have). The step's Description is appended so the user knows what the
// manual step was meant to verify.
func todoComment(step *models.TestStep, verb string) string {
	if d := strings.TrimSpace(step.Description); d != "" {
		return fmt.Sprintf("// TODO: unsupported step %q in playwright_ts_v1 — %s", verb, d)
	}
	return fmt.Sprintf("// TODO: unsupported step type %q in playwright_ts_v1", verb)
}

// tsIdent sanitizes s into a valid JavaScript identifier for capturing values
// from get_text steps. Drops characters that aren't legal in an identifier and
// prefixes a leading digit with '_'. Returns "" when nothing usable remains.
func tsIdent(s string) string {
	var b strings.Builder
	for i, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r == '_', r == '$':
			b.WriteRune(r)
		case r >= '0' && r <= '9':
			if i == 0 {
				b.WriteByte('_')
			}
			b.WriteRune(r)
		}
	}
	return b.String()
}

// renderLocator returns the Playwright locator expression for a step, or "" if
// the step has no selector. Selector type defaults to css if blank.
func renderLocator(step *models.TestStep) string {
	sel := strings.TrimSpace(step.Selector)
	if sel == "" {
		return ""
	}
	switch strings.ToLower(step.SelectorType) {
	case "", "css":
		return fmt.Sprintf("page.locator(%s)", tsString(sel))
	case "xpath":
		return fmt.Sprintf("page.locator(%s)", tsString("xpath="+sel))
	case "text":
		return fmt.Sprintf("page.locator(%s)", tsString("text="+sel))
	case "role":
		return fmt.Sprintf("page.getByRole(%s as any)", tsString(sel))
	default:
		return fmt.Sprintf("page.locator(%s)", tsString(sel))
	}
}

// renderValue resolves a step's input value into its TypeScript expression.
// Returns the empty-string literal "''" when no value is configured so callers
// can use it in fill/select/etc without dealing with nil.
func renderValue(step *models.TestStep) string {
	switch step.ValueSource {
	case models.StepValueSourceEnv:
		// process.env.<KEY> ?? '' — generator-level validation already
		// ensured ValueKey is non-empty for env sources.
		return fmt.Sprintf("process.env.%s ?? ''", step.ValueKey)
	default:
		// "" or "literal".
		if step.Value == "" {
			return "''"
		}
		return tsString(step.Value)
	}
}

// tsString quotes a Go string as a single-quoted TypeScript string literal,
// escaping backslashes and single quotes. Newlines are turned into \n escapes
// so the generated code stays on one line — matters for readability of asserts.
func tsString(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('\'')
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '\'':
			b.WriteString(`\'`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('\'')
	return b.String()
}

// escapeRegex escapes regex metacharacters in a literal substring so it can be
// embedded in a `new RegExp(...)` literal that matches the original text.
func escapeRegex(s string) string {
	const meta = `\.+*?()|[]{}^$`
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if strings.ContainsRune(meta, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}
