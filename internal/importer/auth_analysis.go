package importer

import (
	"regexp"
	"strings"

	"github.com/plate-platform/assure-api/internal/models"
)

// ─── Auth Requirement Analysis ─────────────────────────────────
//
// Analyses test steps AFTER workflows are built to detect:
// 1. Navigation to protected routes (e.g., /account, /dashboard)
// 2. User-specific assertions (e.g., "Jane Doe", specific emails)
// 3. Missing authentication flows (no login steps before protected pages)
// 4. Provides remediation suggestions

// AuthAnalysis describes the authentication requirements of a single test.
type AuthAnalysis struct {
	RequiresAuth           bool             `json:"requires_auth"`
	Reasons                []string         `json:"reasons,omitempty"`
	ProtectedRoutes        []string         `json:"protected_routes,omitempty"`
	UserSpecificAssertions []UserAssertion  `json:"user_specific_assertions,omitempty"`
	HasLoginStep           bool             `json:"has_login_step"`
	HasStorageState        bool             `json:"has_storage_state"`
	Suggestions            []AuthSuggestion `json:"suggestions,omitempty"`
	Severity               string           `json:"severity"` // "info", "warning", "blocking"
}

// UserAssertion represents an assertion that depends on user-specific data.
type UserAssertion struct {
	StepIndex   int    `json:"step_index"`
	Description string `json:"description"`
	Value       string `json:"value"`
	Reason      string `json:"reason"` // e.g., "Contains personal name", "Contains email"
}

// AuthSuggestion is a remediation recommendation.
type AuthSuggestion struct {
	Type        string `json:"type"` // "insert_login", "use_session", "api_auth", "configure_env"
	Title       string `json:"title"`
	Description string `json:"description"`
	Priority    int    `json:"priority"` // 1 = highest
}

// Common protected route patterns
var protectedRoutePatterns = []string{
	"/account", "/dashboard", "/profile", "/settings",
	"/my-", "/my_", "/admin", "/checkout", "/cart",
	"/orders", "/billing", "/subscription", "/preferences",
	"/notifications", "/inbox", "/messages", "/favorites",
	"/wishlist", "/history", "/bookmarks",
}

// Common login/auth URL patterns
var loginURLPatterns = []string{
	"/login", "/signin", "/sign-in", "/auth/login",
	"/auth/signin", "/authenticate", "/sso", "/oauth",
}

// Patterns that indicate user-specific assertion values
var userSpecificPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)^[A-Z][a-z]+ [A-Z][a-z]+$`),                        // "Jane Doe", "John Smith"
	regexp.MustCompile(`(?i)[a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+\.[a-zA-Z]{2,}`),   // email addresses
	regexp.MustCompile(`(?i)^(my account|my profile|my orders|my dashboard)$`), // possessive labels
	regexp.MustCompile(`(?i)^welcome,?\s+\w+`),                                 // "Welcome, Jane" / "Welcome Jane"
	regexp.MustCompile(`(?i)^(hi|hello|hey),?\s+\w+`),                          // "Hi, Jane"
}

// Reasons for each pattern
var userSpecificReasons = []string{
	"Contains personal name (first + last)",
	"Contains email address",
	"Contains user-specific account label",
	"Contains personalized welcome message",
	"Contains personalized greeting",
}

// AnalyzeAuthRequirements examines a test's steps to determine if it
// requires authentication and produces suggestions when auth is missing.
func AnalyzeAuthRequirements(tw *TestWorkflow, authFlows *AuthFlowResult) *AuthAnalysis {
	analysis := &AuthAnalysis{
		Severity: "info",
	}

	// 1. Detect protected route navigations
	for _, step := range tw.Steps {
		if step.Type == "navigate" {
			url := step.URL
			if url == "" {
				url = step.Selector
			}
			if url == "" {
				url = step.Value
			}
			if isProtectedRoute(url) {
				analysis.RequiresAuth = true
				analysis.ProtectedRoutes = appendUnique(analysis.ProtectedRoutes, url)
				analysis.Reasons = appendUnique(analysis.Reasons, "Navigates to protected route: "+extractPath(url))
			}
		}
	}

	// 2. Detect user-specific assertion values
	for i, step := range tw.Steps {
		if isAssertionStep(step) && step.Value != "" {
			for j, pat := range userSpecificPatterns {
				if pat.MatchString(step.Value) {
					analysis.RequiresAuth = true
					analysis.UserSpecificAssertions = append(analysis.UserSpecificAssertions, UserAssertion{
						StepIndex:   i,
						Description: step.Description,
						Value:       step.Value,
						Reason:      userSpecificReasons[j],
					})
					analysis.Reasons = appendUnique(analysis.Reasons,
						"Asserts user-specific content: \""+step.Value+"\" ("+userSpecificReasons[j]+")")
					break
				}
			}
		}
	}

	// 3. Check if the test already has authentication steps (concrete or resolved helpers)
	for _, step := range tw.Steps {
		if step.Type == "navigate" {
			url := step.URL
			if url == "" {
				url = step.Selector
			}
			if isLoginURL(url) {
				analysis.HasLoginStep = true
				break
			}
		}
		// Check for credential fill actions
		if (step.Type == "fill" || step.Action == "fill" || step.Action == "type") && isCredentialSelector(step.Selector) {
			analysis.HasLoginStep = true
			break
		}
	}

	// 3b. Detect unresolved auth helpers — these represent authentication that was
	// attempted in beforeEach but could not be resolved during import.
	// We surface them as "auth attempted but setup incomplete" rather than "no auth".
	var unresolvedAuthHelpers []string
	for _, step := range tw.Steps {
		if step.Type != "unresolved_helper" {
			continue
		}
		cat, _ := step.Metadata["helper_category"].(string)
		if cat == "auth" {
			unresolvedAuthHelpers = append(unresolvedAuthHelpers, step.Action+"()")
		}
	}
	if len(unresolvedAuthHelpers) > 0 {
		analysis.RequiresAuth = true
		analysis.Reasons = appendUnique(analysis.Reasons,
			"Unresolved auth helper(s) detected: "+strings.Join(unresolvedAuthHelpers, ", ")+
				" — authentication was configured in beforeEach/setup but the helper method could not be resolved during import")
	}

	// 4. Check if the project uses storageState
	if authFlows != nil && authFlows.HasStorageState {
		analysis.HasStorageState = true
	}

	// 5. Generate suggestions if auth is required but missing
	if analysis.RequiresAuth && !analysis.HasLoginStep && !analysis.HasStorageState {
		// If we detected unresolved auth helpers, this is a blocking issue —
		// the test will definitely fail because login steps are missing.
		if len(unresolvedAuthHelpers) > 0 {
			analysis.Severity = "blocking"
			analysis.Suggestions = append(analysis.Suggestions, AuthSuggestion{
				Type:        "resolve_auth_helper",
				Title:       "Resolve authentication helper import",
				Description: "The helper(s) " + strings.Join(unresolvedAuthHelpers, ", ") + " could not be resolved during import. Ensure the page-object class files are included in the import and that the method is exported. Once resolved, the login steps will be fully imported.",
				Priority:    1,
			})
		} else {
			analysis.Severity = "warning"
		}

		analysis.Suggestions = append(analysis.Suggestions, AuthSuggestion{
			Type:        "insert_login",
			Title:       "Insert login step before test",
			Description: "Add a login flow at the beginning of this test to authenticate before accessing protected routes. You can create a reusable login helper.",
			Priority:    2,
		})

		analysis.Suggestions = append(analysis.Suggestions, AuthSuggestion{
			Type:        "use_session",
			Title:       "Use stored session / cookies",
			Description: "Configure a pre-authenticated browser session (storageState) to skip the login UI. Export cookies from an authenticated session and load them before test execution.",
			Priority:    3,
		})

		analysis.Suggestions = append(analysis.Suggestions, AuthSuggestion{
			Type:        "api_auth",
			Title:       "Use API-based authentication",
			Description: "Authenticate via API (POST /auth/login) before the UI test starts. This is faster and more reliable than UI-based login.",
			Priority:    4,
		})

		// If there are user-specific assertions, add a data setup suggestion
		if len(analysis.UserSpecificAssertions) > 0 {
			analysis.Suggestions = append(analysis.Suggestions, AuthSuggestion{
				Type:        "configure_env",
				Title:       "Configure test user credentials",
				Description: "Set up environment variables for test user credentials (TEST_USER_EMAIL, TEST_USER_PASSWORD, TEST_USER_NAME) so the test can authenticate with the correct account.",
				Priority:    5,
			})
		}
	} else if analysis.RequiresAuth && (analysis.HasLoginStep || analysis.HasStorageState) {
		analysis.Severity = "info"
		analysis.Reasons = appendUnique(analysis.Reasons, "Auth is handled by existing login steps or stored session")
	}

	if !analysis.RequiresAuth {
		analysis.Severity = "info"
	}

	return analysis
}

// AnalyzeAllAuthRequirements runs auth analysis on all test workflows.
func AnalyzeAllAuthRequirements(workflows []Workflow, authFlows *AuthFlowResult) {
	for i := range workflows {
		for j := range workflows[i].Tests {
			workflows[i].Tests[j].AuthAnalysis = AnalyzeAuthRequirements(&workflows[i].Tests[j], authFlows)
		}
	}
}

// isProtectedRoute checks if a URL targets a page that typically requires authentication.
func isProtectedRoute(rawURL string) bool {
	if rawURL == "" {
		return false
	}
	lower := strings.ToLower(rawURL)
	// Skip login/auth pages themselves — they are public
	for _, lp := range loginURLPatterns {
		if strings.Contains(lower, lp) {
			return false
		}
	}
	for _, pattern := range protectedRoutePatterns {
		if strings.Contains(lower, pattern) {
			return true
		}
	}
	return false
}

// extractPath extracts the path portion from a URL for display.
func extractPath(rawURL string) string {
	// Simple extraction — find the path after the host
	idx := strings.Index(rawURL, "://")
	if idx >= 0 {
		rest := rawURL[idx+3:]
		slashIdx := strings.Index(rest, "/")
		if slashIdx >= 0 {
			return rest[slashIdx:]
		}
	}
	if strings.HasPrefix(rawURL, "/") {
		return rawURL
	}
	return rawURL
}

// isAssertionStep returns true if a step performs an assertion.
func isAssertionStep(step models.TestStep) bool {
	return step.Type == "assert" ||
		strings.HasPrefix(step.Action, "assert") ||
		strings.HasPrefix(step.Type, "assert")
}
