package services

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/plate-platform/assure-api/internal/models"
)

// ─── Healing Trigger ───────────────────────────────────────────────────────────

// healablePrefixes are error messages that indicate a selector/locator failure
// where self-healing should attempt to find an alternative element.
var healablePatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)could not find node`),
	regexp.MustCompile(`(?i)element not found`),
	regexp.MustCompile(`(?i)no node.*found`),
	regexp.MustCompile(`(?i)waiting for selector`),
	regexp.MustCompile(`(?i)timeout.*selector`),
	regexp.MustCompile(`(?i)stale element`),
	regexp.MustCompile(`(?i)detached.*dom`),
	regexp.MustCompile(`(?i)not visible`),
	regexp.MustCompile(`(?i)unable to find`),
	regexp.MustCompile(`(?i)element is not attached`),
}

// nonHealablePatterns are error messages where healing must NOT activate.
var nonHealablePatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)assertion.*fail`),
	regexp.MustCompile(`(?i)expected.*to (equal|contain|match|be)`),
	regexp.MustCompile(`(?i)network.*error`),
	regexp.MustCompile(`(?i)net::ERR_`),
	regexp.MustCompile(`(?i)api.*status.*\d{3}`),
	regexp.MustCompile(`(?i)navigate.*timeout`),
	regexp.MustCompile(`(?i)navigation.*failed`),
}

// IsHealableError returns true when the error message indicates a locator/selector
// failure that can potentially be recovered by self-healing.
func IsHealableError(errMsg string) bool {
	for _, p := range nonHealablePatterns {
		if p.MatchString(errMsg) {
			return false
		}
	}
	for _, p := range healablePatterns {
		if p.MatchString(errMsg) {
			return true
		}
	}
	return false
}

// ─── Healing Engine ────────────────────────────────────────────────────────────

// HealingEngine performs deterministic candidate-based self-healing for step failures.
type HealingEngine struct{}

// NewHealingEngine creates a new HealingEngine.
func NewHealingEngine() *HealingEngine {
	return &HealingEngine{}
}

// HealResult captures the outcome of a healing attempt.
type HealResult struct {
	Healed       bool                      `json:"healed"`
	Decision     string                    `json:"decision"` // auto_healed, suggested, failed
	Selector     string                    `json:"selector"` // winning selector
	SelectorType string                    `json:"selector_type"`
	Score        float64                   `json:"score"`
	Candidates   []models.HealingCandidate `json:"candidates"`
	Reason       string                    `json:"reason"`
}

// HealStep attempts to heal a failed step by generating candidate selectors,
// scoring them, then trying the top candidates in the live browser.
func (h *HealingEngine) HealStep(ctx context.Context, chromeCtx context.Context, step *models.TestStep, errMsg string) (*HealResult, error) {
	if !IsHealableError(errMsg) {
		return &HealResult{Decision: "not_healable", Reason: "Error type is not healable: " + errMsg}, nil
	}

	// 1. Collect page state for candidate generation
	pageState, err := collectPageState(chromeCtx, step)
	if err != nil {
		return nil, fmt.Errorf("failed to collect page state: %w", err)
	}

	// 2. Generate candidate selectors
	candidates := generateCandidates(step, pageState)
	if len(candidates) == 0 {
		return &HealResult{Decision: "failed", Reason: "No candidate selectors generated"}, nil
	}

	// 3. Score each candidate
	scoreCandidates(candidates, step, pageState)

	// 4. Sort by score descending
	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].Score > candidates[j].Score
	})

	// 5. Try top 3 candidates in the browser
	maxTries := 3
	if len(candidates) < maxTries {
		maxTries = len(candidates)
	}

	for i := 0; i < maxTries; i++ {
		c := &candidates[i]
		c.Tried = true

		exists, err := elementExists(chromeCtx, c.Selector)
		if err != nil || !exists {
			continue
		}
		c.Success = true

		decision := "failed"
		if c.Score >= 90 {
			decision = "auto_healed"
		} else if c.Score >= 70 {
			decision = "suggested"
		}

		return &HealResult{
			Healed:       decision == "auto_healed",
			Decision:     decision,
			Selector:     c.Selector,
			SelectorType: c.SelectorType,
			Score:        c.Score,
			Candidates:   candidates,
			Reason:       fmt.Sprintf("Candidate scored %.0f via %s", c.Score, c.SelectorType),
		}, nil
	}

	return &HealResult{
		Decision:   "failed",
		Candidates: candidates,
		Reason:     "No candidate selectors matched elements on page",
	}, nil
}

// BuildHealingInfo constructs a HealingInfo from a HealResult for persistence.
func BuildHealingInfo(step *models.TestStep, result *HealResult) *models.HealingInfo {
	alternatives := make([]string, 0)
	for _, c := range result.Candidates {
		if c.Selector != result.Selector {
			alternatives = append(alternatives, c.Selector)
		}
	}
	return &models.HealingInfo{
		OriginalSelector: step.Selector,
		HealedSelector:   result.Selector,
		HealedAt:         time.Now().UTC().Format(time.RFC3339),
		Confidence:       result.Score / 100.0,
		Reason:           result.Reason,
		Alternatives:     alternatives,
		Strategy:         "candidate",
		Candidates:       result.Candidates,
	}
}

// BuildHealingRecord creates a HealingRecord for appending to step history.
func BuildHealingRecord(step *models.TestStep, result *HealResult, runID string) models.HealingRecord {
	return models.HealingRecord{
		FromSelector: step.Selector,
		ToSelector:   result.Selector,
		Confidence:   result.Score / 100.0,
		Strategy:     "candidate",
		Timestamp:    time.Now().UTC().Format(time.RFC3339),
		RunID:        runID,
	}
}

// ─── Page State Collection ─────────────────────────────────────────────────────

// pageState holds DOM information collected from the live browser for candidate generation.
type pageState struct {
	// Elements discovered on the page that may be targets
	TestIDs      []elementInfo // Elements with data-testid attributes
	Roles        []elementInfo // Elements with role or semantic tag
	TextElements []elementInfo // Elements with visible text matching step hints
	Labels       []elementInfo // Labels and associated inputs
	Placeholders []elementInfo // Inputs with placeholder text
}

type elementInfo struct {
	Selector     string
	SelectorType string
	Text         string
	TestID       string
	Role         string
	TagName      string
	AriaLabel    string
	Placeholder  string
	Visible      bool
}

// collectPageState extracts DOM element info from the live browser page.
func collectPageState(chromeCtx context.Context, step *models.TestStep) (*pageState, error) {
	// JS that collects candidate elements from the page matching the step's context.
	// This looks for testids, roles, text, labels, and placeholders.
	js := fmt.Sprintf(`(function() {
		var result = {testids: [], roles: [], texts: [], labels: [], placeholders: []};
		var stepSelector = %q;
		var stepDesc = %q;
		var stepTarget = %q;
		var stepValue = %q;

		// Extract search terms from step description/target
		var searchTerms = [];
		[stepDesc, stepTarget, stepValue].forEach(function(s) {
			if (s) {
				s.split(/[\s,.:;()"']+/).forEach(function(w) {
					if (w.length > 2) searchTerms.push(w.toLowerCase());
				});
			}
		});

		// 1. data-testid elements
		document.querySelectorAll('[data-testid]').forEach(function(el) {
			var r = el.getBoundingClientRect();
			result.testids.push({
				testid: el.getAttribute('data-testid'),
				tag: el.tagName.toLowerCase(),
				text: (el.textContent || '').trim().substring(0, 100),
				role: el.getAttribute('role') || '',
				ariaLabel: el.getAttribute('aria-label') || '',
				visible: r.width > 0 && r.height > 0 && el.offsetParent !== null
			});
		});

		// 2. Semantic role elements (buttons, links, inputs, etc.)
		var roleEls = document.querySelectorAll('button, a[href], input, select, textarea, [role]');
		roleEls.forEach(function(el) {
			var r = el.getBoundingClientRect();
			var text = (el.textContent || '').trim().substring(0, 100);
			var role = el.getAttribute('role') || el.tagName.toLowerCase();
			if (['button', 'a'].includes(el.tagName.toLowerCase())) role = el.tagName.toLowerCase() === 'a' ? 'link' : 'button';
			if (el.tagName.toLowerCase() === 'input') role = el.type === 'submit' ? 'button' : 'textbox';
			result.roles.push({
				tag: el.tagName.toLowerCase(),
				role: role,
				text: text,
				ariaLabel: el.getAttribute('aria-label') || '',
				placeholder: el.getAttribute('placeholder') || '',
				name: el.getAttribute('name') || '',
				id: el.id || '',
				testid: el.getAttribute('data-testid') || '',
				visible: r.width > 0 && r.height > 0 && el.offsetParent !== null
			});
		});

		// 3. Elements with text matching search terms
		if (searchTerms.length > 0) {
			var walker = document.createTreeWalker(document.body, NodeFilter.SHOW_ELEMENT);
			var count = 0;
			while (walker.nextNode() && count < 200) {
				var el = walker.currentNode;
				var text = (el.textContent || '').trim().substring(0, 200).toLowerCase();
				var directText = '';
				for (var i = 0; i < el.childNodes.length; i++) {
					if (el.childNodes[i].nodeType === 3) directText += el.childNodes[i].textContent;
				}
				directText = directText.trim().substring(0, 200).toLowerCase();
				var matchCount = 0;
				searchTerms.forEach(function(term) {
					if (text.includes(term) || directText.includes(term)) matchCount++;
				});
				if (matchCount > 0) {
					var r = el.getBoundingClientRect();
					result.texts.push({
						tag: el.tagName.toLowerCase(),
						text: (el.textContent || '').trim().substring(0, 100),
						directText: directText.substring(0, 100),
						testid: el.getAttribute('data-testid') || '',
						role: el.getAttribute('role') || '',
						ariaLabel: el.getAttribute('aria-label') || '',
						matchCount: matchCount,
						visible: r.width > 0 && r.height > 0
					});
					count++;
				}
			}
		}

		// 4. Labels with associated inputs
		document.querySelectorAll('label').forEach(function(lbl) {
			var text = (lbl.textContent || '').trim().substring(0, 100);
			var forId = lbl.getAttribute('for') || '';
			var assocInput = forId ? document.getElementById(forId) : lbl.querySelector('input, select, textarea');
			result.labels.push({
				text: text,
				forId: forId,
				hasInput: !!assocInput,
				inputType: assocInput ? (assocInput.type || assocInput.tagName.toLowerCase()) : '',
				visible: lbl.offsetParent !== null
			});
		});

		// 5. Inputs with placeholder
		document.querySelectorAll('[placeholder]').forEach(function(el) {
			var r = el.getBoundingClientRect();
			result.placeholders.push({
				placeholder: el.getAttribute('placeholder'),
				tag: el.tagName.toLowerCase(),
				type: el.type || '',
				name: el.getAttribute('name') || '',
				id: el.id || '',
				testid: el.getAttribute('data-testid') || '',
				visible: r.width > 0 && r.height > 0
			});
		});

		return JSON.stringify(result);
	})()`, step.Selector, step.Description, step.Target, step.Value)

	var raw string
	if err := chromedp.Run(chromeCtx, chromedp.Evaluate(js, &raw)); err != nil {
		return nil, fmt.Errorf("page state collection failed: %w", err)
	}

	return parsePageState(raw, step), nil
}

// parsePageState deserializes the JS output into a pageState struct.
func parsePageState(raw string, step *models.TestStep) *pageState {
	ps := &pageState{}

	type jsTestID struct {
		TestID    string `json:"testid"`
		Tag       string `json:"tag"`
		Text      string `json:"text"`
		Role      string `json:"role"`
		AriaLabel string `json:"ariaLabel"`
		Visible   bool   `json:"visible"`
	}
	type jsRole struct {
		Tag         string `json:"tag"`
		Role        string `json:"role"`
		Text        string `json:"text"`
		AriaLabel   string `json:"ariaLabel"`
		Placeholder string `json:"placeholder"`
		Name        string `json:"name"`
		ID          string `json:"id"`
		TestID      string `json:"testid"`
		Visible     bool   `json:"visible"`
	}
	type jsText struct {
		Tag        string `json:"tag"`
		Text       string `json:"text"`
		DirectText string `json:"directText"`
		TestID     string `json:"testid"`
		Role       string `json:"role"`
		AriaLabel  string `json:"ariaLabel"`
		MatchCount int    `json:"matchCount"`
		Visible    bool   `json:"visible"`
	}
	type jsLabel struct {
		Text      string `json:"text"`
		ForID     string `json:"forId"`
		HasInput  bool   `json:"hasInput"`
		InputType string `json:"inputType"`
		Visible   bool   `json:"visible"`
	}
	type jsPlaceholder struct {
		Placeholder string `json:"placeholder"`
		Tag         string `json:"tag"`
		Type        string `json:"type"`
		Name        string `json:"name"`
		ID          string `json:"id"`
		TestID      string `json:"testid"`
		Visible     bool   `json:"visible"`
	}
	type jsPageState struct {
		TestIDs      []jsTestID      `json:"testids"`
		Roles        []jsRole        `json:"roles"`
		Texts        []jsText        `json:"texts"`
		Labels       []jsLabel       `json:"labels"`
		Placeholders []jsPlaceholder `json:"placeholders"`
	}

	var parsed jsPageState
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return ps
	}

	for _, t := range parsed.TestIDs {
		ps.TestIDs = append(ps.TestIDs, elementInfo{
			Selector:     fmt.Sprintf(`[data-testid="%s"]`, t.TestID),
			SelectorType: "testid",
			TestID:       t.TestID,
			Text:         t.Text,
			Role:         t.Role,
			TagName:      t.Tag,
			AriaLabel:    t.AriaLabel,
			Visible:      t.Visible,
		})
	}
	for _, r := range parsed.Roles {
		ps.Roles = append(ps.Roles, elementInfo{
			SelectorType: "role",
			Text:         r.Text,
			TestID:       r.TestID,
			Role:         r.Role,
			TagName:      r.Tag,
			AriaLabel:    r.AriaLabel,
			Placeholder:  r.Placeholder,
			Visible:      r.Visible,
		})
	}
	for _, t := range parsed.Texts {
		ps.TextElements = append(ps.TextElements, elementInfo{
			SelectorType: "text",
			Text:         t.Text,
			TestID:       t.TestID,
			Role:         t.Role,
			TagName:      t.Tag,
			AriaLabel:    t.AriaLabel,
			Visible:      t.Visible,
		})
	}
	for _, l := range parsed.Labels {
		ps.Labels = append(ps.Labels, elementInfo{
			SelectorType: "label",
			Text:         l.Text,
			Visible:      l.Visible,
		})
	}
	for _, p := range parsed.Placeholders {
		ps.Placeholders = append(ps.Placeholders, elementInfo{
			SelectorType: "placeholder",
			Placeholder:  p.Placeholder,
			TestID:       p.TestID,
			TagName:      p.Tag,
			Visible:      p.Visible,
		})
	}

	return ps
}

// ─── Candidate Generation ──────────────────────────────────────────────────────

// generateCandidates creates alternative selector candidates for a failed step.
func generateCandidates(step *models.TestStep, ps *pageState) []models.HealingCandidate {
	candidates := make([]models.HealingCandidate, 0)
	seen := make(map[string]bool)

	addCandidate := func(sel, selType string) {
		if sel == "" || sel == step.Selector || seen[sel] {
			return
		}
		seen[sel] = true
		candidates = append(candidates, models.HealingCandidate{
			Selector:     sel,
			SelectorType: selType,
			Breakdown:    make(map[string]float64),
		})
	}

	// Strategy 1 — Previously-healed fallback selectors
	for _, fs := range step.FallbackSelectors {
		addCandidate(fs, "fallback")
	}

	// Strategy 2 — Alternative selectors from import
	for _, as := range step.AlternativeSelectors {
		addCandidate(as, "alternative")
	}

	// Strategy 3 — TestID similarity (attribute-similarity)
	originalTestID := extractTestID(step.Selector)
	for _, el := range ps.TestIDs {
		if !el.Visible {
			continue
		}
		sel := fmt.Sprintf(`[data-testid="%s"]`, el.TestID)
		addCandidate(sel, "testid")

		// Partial match variant
		if originalTestID != "" {
			parts := strings.Split(originalTestID, "-")
			for _, part := range parts {
				if len(part) > 2 && strings.Contains(strings.ToLower(el.TestID), strings.ToLower(part)) {
					addCandidate(fmt.Sprintf(`[data-testid*="%s"]`, part), "testid_partial")
				}
			}
		}
	}

	// Strategy 4 — Role matching
	stepActionType := step.Type
	if stepActionType == "" {
		stepActionType = step.Action
	}
	expectedRoles := rolesForAction(stepActionType)
	for _, el := range ps.Roles {
		if !el.Visible {
			continue
		}
		for _, role := range expectedRoles {
			if el.Role == role {
				// Role + text match
				if el.Text != "" {
					addCandidate(fmt.Sprintf(`//*[self::%s or @role="%s"][contains(normalize-space(.), "%s")]`,
						el.TagName, role, escapeXPathStr(truncateStr(el.Text, 50))), "role_text")
				}
				if el.AriaLabel != "" {
					addCandidate(fmt.Sprintf(`//*[@aria-label="%s"]`, escapeXPathStr(el.AriaLabel)), "aria_label")
				}
			}
		}
	}

	// Strategy 5 — Text similarity
	searchTerms := extractSearchTerms(step)
	for _, el := range ps.TextElements {
		if !el.Visible || el.Text == "" {
			continue
		}
		text := truncateStr(el.Text, 60)
		addCandidate(fmt.Sprintf(`//*[contains(normalize-space(.), "%s")]`, escapeXPathStr(text)), "text")
	}

	// Strategy 6 — Label matching (for fill/type steps)
	if stepActionType == "fill" || stepActionType == "type" {
		for _, el := range ps.Labels {
			if !el.Visible || el.Text == "" {
				continue
			}
			addCandidate(fmt.Sprintf(`//label[contains(normalize-space(.), "%s")]//input`, escapeXPathStr(el.Text)), "label")
		}
	}

	// Strategy 7 — Placeholder matching (for fill/type steps)
	if stepActionType == "fill" || stepActionType == "type" {
		for _, el := range ps.Placeholders {
			if !el.Visible {
				continue
			}
			addCandidate(fmt.Sprintf(`[placeholder="%s"]`, el.Placeholder), "placeholder")
		}
	}

	_ = searchTerms
	return candidates
}

// ─── Candidate Scoring ─────────────────────────────────────────────────────────

// scoreCandidates assigns a composite score (0-100) to each candidate.
func scoreCandidates(candidates []models.HealingCandidate, step *models.TestStep, ps *pageState) {
	originalTestID := extractTestID(step.Selector)
	searchTerms := extractSearchTerms(step)

	for i := range candidates {
		c := &candidates[i]
		score := 0.0

		switch c.SelectorType {
		case "fallback":
			// Previously-healed selectors get a strong trust bonus
			c.Breakdown["fallback_trust"] = 50
			score += 50
			// Plus a testid bonus if applicable
			tid := extractTestID(c.Selector)
			if tid != "" && originalTestID != "" {
				sim := stringSimilarity(tid, originalTestID)
				bonus := sim * 40
				c.Breakdown["testid_similarity"] = bonus
				score += bonus
			}

		case "alternative":
			c.Breakdown["import_alternative"] = 45
			score += 45

		case "testid":
			tid := extractTestID(c.Selector)
			if tid == originalTestID {
				c.Breakdown["testid_exact"] = 40
				score += 40
			} else if originalTestID != "" {
				sim := stringSimilarity(tid, originalTestID)
				bonus := sim * 40
				c.Breakdown["testid_similarity"] = bonus
				score += bonus
			} else {
				c.Breakdown["testid_present"] = 20
				score += 20
			}

		case "testid_partial":
			c.Breakdown["testid_partial"] = 25
			score += 25

		case "role_text":
			c.Breakdown["role_match"] = 15
			score += 15

		case "aria_label":
			c.Breakdown["aria_label"] = 20
			score += 20

		case "text":
			c.Breakdown["text_base"] = 10
			score += 10

		case "label":
			c.Breakdown["label_match"] = 25
			score += 25

		case "placeholder":
			c.Breakdown["placeholder_match"] = 20
			score += 20
		}

		// Bonus: text overlap with step description/target
		candidateTextLower := strings.ToLower(c.Selector)
		matchedTerms := 0
		for _, term := range searchTerms {
			if strings.Contains(candidateTextLower, strings.ToLower(term)) {
				matchedTerms++
			}
		}
		if len(searchTerms) > 0 {
			textBonus := float64(matchedTerms) / float64(len(searchTerms)) * 30
			c.Breakdown["text_overlap"] = textBonus
			score += textBonus
		}

		// Bonus: matching element role with step action (click → button, fill → input)
		if c.SelectorType == "role_text" || c.SelectorType == "aria_label" {
			expectedRoles := rolesForAction(step.Action)
			for _, role := range expectedRoles {
				if strings.Contains(strings.ToLower(c.Selector), role) {
					c.Breakdown["role_action_match"] = 10
					score += 10
					break
				}
			}
		}

		c.Score = math.Min(score, 100)
	}
}

// ─── Decision Logic ────────────────────────────────────────────────────────────

// HealingDecision constants
const (
	DecisionAutoHeal = "auto_healed" // score >= 90 → execute and record
	DecisionSuggest  = "suggested"   // score 70-89 → show to user
	DecisionFail     = "failed"      // score < 70 → fail the step
)

// ─── Element Verification ──────────────────────────────────────────────────────

// elementExists checks if a selector matches a visible element on the page.
func elementExists(chromeCtx context.Context, selector string) (bool, error) {
	js := fmt.Sprintf(`(function(){
		var sel = %q;
		var el = null;
		if (sel.startsWith("//") || sel.startsWith("/")) {
			var r = document.evaluate(sel, document, null, XPathResult.FIRST_ORDERED_NODE_TYPE, null);
			el = r.singleNodeValue;
		} else {
			try { el = document.querySelector(sel); } catch(e) { return false; }
		}
		if (!el) return false;
		var rect = el.getBoundingClientRect();
		return rect.width > 0 && rect.height > 0;
	})()`, selector)

	var exists bool
	if err := chromedp.Run(chromeCtx, chromedp.Evaluate(js, &exists)); err != nil {
		return false, err
	}
	return exists, nil
}

// ─── Safety Guardrails ─────────────────────────────────────────────────────────

// IsSafeCrossRoleHeal returns false if healing would change element role dangerously
// e.g. button → div without strong confidence.
func IsSafeCrossRoleHeal(originalSelector, newSelector string, score float64) bool {
	origRole := inferRole(originalSelector)
	newRole := inferRole(newSelector)
	if origRole == "" || newRole == "" || origRole == newRole {
		return true
	}
	// Cross-role healing is only safe with very high confidence
	return score >= 95
}

func inferRole(selector string) string {
	s := strings.ToLower(selector)
	if strings.Contains(s, "button") || strings.Contains(s, `type="submit"`) {
		return "button"
	}
	if strings.Contains(s, `role="link"`) || strings.HasPrefix(s, "a[") || strings.HasPrefix(s, "a ") {
		return "link"
	}
	if strings.Contains(s, "input") || strings.Contains(s, "textarea") || strings.Contains(s, "textbox") {
		return "input"
	}
	return ""
}

// ─── Helpers ───────────────────────────────────────────────────────────────────

// extractTestID pulls the data-testid value from a CSS attribute selector.
func extractTestID(selector string) string {
	re := regexp.MustCompile(`data-testid\s*[~|^$*]?=\s*"([^"]+)"`)
	if m := re.FindStringSubmatch(selector); len(m) > 1 {
		return m[1]
	}
	return ""
}

// extractSearchTerms builds a list of significant words from step description/target.
func extractSearchTerms(step *models.TestStep) []string {
	combined := step.Description + " " + step.Target + " " + step.Value
	words := regexp.MustCompile(`[A-Za-z]{3,}`).FindAllString(combined, -1)

	// filter stopwords
	stopwords := map[string]bool{
		"the": true, "and": true, "for": true, "with": true, "this": true,
		"that": true, "from": true, "click": true, "fill": true, "type": true,
		"step": true, "navigate": true, "assert": true, "wait": true, "into": true,
	}
	result := make([]string, 0, len(words))
	for _, w := range words {
		if !stopwords[strings.ToLower(w)] {
			result = append(result, w)
		}
	}
	return result
}

// rolesForAction returns expected element roles for a given step action.
func rolesForAction(action string) []string {
	switch strings.ToLower(action) {
	case "click":
		return []string{"button", "link", "a", "menuitem"}
	case "fill", "type":
		return []string{"textbox", "input", "textarea", "combobox"}
	case "select":
		return []string{"combobox", "select", "listbox"}
	case "hover":
		return []string{"button", "link", "a", "menuitem", "img"}
	default:
		return nil
	}
}

// stringSimilarity computes a simple Levenshtein-based similarity (0-1) between two strings.
func stringSimilarity(a, b string) float64 {
	if a == b {
		return 1.0
	}
	a = strings.ToLower(a)
	b = strings.ToLower(b)
	if a == b {
		return 1.0
	}
	dist := levenshtein(a, b)
	maxLen := len(a)
	if len(b) > maxLen {
		maxLen = len(b)
	}
	if maxLen == 0 {
		return 1.0
	}
	return 1.0 - float64(dist)/float64(maxLen)
}

func levenshtein(a, b string) int {
	la, lb := len(a), len(b)
	if la == 0 {
		return lb
	}
	if lb == 0 {
		return la
	}
	prev := make([]int, lb+1)
	curr := make([]int, lb+1)
	for j := 0; j <= lb; j++ {
		prev[j] = j
	}
	for i := 1; i <= la; i++ {
		curr[0] = i
		for j := 1; j <= lb; j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			curr[j] = min3(curr[j-1]+1, prev[j]+1, prev[j-1]+cost)
		}
		prev, curr = curr, prev
	}
	return prev[lb]
}

func min3(a, b, c int) int {
	if a < b {
		if a < c {
			return a
		}
		return c
	}
	if b < c {
		return b
	}
	return c
}

func escapeXPathStr(s string) string {
	return strings.ReplaceAll(s, `"`, `\"`)
}

func truncateStr(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen]
}
