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
	case "navigateto", "goto":
		return "navigate"
	case "inputtext", "input_text", "setvalue", "set_value", "sendkeys", "send_keys":
		return "fill"
	case "doubleclick":
		return "double_click"
	case "rightclick":
		return "right_click"
	case "presskey", "press", "keypress":
		return "press_key"
	case "selectoption", "select_option":
		return "select"
	case "waitfornavigation", "waitforloadstate", "waitfortimeout",
		"waitforselector", "waitforelement", "waitfor", "wait_for":
		return "wait"
	case "verifytextpresent", "asserttextpresent", "asserttext",
		"assert_text_present", "verifytext":
		return "assert_text"
	case "assertvisible", "verifyelementvisible", "verifyvisible",
		"assert_element_visible":
		return "assert_visible"
	case "assertnotvisible", "verifynotvisible", "asserthidden",
		"assert_element_hidden":
		return "assert_hidden"
	case "asserturl", "verifyurl":
		return "assert_url_contains"
	case "asserttitle", "verifytitle":
		return "assert_title"
	}
	return verb
}
