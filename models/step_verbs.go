package models

import "strings"

// NormalizeStepVerb resolves a TestStep's action verb to the canonical
// vocabulary the step executors dispatch on (navigate, click, fill, select,
// assert_text, assert_visible, wait, press_key, …).
//
// Steps arrive with three vocabularies: the recorder/importer puts the verb in
// Action with Type empty; hand-authored and canonical steps use Type; and AI
// test generation uses Type but with loose names — "navigateTo", "setValue",
// "inputText", "assertVisible", "verifyTextPresent", "waitForNavigation".
// Without normalization the loose verbs fall straight through the executor
// switch and the step silently no-ops, leaving an AI-generated test stuck on a
// blank page.
//
// Only known synonyms are rewritten; any other verb is returned trimmed but
// otherwise untouched (case preserved), so executor-specific cases such as the
// Playwright-style "toBeVisible" still match.
func NormalizeStepVerb(step *TestStep) string {
	verb := strings.TrimSpace(step.Type)
	if verb == "" {
		verb = strings.TrimSpace(step.Action)
	}
	// Type="assert" with the concrete kind in Action (semantic-analyzer output).
	if strings.EqualFold(verb, "assert") {
		if a := strings.TrimSpace(step.Action); a != "" && !strings.EqualFold(a, "assert") {
			verb = a
		}
	}
	switch strings.ToLower(verb) {
	case "navigateto", "goto", "navigatetourl", "navigate_to", "navigate_to_url",
		"openurl", "open_url", "visit":
		return "navigate"
	case "inputtext", "input_text", "setvalue", "set_value", "sendkeys", "send_keys",
		"set", "type", "typetext", "type_text", "enter", "entertext", "fillin", "fill_in":
		return "fill"
	case "doubleclick":
		return "double_click"
	case "rightclick":
		return "right_click"
	case "presskey", "press", "keypress":
		return "press_key"
	case "selectoption", "select_option":
		return "select"
	case "gettext", "get_text", "storetext", "store_text", "readtext", "read_text":
		return "get_text"
	case "waitfornavigation", "waitforloadstate", "waitfortimeout",
		"waitforselector", "waitforelement", "waitfor", "wait_for":
		return "wait"
	case "verifytextpresent", "asserttextpresent", "asserttext",
		"assert_text_present", "verifytext":
		return "assert_text"
	case "assertvisible", "verifyelementvisible", "verifyvisible",
		"assert_element_visible", "verifyelementpresent", "assertelementpresent",
		"assertpresent", "verifypresent", "assertexists", "verifyexists":
		return "assert_visible"
	case "assertnotvisible", "verifynotvisible", "asserthidden",
		"assert_element_hidden", "verifyelementnotpresent", "assertelementnotpresent",
		"assertnotpresent", "verifynotpresent", "assertnotexists", "verifynotexists":
		return "assert_hidden"
	case "asserturl", "verifyurl":
		return "assert_url_contains"
	case "asserttitle", "verifytitle":
		return "assert_title"
	case "checkbox", "tickbox", "tick", "togglecheckbox":
		return "check"
	case "contains_text", "containstext", "asserttextcontains", "assert_text_contains":
		return "assert_contains"
	case "waitvisible", "wait_visible", "waitforvisible", "waituntilvisible",
		"waitforelementvisible", "wait_for_element_visible", "waitforelementpresent":
		return "wait_for_visible"
	}
	return verb
}

// Canonical step verbs recognized by both the runner and the workspace
// generator. Use these constants when emitting/inspecting steps so the
// vocabulary stays in lockstep with NormalizeStepVerb above.
const (
	StepNavigate       = "navigate"
	StepClick          = "click"
	StepDoubleClick    = "double_click"
	StepRightClick     = "right_click"
	StepFill           = "fill"
	StepSelect         = "select"
	StepCheck          = "check"
	StepPressKey       = "press_key"
	StepGetText        = "get_text"
	StepWait           = "wait"
	StepWaitForVisible = "wait_for_visible"
	StepAssertText     = "assert_text"
	StepAssertContains = "assert_contains"
	StepAssertVisible  = "assert_visible"
	StepAssertHidden   = "assert_hidden"
	StepAssertURL      = "assert_url_contains"
	StepAssertTitle    = "assert_title"
	StepScreenshot     = "screenshot"
	// Agent-QA browser adapter capture verbs (Increment 3a). capture_count
	// returns the number of selector matches; capture_text_last returns the
	// LAST match's text (capture_text reads the first).
	StepCaptureText     = "capture_text"
	StepCaptureValue    = "capture_value"
	StepCaptureCount    = "capture_count"
	StepCaptureTextLast = "capture_text_last"
)

// Value source values for TestStep.ValueSource. Empty string is treated as
// "literal" by the runner and the generator.
const (
	StepValueSourceLiteral = "literal"
	StepValueSourceEnv     = "env"
)

// ValidateStep returns nil if the step is well-formed for persistence and
// generation, or a descriptive error otherwise. Called from native step
// create/update handlers (so users can't save broken steps) and from the
// workspace generator (defense in depth for legacy data).
func ValidateStep(step *TestStep) error {
	if step == nil {
		return nil
	}
	switch step.ValueSource {
	case "", StepValueSourceLiteral:
		// Value is treated as literal — nothing else to check.
	case StepValueSourceEnv:
		if strings.TrimSpace(step.ValueKey) == "" {
			return &StepValidationError{
				Reason: "value_source 'env' requires a non-empty value_key",
				Step:   step,
			}
		}
	default:
		return &StepValidationError{
			Reason: "unsupported value_source: " + step.ValueSource,
			Step:   step,
		}
	}
	return nil
}

// StepValidationError carries the offending step alongside the human-readable
// reason so handlers can surface a clear 400 response.
type StepValidationError struct {
	Reason string
	Step   *TestStep
}

func (e *StepValidationError) Error() string {
	if e == nil {
		return ""
	}
	return e.Reason
}
