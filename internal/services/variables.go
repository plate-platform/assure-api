package services

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/plate-platform/assure-api/internal/models"
)

var templateVarRe = regexp.MustCompile(`\$\{(\w+)\}`)

// DetectVariables scans test case steps for ${VAR} template expressions
// and returns a list of detected variables with metadata.
func DetectVariables(tc *models.TestCase) []models.VariableDetection {
	seen := make(map[string]bool)
	var detections []models.VariableDetection

	for _, step := range tc.Steps {
		// Scan URL
		for _, m := range templateVarRe.FindAllStringSubmatch(step.URL, -1) {
			name := m[1]
			if !seen[name] {
				seen[name] = true
				detections = append(detections, models.VariableDetection{
					Name:     name,
					Required: true,
					VarType:  ClassifyVarType(name),
					Source:   "template_literal",
				})
			}
		}

		// Scan Value (request body may have ${...})
		for _, m := range templateVarRe.FindAllStringSubmatch(step.Value, -1) {
			name := m[1]
			if !seen[name] {
				seen[name] = true
				detections = append(detections, models.VariableDetection{
					Name:     name,
					Required: true,
					VarType:  ClassifyVarType(name),
					Source:   "template_literal",
				})
			}
		}

		// Scan Target
		for _, m := range templateVarRe.FindAllStringSubmatch(step.Target, -1) {
			name := m[1]
			if !seen[name] {
				seen[name] = true
				detections = append(detections, models.VariableDetection{
					Name:     name,
					Required: true,
					VarType:  ClassifyVarType(name),
					Source:   "template_literal",
				})
			}
		}

		// Scan headers in metadata
		if step.Metadata != nil {
			if hdrs, ok := step.Metadata["headers"].(map[string]interface{}); ok {
				for _, v := range hdrs {
					if sv, ok := v.(string); ok {
						for _, m := range templateVarRe.FindAllStringSubmatch(sv, -1) {
							name := m[1]
							if !seen[name] {
								seen[name] = true
								detections = append(detections, models.VariableDetection{
									Name:     name,
									Required: true,
									VarType:  ClassifyVarType(name),
									Source:   "header",
								})
							}
						}
					}
				}
			}
		}
	}
	return detections
}

// DetectVariablesInSuites scans all test cases across suites for variables.
func DetectVariablesInSuites(suites []models.TestCase) []models.VariableDetection {
	seen := make(map[string]bool)
	var all []models.VariableDetection
	for i := range suites {
		for _, d := range DetectVariables(&suites[i]) {
			if !seen[d.Name] {
				seen[d.Name] = true
				all = append(all, d)
			}
		}
	}
	return all
}

// ClassifyVarType guesses the variable type from its name.
func ClassifyVarType(name string) string {
	lower := strings.ToLower(name)
	if strings.Contains(lower, "token") || strings.Contains(lower, "secret") ||
		strings.Contains(lower, "password") || strings.Contains(lower, "key") ||
		strings.Contains(lower, "api_key") || strings.Contains(lower, "apikey") ||
		strings.Contains(lower, "auth") {
		return "secret"
	}
	if strings.Contains(lower, "url") || strings.Contains(lower, "base_url") ||
		strings.Contains(lower, "baseurl") || strings.Contains(lower, "endpoint") ||
		strings.Contains(lower, "host") {
		return "url"
	}
	return "string"
}

// ResolveTemplate replaces ${VAR} placeholders in a template string with values from the variables map.
// Returns the resolved string and any unresolved variable names.
func ResolveTemplate(template string, variables map[string]string) (string, []string) {
	if template == "" {
		return template, nil
	}

	var missing []string
	resolved := templateVarRe.ReplaceAllStringFunc(template, func(match string) string {
		name := match[2 : len(match)-1] // strip ${ and }
		if val, ok := variables[name]; ok {
			return val
		}
		missing = append(missing, name)
		return match // leave unresolved
	})
	return resolved, missing
}

// ResolveStepVariables resolves all ${VAR} references in a test step.
// Returns a copy of the step with resolved values and any missing variable names.
func ResolveStepVariables(step *models.TestStep, variables map[string]string) (models.TestStep, []string) {
	resolved := *step
	var allMissing []string

	resolved.URL, _ = ResolveTemplate(step.URL, variables)
	resolved.Value, _ = ResolveTemplate(step.Value, variables)
	resolved.Target, _ = ResolveTemplate(step.Target, variables)
	resolved.Description, _ = ResolveTemplate(step.Description, variables)

	// Resolve headers
	if step.Metadata != nil {
		if hdrs, ok := step.Metadata["headers"].(map[string]interface{}); ok {
			newHdrs := make(map[string]interface{})
			for k, v := range hdrs {
				if sv, ok := v.(string); ok {
					newHdrs[k], _ = ResolveTemplate(sv, variables)
				} else {
					newHdrs[k] = v
				}
			}
			resolved.Metadata = make(map[string]interface{})
			for k, v := range step.Metadata {
				resolved.Metadata[k] = v
			}
			resolved.Metadata["headers"] = newHdrs
		}
	}

	// Collect all missing vars
	for _, field := range []string{step.URL, step.Value, step.Target, step.Description} {
		_, missing := ResolveTemplate(field, variables)
		allMissing = append(allMissing, missing...)
	}
	if step.Metadata != nil {
		if hdrs, ok := step.Metadata["headers"].(map[string]interface{}); ok {
			for _, v := range hdrs {
				if sv, ok := v.(string); ok {
					_, missing := ResolveTemplate(sv, variables)
					allMissing = append(allMissing, missing...)
				}
			}
		}
	}

	// Deduplicate
	seen := make(map[string]bool)
	var unique []string
	for _, m := range allMissing {
		if !seen[m] {
			seen[m] = true
			unique = append(unique, m)
		}
	}

	return resolved, unique
}

// ValidateTestCaseVariables checks if all required variables are available for a test case.
// Returns a validation result with missing variables and resolved values.
func ValidateTestCaseVariables(tc *models.TestCase, variables map[string]string) models.VariableValidationResult {
	detected := DetectVariables(tc)
	var missing []string
	var unresolved []models.VariableDetection
	resolvedMap := make(map[string]string)

	for _, d := range detected {
		if val, ok := variables[d.Name]; ok {
			if d.VarType == "secret" {
				resolvedMap[d.Name] = maskSecret(val)
			} else {
				resolvedMap[d.Name] = val
			}
		} else {
			missing = append(missing, d.Name)
			unresolved = append(unresolved, d)
		}
	}

	return models.VariableValidationResult{
		Valid:          len(missing) == 0,
		MissingVars:    missing,
		ResolvedVars:   resolvedMap,
		UnresolvedVars: unresolved,
	}
}

// maskSecret returns a masked version of a secret value for display.
func maskSecret(val string) string {
	if len(val) <= 4 {
		return "****"
	}
	return fmt.Sprintf("%s****%s", val[:2], val[len(val)-2:])
}

// === Classified Variable Pipeline ===

// headerSchemeRe matches "scheme ${VAR}" patterns in header values (e.g. "Bearer ${API_TOKEN}")
var headerSchemeRe = regexp.MustCompile(`^(Bearer|Token|Basic|token)\s+\$\{(\w+)\}$`)

// envVarNameRe matches names that should be classified as secrets
var secretNameRe = regexp.MustCompile(`(?i)(TOKEN|KEY|SECRET|PASSWORD|AUTH)`)

// ClassifyImportVariablesInput holds all the raw data collected during import
// for the classification pipeline to process.
type ClassifyImportVariablesInput struct {
	// TestCases: name + steps pairs from all parsed suites
	TestCases []TestCaseRef
	// DetectedData: test data items from the parser's detection engine
	DetectedData *models.TestDataDetectionResult
	// ConfigEnvVars: process.env.* names from playwright.config.ts
	ConfigEnvVars []string
	// BaseURL: the project/config base URL (for smart host detection)
	BaseURL string
	// Owner/Repo: from the GitHub URL (for smart defaults)
	Owner string
	Repo  string
	// ASTDynamicPatterns: dynamic data generation patterns from AST analysis
	ASTDynamicPatterns []models.DynamicPattern
	// ASTUnresolved: unresolved expressions from AST analysis
	ASTUnresolved []models.UnresolvedExpr
	// ASTDerivedHeaders: derived headers detected by AST analysis
	ASTDerivedHeaders []models.DerivedHeader
}

// TestCaseRef is a lightweight reference to a test case for variable classification.
type TestCaseRef struct {
	Name  string
	Steps []models.TestStep
}

// ClassifyImportVariables runs the full 4-step classification pipeline:
//  1. Extract raw variable candidates (env vars, template vars, headers)
//  2. Classify variables (secret, runtime_variable, derived_header, test_data)
//  3. Remove derived variables (Authorization → expose API_TOKEN, not Authorization)
//  4. Return clean ClassifiedVariables model
func ClassifyImportVariables(input *ClassifyImportVariablesInput) *models.ClassifiedVariables {
	result := &models.ClassifiedVariables{
		Secrets:          []models.VariableDetection{},
		RuntimeVariables: []models.VariableDetection{},
		TestData:         []models.ClassifiedTestData{},
		DerivedHeaders:   []models.DerivedHeader{},
	}

	// Track all candidates
	type candidate struct {
		Name    string
		Source  string // template_literal, env_var, header, config, test_data
		UsedBy  []string
		Default string
	}

	seen := make(map[string]*candidate)
	derivedHeaders := make(map[string]models.DerivedHeader) // header name → derived info
	headerVarDeps := make(map[string]bool)                  // vars that are depended on by derived headers

	// --- Step 1: Extract raw variable candidates ---

	// 1a. Scan test case steps for ${VAR} template variables
	for _, pt := range input.TestCases {
		tc := &models.TestCase{Steps: pt.Steps}
		for _, d := range DetectVariables(tc) {
			if c, exists := seen[d.Name]; exists {
				c.UsedBy = appendUnique(c.UsedBy, pt.Name)
			} else {
				seen[d.Name] = &candidate{
					Name:   d.Name,
					Source: d.Source,
					UsedBy: []string{pt.Name},
				}
			}
		}

		// 1b. Detect derived headers from step metadata
		for _, step := range pt.Steps {
			if step.Metadata == nil {
				continue
			}
			hdrs, ok := step.Metadata["headers"].(map[string]interface{})
			if !ok {
				continue
			}
			for hdr, v := range hdrs {
				sv, ok := v.(string)
				if !ok {
					continue
				}
				// Check if this header is a derived header: "Scheme ${VAR}"
				if m := headerSchemeRe.FindStringSubmatch(sv); m != nil {
					scheme := m[1]
					depVar := m[2]
					derivedHeaders[hdr] = models.DerivedHeader{
						Name:      hdr,
						Value:     sv,
						Scheme:    scheme,
						DependsOn: depVar,
					}
					headerVarDeps[depVar] = true
				} else if sv == "${"+hdr+"}" || (len(templateVarRe.FindAllString(sv, -1)) == 0 && strings.HasPrefix(sv, "${")) {
					// Full header variable: Authorization: ${AUTH_HEADER}
					// Don't mark as derived — expose the variable directly
				}
			}
		}
	}

	// 1c. Promote process.env.* references from detected test data
	if input.DetectedData != nil {
		for _, item := range input.DetectedData.Items {
			if item.Usage == "env_var" || (item.Usage == "header" && item.Category == "runtime_config" && !item.Resolved) {
				if c, exists := seen[item.Name]; exists {
					c.UsedBy = appendUnique(c.UsedBy, item.UsedIn...)
				} else {
					seen[item.Name] = &candidate{
						Name:   item.Name,
						Source: item.Usage,
						UsedBy: item.UsedIn,
					}
				}
			}
		}
	}

	// 1d. Promote process.env.* references from Playwright config
	for _, envName := range input.ConfigEnvVars {
		if _, exists := seen[envName]; !exists {
			seen[envName] = &candidate{
				Name:   envName,
				Source: "config",
			}
		}
	}

	// 1e. Smart detection based on API host
	smartSuggestions := detectSmartVariables(input.BaseURL)
	for _, sv := range smartSuggestions {
		if _, exists := seen[sv]; !exists {
			seen[sv] = &candidate{
				Name:   sv,
				Source: "smart_detection",
			}
		}
	}

	// --- Step 2: Classify each candidate ---

	// Apply smart defaults
	smartDefaults := map[string]string{}
	if input.Owner != "" {
		smartDefaults["USER"] = input.Owner
	}
	if input.Repo != "" {
		smartDefaults["REPO"] = input.Repo
	}

	// Collect test data items from detected data
	testDataMap := map[string]*models.ClassifiedTestData{}
	if input.DetectedData != nil {
		for _, item := range input.DetectedData.Items {
			if isTestDataItem(item) {
				key := item.Name
				if td, exists := testDataMap[key]; exists {
					td.UsedIn = appendUnique(td.UsedIn, item.UsedIn...)
				} else {
					testDataMap[key] = &models.ClassifiedTestData{
						Name:    item.Name,
						Default: item.Value,
						UsedIn:  item.UsedIn,
					}
				}
			}
		}
	}

	for name, c := range seen {
		// Rule 3: Skip derived header names (e.g. "Authorization")
		// They are auto-generated, not user-facing.
		if _, isDerived := derivedHeaders[name]; isDerived {
			continue
		}

		vd := models.VariableDetection{
			Name:     name,
			Required: true,
			VarType:  ClassifyVarType(name),
			Source:   c.Source,
			UsedBy:   c.UsedBy,
		}

		// Apply smart default
		if val, ok := smartDefaults[name]; ok {
			vd.Default = val
		}

		// Rule 1: Secrets
		if isSecret(name) || headerVarDeps[name] {
			vd.VarType = "secret"
			result.Secrets = append(result.Secrets, vd)
			continue
		}

		// Rule 2: Runtime variables (used in URLs, query params, request bodies via template)
		if c.Source == "template_literal" || c.Source == "config" || c.Source == "env_var" || c.Source == "smart_detection" {
			result.RuntimeVariables = append(result.RuntimeVariables, vd)
			continue
		}

		// Default: runtime variable
		result.RuntimeVariables = append(result.RuntimeVariables, vd)
	}

	// --- Step 3: Populate derived headers ---
	for _, dh := range derivedHeaders {
		result.DerivedHeaders = append(result.DerivedHeaders, dh)
	}
	// Merge AST-detected derived headers (from test.use config)
	for _, dh := range input.ASTDerivedHeaders {
		// Avoid duplicates
		duplicate := false
		for _, existing := range result.DerivedHeaders {
			if existing.Name == dh.Name {
				duplicate = true
				break
			}
		}
		if !duplicate {
			result.DerivedHeaders = append(result.DerivedHeaders, dh)
			// Ensure the dependent variable is in secrets
			if dh.DependsOn != "" {
				headerVarDeps[dh.DependsOn] = true
				if _, exists := seen[dh.DependsOn]; !exists {
					dep := models.VariableDetection{
						Name:     dh.DependsOn,
						Required: true,
						VarType:  "secret",
						Source:   "derived_header",
					}
					result.Secrets = append(result.Secrets, dep)
				}
			}
		}
	}

	// --- Step 4: Populate test data ---
	for _, td := range testDataMap {
		result.TestData = append(result.TestData, *td)
	}

	// --- Step 5: Populate AST-sourced dynamic patterns ---
	result.DynamicPatterns = input.ASTDynamicPatterns

	// --- Step 6: Classify unresolved expressions ---
	// Split into true unresolved vs framework constructs (matchers/locators)
	for _, u := range input.ASTUnresolved {
		if isCommonAssertionPattern(u.Expression) {
			continue
		}
		if kind := frameworkConstructKind(u.Expression); kind != "" {
			result.FrameworkConstructs = append(result.FrameworkConstructs, models.FrameworkConstruct{
				Expression: u.Expression,
				Kind:       kind,
				Context:    u.Context,
			})
		} else {
			result.Unresolved = append(result.Unresolved, u)
		}
	}

	// --- Step 7: Detect secret aliases ---
	result.SecretAliases = detectSecretAliases(result.Secrets, derivedHeaders)

	// --- Step 8: Generate auth guidance ---
	result.AuthGuidance = generateAuthGuidance(result.Secrets, input.BaseURL)

	return result
}

// isCommonAssertionPattern filters out unresolved expressions that are actually
// well-known Playwright patterns (locator chains, response accessors, etc.)
// and should never be shown to the user as actionable "unresolved expressions".
func isCommonAssertionPattern(expr string) bool {
	lower := strings.ToLower(expr)

	// page.* — any Playwright page method call
	if strings.HasPrefix(lower, "page.") {
		return true
	}

	// Playwright locator/query methods used on any variable (e.g. firstTodo.getByRole(...),
	// todoItem.locator(...), secondTodo.nth(...)).  These appear when a locator stored in a
	// variable is chained further — they are framework constructs, not missing config.
	playwrightMethods := []string{
		".getbyrole(...)", ".getbytext(...)", ".getbytestid(...)",
		".getbylabel(...)", ".getbyplaceholder(...)", ".getbyalttext(...)",
		".getbytitle(...)", ".locator(...)", ".nth(...)", ".first(...)",
		".last(...)", ".filter(...)", ".and(...)", ".or(...)",
	}
	for _, m := range playwrightMethods {
		if strings.Contains(lower, m) {
			return true
		}
	}

	// Response accessor patterns on any variable name
	if strings.Contains(lower, ".status(...)") || strings.Contains(lower, ".ok(...)") ||
		strings.Contains(lower, ".json(...)") || strings.Contains(lower, ".text(...)") ||
		strings.Contains(lower, ".body(...)") || strings.Contains(lower, ".headers(...)") {
		return true
	}

	return false
}

// isSecret checks if a variable name looks like a secret based on naming patterns.
func isSecret(name string) bool {
	return secretNameRe.MatchString(name)
}

// isTestDataItem checks if a DetectedTestData item should be classified as test data
// (request body values, page.fill values, form fields, etc.)
func isTestDataItem(item models.DetectedTestData) bool {
	switch item.Usage {
	case "request_body", "page_fill":
		return true
	}
	switch item.Category {
	case "test_input", "ui_input":
		return true
	}
	return false
}

// detectSmartVariables suggests variables based on API host patterns.
func detectSmartVariables(baseURL string) []string {
	if baseURL == "" {
		return nil
	}
	lower := strings.ToLower(baseURL)
	var suggestions []string
	if strings.Contains(lower, "api.github.com") {
		suggestions = append(suggestions, "GITHUB_TOKEN")
	}
	if strings.Contains(lower, "api.stripe.com") {
		suggestions = append(suggestions, "STRIPE_API_KEY")
	}
	if strings.Contains(lower, "api.openai.com") {
		suggestions = append(suggestions, "OPENAI_API_KEY")
	}
	if strings.Contains(lower, "api.sendgrid.com") {
		suggestions = append(suggestions, "SENDGRID_API_KEY")
	}
	if strings.Contains(lower, "api.twilio.com") {
		suggestions = append(suggestions, "TWILIO_AUTH_TOKEN")
	}
	if strings.Contains(lower, "api.slack.com") {
		suggestions = append(suggestions, "SLACK_TOKEN")
	}
	return suggestions
}

// appendUnique appends items to a slice, skipping duplicates.
func appendUnique(existing []string, items ...string) []string {
	seen := make(map[string]bool, len(existing))
	for _, s := range existing {
		seen[s] = true
	}
	for _, s := range items {
		if !seen[s] {
			seen[s] = true
			existing = append(existing, s)
		}
	}
	return existing
}

// FlattenClassifiedVariables returns all user-facing variables (secrets + runtime)
// as a single VariableDetection slice for backward compatibility.
func FlattenClassifiedVariables(cv *models.ClassifiedVariables) []models.VariableDetection {
	var all []models.VariableDetection
	all = append(all, cv.Secrets...)
	all = append(all, cv.RuntimeVariables...)
	return all
}

// frameworkConstructKind returns the framework construct kind if the expression
// is a known Playwright/test-framework pattern, or "" if it's a true unresolved value.
func frameworkConstructKind(expr string) string {
	lower := strings.ToLower(expr)
	// Playwright locator methods
	locatorPatterns := []string{
		".getbyrole(", ".getbytext(", ".getbytestid(", ".getbylabel(",
		".getbyplaceholder(", ".getbyalttext(", ".getbytitle(",
		".locator(", ".nth(", ".first(", ".last(",
	}
	for _, p := range locatorPatterns {
		if strings.Contains(lower, p) {
			return "locator"
		}
	}
	// Playwright/Jest matchers
	matcherPatterns := []string{
		"expect.objectcontaining(", "expect.arraycontaining(",
		"expect.stringcontaining(", "expect.stringmatching(",
		"expect.anything(", "expect.any(",
	}
	for _, p := range matcherPatterns {
		if strings.Contains(lower, p) {
			return "matcher"
		}
	}
	// Assertion chains
	if strings.Contains(lower, ".tobevisible(") || strings.Contains(lower, ".tobehidden(") ||
		strings.Contains(lower, ".tobechecked(") || strings.Contains(lower, ".tobeenabled(") ||
		strings.Contains(lower, ".tobedisabled(") || strings.Contains(lower, ".tohavetext(") ||
		strings.Contains(lower, ".tohavevalue(") || strings.Contains(lower, ".tohavecount(") {
		return "assertion"
	}
	return ""
}

// detectSecretAliases finds secrets that likely refer to the same credential.
// For example, GITHUB_TOKEN and API_TOKEN may both be used in Authorization headers.
func detectSecretAliases(secrets []models.VariableDetection, derivedHeaders map[string]models.DerivedHeader) []models.SecretAlias {
	if len(secrets) < 2 {
		return nil
	}

	// Group secrets by which derived header they serve
	headerToSecrets := make(map[string][]string)
	for _, dh := range derivedHeaders {
		headerToSecrets[dh.Name] = append(headerToSecrets[dh.Name], dh.DependsOn)
	}

	var aliases []models.SecretAlias

	// If multiple secrets feed the same header, they're aliases
	for header, deps := range headerToSecrets {
		if len(deps) > 1 {
			primary := deps[0]
			for _, dep := range deps[1:] {
				aliases = append(aliases, models.SecretAlias{
					Name:    dep,
					AliasOf: primary,
					Reason:  fmt.Sprintf("both used in %s header", header),
				})
			}
		}
	}

	// Name-based heuristic: if secret names share the same token concept
	tokenSecrets := []string{}
	for _, s := range secrets {
		lower := strings.ToLower(s.Name)
		if strings.Contains(lower, "token") || strings.Contains(lower, "api_key") || strings.Contains(lower, "apikey") {
			tokenSecrets = append(tokenSecrets, s.Name)
		}
	}
	if len(tokenSecrets) > 1 {
		// Pick the most specific one as primary (longest name with service prefix)
		primary := tokenSecrets[0]
		for _, name := range tokenSecrets[1:] {
			if len(name) > len(primary) {
				primary, name = name, primary
			}
			// Avoid duplicating header-based aliases
			alreadyAliased := false
			for _, a := range aliases {
				if a.Name == name && a.AliasOf == primary {
					alreadyAliased = true
					break
				}
			}
			if !alreadyAliased {
				aliases = append(aliases, models.SecretAlias{
					Name:    name,
					AliasOf: primary,
					Reason:  "both appear to be authentication tokens — can reuse " + primary,
				})
			}
		}
	}

	return aliases
}

// generateAuthGuidance produces context-aware instructions for configuring secrets.
func generateAuthGuidance(secrets []models.VariableDetection, baseURL string) []models.AuthGuidance {
	lower := strings.ToLower(baseURL)

	// Build guidance per secret, then deduplicate by purpose.
	type entry struct {
		guidance models.AuthGuidance
		vars     []string
	}
	seen := map[string]*entry{} // keyed by Purpose
	var order []string          // preserve first-seen order

	for _, s := range secrets {
		name := strings.ToLower(s.Name)
		g := models.AuthGuidance{VarName: s.Name}

		switch {
		case strings.Contains(name, "github") || strings.Contains(name, "gh_") ||
			strings.Contains(lower, "api.github.com"):
			g.Purpose = "GitHub API requires authentication to create issues and access repositories."
			g.CreateURL = "https://github.com/settings/tokens"
			g.CreateSteps = "GitHub → Settings → Developer settings → Personal access tokens"
			g.Scopes = []string{"repo", "issues", "read:user"}
		case strings.Contains(name, "stripe"):
			g.Purpose = "Stripe API requires a secret key for payment operations."
			g.CreateURL = "https://dashboard.stripe.com/apikeys"
			g.CreateSteps = "Stripe Dashboard → Developers → API keys"
			g.Scopes = []string{"payments", "customers"}
		case strings.Contains(name, "openai"):
			g.Purpose = "OpenAI API requires an API key for model access."
			g.CreateURL = "https://platform.openai.com/api-keys"
			g.CreateSteps = "OpenAI Platform → API keys → Create new secret key"
			g.Scopes = []string{"model:*"}
		case strings.Contains(name, "slack"):
			g.Purpose = "Slack API requires a bot or user token."
			g.CreateURL = "https://api.slack.com/apps"
			g.CreateSteps = "Slack API → Your Apps → OAuth & Permissions"
			g.Scopes = []string{"chat:write", "channels:read"}
		case strings.Contains(name, "sendgrid"):
			g.Purpose = "SendGrid requires an API key for sending emails."
			g.CreateURL = "https://app.sendgrid.com/settings/api_keys"
			g.CreateSteps = "SendGrid → Settings → API Keys → Create API Key"
			g.Scopes = []string{"mail.send"}
		case strings.Contains(name, "twilio"):
			g.Purpose = "Twilio requires Auth Token for SMS/voice operations."
			g.CreateURL = "https://console.twilio.com"
			g.CreateSteps = "Twilio Console → Account → API keys & tokens"
			g.Scopes = []string{"messaging", "voice"}
		default:
			g.Purpose = "Authentication token or API key required by your tests."
			g.CreateSteps = "Check your service provider's documentation for token creation."
		}

		if e, ok := seen[g.Purpose]; ok {
			e.vars = append(e.vars, s.Name)
		} else {
			seen[g.Purpose] = &entry{guidance: g, vars: []string{s.Name}}
			order = append(order, g.Purpose)
		}
	}

	guidance := make([]models.AuthGuidance, 0, len(order))
	for _, purpose := range order {
		e := seen[purpose]
		// Use the first variable name as representative; list all in VarName if multiple
		g := e.guidance
		if len(e.vars) > 1 {
			g.VarName = strings.Join(e.vars, ", ")
		}
		guidance = append(guidance, g)
	}

	return guidance
}

// AnalyzeReplayability determines which tests are fully replayable,
// which need variable configuration, and which are partially imported.
func AnalyzeReplayability(
	suiteDetails []models.ReplayabilitySuiteRef,
	secrets []models.VariableDetection,
	unresolvedCount int,
) *models.ReplayabilityStatus {
	secretNames := make(map[string]bool)
	for _, s := range secrets {
		secretNames[s.Name] = true
	}

	status := &models.ReplayabilityStatus{}
	for _, suite := range suiteDetails {
		for _, test := range suite.Tests {
			status.Total++
			detail := models.ReplayabilityDetail{
				TestName:  test.Name,
				SuiteName: suite.SuiteName,
			}

			// Check if test uses any secrets
			needsSecret := false
			for _, usedVar := range test.UsedVars {
				if secretNames[usedVar] {
					needsSecret = true
					break
				}
			}

			switch {
			case test.StepCount == 0:
				detail.Status = "unsupported"
				detail.Reason = "No steps could be imported"
				status.Unsupported++
			case test.Classification == "network_routing":
				detail.Status = "unsupported"
				detail.Reason = "Test relies on network interception (route/mock) which cannot be replayed in a browser session"
				status.Unsupported++
			case needsSecret:
				detail.Status = "needs_config"
				detail.Reason = "Requires authentication secrets"
				status.NeedsConfig++
			case test.HasUnresolved:
				detail.Status = "needs_config"
				detail.Reason = "Contains unresolved helper calls or missing fixtures"
				status.NeedsConfig++
			case test.HasNetworkSteps:
				detail.Status = "skipped_advanced"
				detail.Reason = "Network interception steps are skipped; all browser interactions run normally"
				status.SkippedAdvanced++
			default:
				detail.Status = "replayable"
				status.FullyReplayable++
			}

			status.Details = append(status.Details, detail)
		}
	}

	return status
}
