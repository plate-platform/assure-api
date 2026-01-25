package services

import (
	"fmt"
	"strings"

	"github.com/plate-platform/assure-api/internal/models"
)

// ExporterService handles exporting test scenarios to various formats
type ExporterService struct{}

// NewExporterService creates a new exporter service
func NewExporterService() *ExporterService {
	return &ExporterService{}
}

// ExportToPlaywright exports a test scenario to Playwright code
func (e *ExporterService) ExportToPlaywright(scenario *models.TestScenario, language string) (string, error) {
	steps := scenario.TestSteps
	if len(steps) == 0 {
		steps = scenario.GeneratedSteps
	}

	switch language {
	case "typescript", "ts":
		return e.toPlaywrightTypeScript(scenario, steps), nil
	case "javascript", "js":
		return e.toPlaywrightJavaScript(scenario, steps), nil
	case "python", "py":
		return e.toPlaywrightPython(scenario, steps), nil
	default:
		return e.toPlaywrightTypeScript(scenario, steps), nil
	}
}

// ExportToCypress exports a test scenario to Cypress code
func (e *ExporterService) ExportToCypress(scenario *models.TestScenario) (string, error) {
	steps := scenario.TestSteps
	if len(steps) == 0 {
		steps = scenario.GeneratedSteps
	}

	return e.toCypress(scenario, steps), nil
}

func (e *ExporterService) toPlaywrightTypeScript(scenario *models.TestScenario, steps []models.TestStep) string {
	var sb strings.Builder

	sb.WriteString("import { test, expect } from '@playwright/test';\n\n")
	sb.WriteString(fmt.Sprintf("test('%s', async ({ page }) => {\n", escapeString(scenario.Name)))

	for _, step := range steps {
		sb.WriteString(e.stepToPlaywrightTS(step))
	}

	sb.WriteString("});\n")

	return sb.String()
}

func (e *ExporterService) stepToPlaywrightTS(step models.TestStep) string {
	indent := "  "

	switch step.Type {
	case "navigate":
		return fmt.Sprintf("%sawait page.goto('%s');\n", indent, escapeString(step.URL))
	
	case "click":
		return fmt.Sprintf("%sawait page.locator('%s').click();\n", indent, escapeString(step.Selector))
	
	case "fill", "type":
		return fmt.Sprintf("%sawait page.locator('%s').fill('%s');\n", indent, escapeString(step.Selector), escapeString(step.Value))
	
	case "wait":
		if step.Selector != "" {
			return fmt.Sprintf("%sawait page.locator('%s').waitFor();\n", indent, escapeString(step.Selector))
		}
		timeout := step.Timeout
		if timeout == 0 {
			timeout = 1000
		}
		return fmt.Sprintf("%sawait page.waitForTimeout(%d);\n", indent, timeout)
	
	case "assert":
		if step.Value != "" {
			return fmt.Sprintf("%sawait expect(page.locator('%s')).toHaveText('%s');\n", indent, escapeString(step.Selector), escapeString(step.Value))
		}
		return fmt.Sprintf("%sawait expect(page.locator('%s')).toBeVisible();\n", indent, escapeString(step.Selector))
	
	case "hover":
		return fmt.Sprintf("%sawait page.locator('%s').hover();\n", indent, escapeString(step.Selector))
	
	case "scroll":
		return fmt.Sprintf("%sawait page.evaluate(() => window.scrollTo(0, document.body.scrollHeight));\n", indent)
	
	case "screenshot":
		return fmt.Sprintf("%sawait page.screenshot({ path: 'screenshot.png' });\n", indent)
	
	case "select":
		return fmt.Sprintf("%sawait page.locator('%s').selectOption('%s');\n", indent, escapeString(step.Selector), escapeString(step.Value))
	
	default:
		return fmt.Sprintf("%s// %s: %s\n", indent, step.Type, step.Description)
	}
}

func (e *ExporterService) toPlaywrightJavaScript(scenario *models.TestScenario, steps []models.TestStep) string {
	var sb strings.Builder

	sb.WriteString("const { test, expect } = require('@playwright/test');\n\n")
	sb.WriteString(fmt.Sprintf("test('%s', async ({ page }) => {\n", escapeString(scenario.Name)))

	for _, step := range steps {
		sb.WriteString(e.stepToPlaywrightTS(step)) // Same syntax
	}

	sb.WriteString("});\n")

	return sb.String()
}

func (e *ExporterService) toPlaywrightPython(scenario *models.TestScenario, steps []models.TestStep) string {
	var sb strings.Builder

	sb.WriteString("import pytest\n")
	sb.WriteString("from playwright.sync_api import Page, expect\n\n")
	sb.WriteString(fmt.Sprintf("def test_%s(page: Page):\n", toSnakeCase(scenario.Name)))

	for _, step := range steps {
		sb.WriteString(e.stepToPlaywrightPython(step))
	}

	return sb.String()
}

func (e *ExporterService) stepToPlaywrightPython(step models.TestStep) string {
	indent := "    "

	switch step.Type {
	case "navigate":
		return fmt.Sprintf("%spage.goto('%s')\n", indent, escapeString(step.URL))
	
	case "click":
		return fmt.Sprintf("%spage.locator('%s').click()\n", indent, escapeString(step.Selector))
	
	case "fill", "type":
		return fmt.Sprintf("%spage.locator('%s').fill('%s')\n", indent, escapeString(step.Selector), escapeString(step.Value))
	
	case "wait":
		if step.Selector != "" {
			return fmt.Sprintf("%spage.locator('%s').wait_for()\n", indent, escapeString(step.Selector))
		}
		timeout := step.Timeout
		if timeout == 0 {
			timeout = 1000
		}
		return fmt.Sprintf("%spage.wait_for_timeout(%d)\n", indent, timeout)
	
	case "assert":
		if step.Value != "" {
			return fmt.Sprintf("%sexpect(page.locator('%s')).to_have_text('%s')\n", indent, escapeString(step.Selector), escapeString(step.Value))
		}
		return fmt.Sprintf("%sexpect(page.locator('%s')).to_be_visible()\n", indent, escapeString(step.Selector))
	
	default:
		return fmt.Sprintf("%s# %s: %s\n", indent, step.Type, step.Description)
	}
}

func (e *ExporterService) toCypress(scenario *models.TestScenario, steps []models.TestStep) string {
	var sb strings.Builder

	sb.WriteString(fmt.Sprintf("describe('%s', () => {\n", escapeString(scenario.Name)))
	sb.WriteString(fmt.Sprintf("  it('%s', () => {\n", escapeString(scenario.Description)))

	for _, step := range steps {
		sb.WriteString(e.stepToCypress(step))
	}

	sb.WriteString("  });\n")
	sb.WriteString("});\n")

	return sb.String()
}

func (e *ExporterService) stepToCypress(step models.TestStep) string {
	indent := "    "

	switch step.Type {
	case "navigate":
		return fmt.Sprintf("%scy.visit('%s');\n", indent, escapeString(step.URL))
	
	case "click":
		return fmt.Sprintf("%scy.get('%s').click();\n", indent, escapeString(step.Selector))
	
	case "fill", "type":
		return fmt.Sprintf("%scy.get('%s').clear().type('%s');\n", indent, escapeString(step.Selector), escapeString(step.Value))
	
	case "wait":
		if step.Selector != "" {
			return fmt.Sprintf("%scy.get('%s').should('be.visible');\n", indent, escapeString(step.Selector))
		}
		timeout := step.Timeout
		if timeout == 0 {
			timeout = 1000
		}
		return fmt.Sprintf("%scy.wait(%d);\n", indent, timeout)
	
	case "assert":
		if step.Value != "" {
			return fmt.Sprintf("%scy.get('%s').should('have.text', '%s');\n", indent, escapeString(step.Selector), escapeString(step.Value))
		}
		return fmt.Sprintf("%scy.get('%s').should('be.visible');\n", indent, escapeString(step.Selector))
	
	default:
		return fmt.Sprintf("%s// %s: %s\n", indent, step.Type, step.Description)
	}
}

func escapeString(s string) string {
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, "'", "\\'")
	return s
}

func toSnakeCase(s string) string {
	s = strings.ToLower(s)
	s = strings.ReplaceAll(s, " ", "_")
	s = strings.ReplaceAll(s, "-", "_")
	return s
}

// ExportSuiteToPlaywright exports a test suite with its test cases to Playwright code
func (e *ExporterService) ExportSuiteToPlaywright(suite *models.TestSuite, cases []models.TestCase) string {
	var sb strings.Builder

	sb.WriteString(fmt.Sprintf("// Test Suite: %s\n", suite.Name))
	if suite.Description != "" {
		sb.WriteString(fmt.Sprintf("// Description: %s\n", suite.Description))
	}
	sb.WriteString("\nimport { test, expect } from '@playwright/test';\n\n")
	sb.WriteString(fmt.Sprintf("test.describe('%s', () => {\n", escapeString(suite.Name)))

	for _, tc := range cases {
		sb.WriteString(fmt.Sprintf("\n  test('%s', async ({ page }) => {\n", escapeString(tc.Name)))
		if tc.GeneratedCode != "" {
			// Indent each line of the generated code
			lines := strings.Split(tc.GeneratedCode, "\n")
			for _, line := range lines {
				if strings.TrimSpace(line) != "" {
					sb.WriteString(fmt.Sprintf("    %s\n", line))
				}
			}
		} else if len(tc.Steps) > 0 {
			for _, step := range tc.Steps {
				line := e.stepToPlaywrightTS(step)
				// Re-indent from 2 to 4 spaces
				sb.WriteString(fmt.Sprintf("  %s", line))
			}
		} else {
			sb.WriteString("    // TODO: Implement test\n")
		}
		sb.WriteString("  });\n")
	}

	sb.WriteString("});\n")

	return sb.String()
}
