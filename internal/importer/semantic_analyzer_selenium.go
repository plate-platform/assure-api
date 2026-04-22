package importer

import (
	"fmt"
	"strings"

	"github.com/plate-platform/assure-api/internal/parser"
)

// AnalyzeSemanticsForFramework dispatches to the correct semantic analyser
// based on index.Framework. The Playwright path is the existing AnalyzeSemantics;
// the Selenium path is entirely separate — no Selenium-specific logic lives
// in AnalyzeSemantics, and no Playwright-specific logic lives here.
func AnalyzeSemanticsForFramework(cache *ASTCache, index *FileIndex) (*SemanticModel, []string) {
	if index.Framework == "selenium" {
		return AnalyzeSemanticsSelenium(cache, index)
	}
	return AnalyzeSemantics(cache, index) // existing Playwright path, untouched
}

// AnalyzeSemanticsSelenium converts Selenium ASTCache entries (produced by
// ParseSeleniumFiles) into the shared SemanticModel. It has no Playwright-specific
// logic — every construct maps through the Selenium pattern table below.
func AnalyzeSemanticsSelenium(cache *ASTCache, index *FileIndex) (*SemanticModel, []string) {
	model := &SemanticModel{}
	var warnings []string

	for relPath, astResult := range cache.Files {
		for _, astSuite := range astResult.Suites {
			suite := SemanticSuite{
				Name:       astSuite.Name,
				SourceFile: relPath,
			}

			for _, astTest := range astSuite.Tests {
				semTest := SemanticTest{
					Name:       astTest.Name,
					SourceFile: relPath,
				}

				for _, astStep := range astTest.Steps {
					semStep := seleniumStepToSemantic(astStep, relPath)
					if semStep != nil {
						semTest.Steps = append(semTest.Steps, *semStep)
					}
				}

				suite.Tests = append(suite.Tests, semTest)
			}

			model.Suites = append(model.Suites, suite)
		}
	}

	if len(model.Suites) == 0 && len(index.SpecFiles) > 0 {
		warnings = append(warnings, "selenium semantic analyser: no test suites produced from parsed files")
	}
	return model, warnings
}

// seleniumStepToSemantic maps a single Selenium ASTStep to a SemanticStep.
//
// Mapping table:
//
//	navigate                  → NodeNavigation  / navigate
//	click                     → NodeUIAction    / click
//	fill / send_keys          → NodeUIAction    / fill
//	clear                     → NodeUIAction    / clear
//	submit                    → NodeUIAction    / submit
//	assert / assert_visible   → NodeAssertion   / assert_visible
//	capture_text / capture_*  → NodeDataExtraction
//	webDriverWait / fluentWait → NodeFrameworkRuntime (reason: framework_runtime_required)
//	executeScript             → NodeFrameworkRuntime (reason: evaluate_complex)
func seleniumStepToSemantic(step parser.ASTStep, sourceFile string) *SemanticStep {
	prov := StepProvenance{
		SourceFile: sourceFile,
		Stage:      "selenium-semantic",
	}

	switch step.Action {
	case "navigate":
		return &SemanticStep{
			NodeType:   NodeNavigation,
			Action:     "navigate",
			URL:        step.URL,
			Provenance: prov,
			Confidence: StepConfidence{Score: 90, Reason: "direct driver.get() / navigate().to()"},
		}

	case "click":
		return &SemanticStep{
			NodeType:     NodeUIAction,
			Action:       "click",
			Selector:     step.Selector,
			SelectorType: normalizeSelectorType(step.SelectorType),
			Provenance:   prov,
			Confidence:   StepConfidence{Score: 90, Reason: "findElement().click()"},
		}

	case "fill":
		return &SemanticStep{
			NodeType:     NodeUIAction,
			Action:       "fill",
			Selector:     step.Selector,
			SelectorType: normalizeSelectorType(step.SelectorType),
			Value:        step.Value,
			Provenance:   prov,
			Confidence:   StepConfidence{Score: 90, Reason: "findElement().sendKeys()"},
		}

	case "clear":
		return &SemanticStep{
			NodeType:     NodeUIAction,
			Action:       "clear",
			Selector:     step.Selector,
			SelectorType: normalizeSelectorType(step.SelectorType),
			Provenance:   prov,
			Confidence:   StepConfidence{Score: 85, Reason: "findElement().clear()"},
		}

	case "submit":
		return &SemanticStep{
			NodeType:     NodeUIAction,
			Action:       "submit",
			Selector:     step.Selector,
			SelectorType: normalizeSelectorType(step.SelectorType),
			Provenance:   prov,
			Confidence:   StepConfidence{Score: 85, Reason: "findElement().submit()"},
		}

	case "assert", "assert_visible":
		if step.Selector == "" {
			return &SemanticStep{
				NodeType:   NodeFrameworkRuntime,
				Action:     "assert_unresolved",
				Value:      step.Value,
				Provenance: prov,
				Confidence: StepConfidence{Score: 40, Reason: "assert target not resolved — needs Selenium runtime"},
				Metadata: map[string]interface{}{
					"runtime_framework": "selenium",
					"framework":         "selenium",
					"capability":        "selenium_unresolved_assert",
					"reason_code":       "selenium_unresolved_assert",
					"import_note":       step.Value,
				},
			}
		}
		return &SemanticStep{
			NodeType:     NodeAssertion,
			Action:       "assert_visible",
			Value:        step.Value,
			Selector:     step.Selector,
			SelectorType: normalizeSelectorType(step.SelectorType),
			Provenance:   prov,
			Confidence:   StepConfidence{Score: 85, Reason: "Assert.* with resolved selector"},
		}

	case "assert_hidden":
		return &SemanticStep{
			NodeType:     NodeAssertion,
			Action:       "assert_hidden",
			Selector:     step.Selector,
			SelectorType: normalizeSelectorType(step.SelectorType),
			Provenance:   prov,
			Confidence:   StepConfidence{Score: 85, Reason: "assertFalse(element.isDisplayed()) — native assert_hidden"},
		}

	case "assert_unresolved":
		return &SemanticStep{
			NodeType:   NodeFrameworkRuntime,
			Action:     "assert_unresolved",
			Value:      step.Value,
			Provenance: prov,
			Confidence: StepConfidence{Score: 40, Reason: "assertion target not resolved — needs Selenium runtime"},
			Metadata: map[string]interface{}{
				"runtime_framework": "selenium",
				"framework":         "selenium",
				"capability":        "selenium_unresolved_assert",
				"reason_code":       "selenium_unresolved_assert",
				"import_note":       fmt.Sprintf("Unresolved assertion: %s", step.Value),
			},
		}

	case "capture_text", "capture_value", "capture_attribute":
		return &SemanticStep{
			NodeType:     NodeDataExtraction,
			Action:       step.Action,
			Selector:     step.Selector,
			SelectorType: normalizeSelectorType(step.SelectorType),
			Provenance:   prov,
			Confidence:   StepConfidence{Score: 75, Reason: "getText() / getAttribute()"},
		}

	case "webDriverWait":
		return &SemanticStep{
			NodeType:   NodeFrameworkRuntime,
			Action:     "webDriverWait",
			Provenance: prov,
			Confidence: StepConfidence{Score: 60, Reason: "explicit wait requires Selenium runtime"},
			Metadata: map[string]interface{}{
				"runtime_framework": "selenium",
				"framework":         "selenium",
				"fallback_type":     "maven_gradle_pytest",
				"capability":        "selenium_explicit_wait",
				"reason_code":       string(ReasonFrameworkRuntimeRequired),
				"import_note":       "WebDriverWait requires the Selenium framework runtime to execute.",
			},
		}

	case "fluentWait":
		return &SemanticStep{
			NodeType:   NodeFrameworkRuntime,
			Action:     "fluentWait",
			Provenance: prov,
			Confidence: StepConfidence{Score: 60, Reason: "fluent wait requires Selenium runtime"},
			Metadata: map[string]interface{}{
				"runtime_framework": "selenium",
				"framework":         "selenium",
				"fallback_type":     "maven_gradle_pytest",
				"capability":        "selenium_fluent_wait",
				"reason_code":       string(ReasonFrameworkRuntimeRequired),
				"import_note":       "FluentWait requires the Selenium framework runtime to execute.",
			},
		}

	case "executeScript":
		return &SemanticStep{
			NodeType:   NodeFrameworkRuntime,
			Action:     "executeScript",
			Provenance: prov,
			Confidence: StepConfidence{Score: 55, Reason: "JS execution requires Selenium runtime"},
			Metadata: map[string]interface{}{
				"runtime_framework": "selenium",
				"framework":         "selenium",
				"fallback_type":     "maven_gradle_pytest",
				"capability":        "selenium_execute_script",
				"reason_code":       string(ReasonEvaluateComplex),
				"import_note":       "driver.executeScript() requires the Selenium framework runtime to execute.",
			},
		}

	case "wait_visible":
		return &SemanticStep{
			NodeType:   NodeAssertion,
			Action:     "assert_visible",
			Selector:   step.Selector,
			Value:      step.Value,
			Provenance: prov,
			Confidence: StepConfidence{Score: 85, Reason: "ExpectedConditions.visibilityOf* — native assert_visible"},
		}

	case "assert_title":
		return &SemanticStep{
			NodeType:   NodeAssertion,
			Action:     "assert_title",
			Value:      step.Value,
			Provenance: prov,
			Confidence: StepConfidence{Score: 85, Reason: "assertEquals(driver.getTitle(), …)"},
		}

	case "assert_url":
		return &SemanticStep{
			NodeType:   NodeAssertion,
			Action:     "assert_url",
			Value:      step.Value,
			Provenance: prov,
			Confidence: StepConfidence{Score: 85, Reason: "assertTrue(driver.getCurrentUrl().contains(…))"},
		}

	case "select_option":
		return &SemanticStep{
			NodeType:     NodeUIAction,
			Action:       "select",
			Selector:     step.Selector,
			SelectorType: normalizeSelectorType(step.SelectorType),
			Value:        step.Value,
			Provenance:   prov,
			Confidence:   StepConfidence{Score: 85, Reason: "new Select(el).selectByVisibleText/Value()"},
		}

	case "switch_alert", "switch_frame", "switch_window":
		return &SemanticStep{
			NodeType:   NodeFrameworkRuntime,
			Action:     "switch_context",
			Provenance: prov,
			Confidence: StepConfidence{Score: 60, Reason: "driver.switchTo() requires Selenium runtime"},
			Metadata: map[string]interface{}{
				"runtime_framework": "selenium",
				"framework":         "selenium",
				"fallback_type":     "maven_gradle_pytest",
				"capability":        "selenium_switch_context",
				"switch_type":       step.Action,
				"reason_code":       string(ReasonFrameworkRuntimeRequired),
				"import_note":       "driver.switchTo() requires the Selenium framework runtime to execute.",
			},
		}

	case "actions_composite":
		return &SemanticStep{
			NodeType:   NodeFrameworkRuntime,
			Action:     "composite_action",
			Provenance: prov,
			Confidence: StepConfidence{Score: 60, Reason: "Actions API chain requires Selenium runtime"},
			Metadata: map[string]interface{}{
				"runtime_framework": "selenium",
				"framework":         "selenium",
				"fallback_type":     "maven_gradle_pytest",
				"capability":        "selenium_composite_action",
				"reason_code":       string(ReasonFrameworkRuntimeRequired),
				"import_note":       "Actions API chain requires the Selenium framework runtime to execute.",
			},
		}

	default:
		if step.Action == "" {
			return nil
		}
		return &SemanticStep{
			NodeType:   NodeUIAction,
			Action:     step.Action,
			Selector:   step.Selector,
			Value:      step.Value,
			Provenance: prov,
			Confidence: StepConfidence{Score: 50, Reason: "unrecognised Selenium action"},
		}
	}
}

// normalizeSelectorType maps Selenium By.* selector names to canonical types.
//
//	id, cssSelector / css_selector → "css"  (ID is rewritten as #id)
//	xpath                          → "xpath"
//	name                           → "css" ([name="…"])
//	className / class_name         → "css" (.class)
//	linkText / partialLinkText     → "text"
func normalizeSelectorType(raw string) string {
	switch strings.ToLower(raw) {
	case "id":
		return "css"
	case "cssselector", "css_selector", "css":
		return "css"
	case "xpath":
		return "xpath"
	case "name":
		return "css"
	case "classname", "class_name":
		return "css"
	case "linktext", "link_text", "partiallinktext", "partial_link_text":
		return "text"
	default:
		return raw
	}
}
