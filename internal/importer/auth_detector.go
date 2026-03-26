package importer

import "strings"

// ─── Auth Flow Detection ───────────────────────────────────────
//
// Detects authentication-related patterns in the semantic model:
// - Login page navigations (URLs containing /login, /signin, /auth)
// - Credential fill actions (username, password, email fields)
// - Auth submit actions (login/sign-in buttons)
// - Storage state usage (pre-authenticated browser contexts)
// - Token-based auth patterns in API calls (Authorization headers)

// AuthFlowResult captures detected authentication patterns.
type AuthFlowResult struct {
	HasLoginFlow     bool     `json:"has_login_flow"`
	HasStorageState  bool     `json:"has_storage_state"`
	HasTokenAuth     bool     `json:"has_token_auth"`
	LoginURLs        []string `json:"login_urls,omitempty"`
	CredentialFields []string `json:"credential_fields,omitempty"`
	AuthStepIndices  []int    `json:"auth_step_indices,omitempty"` // indices into the step list
	StorageStatePath string   `json:"storage_state_path,omitempty"`
}

// DetectAuthFlows scans the semantic model for authentication patterns.
// It examines global beforeEach, suite-level beforeEach, and individual
// tests for login sequences and auth configuration.
func DetectAuthFlows(model *SemanticModel) *AuthFlowResult {
	result := &AuthFlowResult{}

	// Check storageState in config
	if model.Config.StorageState != "" {
		result.HasStorageState = true
		result.StorageStatePath = model.Config.StorageState
	}

	// Check for token-based auth in headers
	for key := range model.Config.ExtraHTTPHeaders {
		if strings.EqualFold(key, "authorization") || strings.EqualFold(key, "x-api-key") {
			result.HasTokenAuth = true
			break
		}
	}

	// Scan global beforeEach for login flows
	detectAuthInSteps(model.GlobalBeforeEach, result)

	// Scan suites
	for i := range model.Suites {
		// Suite-level beforeEach often contains login sequences
		detectAuthInSteps(model.Suites[i].BeforeEach, result)

		// Tag auth steps in individual tests
		for j := range model.Suites[i].Tests {
			detectAuthInSteps(model.Suites[i].Tests[j].Steps, result)
		}
	}

	return result
}

// detectAuthInSteps scans a list of semantic steps for auth-related patterns
// and populates the AuthFlowResult.
func detectAuthInSteps(steps []SemanticStep, result *AuthFlowResult) {
	for i, step := range steps {
		// Detect login navigation
		if step.NodeType == NodeNavigation && isLoginURL(step.URL) {
			result.HasLoginFlow = true
			result.LoginURLs = appendUnique(result.LoginURLs, step.URL)
			result.AuthStepIndices = append(result.AuthStepIndices, i)
			continue
		}

		// Detect credential fill actions
		if step.NodeType == NodeUIAction && (step.Action == "fill" || step.Action == "type") {
			if isCredentialSelector(step.Selector) {
				result.HasLoginFlow = true
				result.CredentialFields = appendUnique(result.CredentialFields, step.Selector)
				result.AuthStepIndices = append(result.AuthStepIndices, i)
				continue
			}
		}

		// Detect login submit buttons
		if step.NodeType == NodeUIAction && step.Action == "click" {
			if isLoginButton(step.Selector) {
				result.HasLoginFlow = true
				result.AuthStepIndices = append(result.AuthStepIndices, i)
				continue
			}
		}

		// Detect Authorization headers in API calls
		if step.NodeType == NodeAPICall {
			for key := range step.Headers {
				if strings.EqualFold(key, "authorization") || strings.EqualFold(key, "x-api-key") {
					result.HasTokenAuth = true
					break
				}
			}
		}
	}
}

// isLoginURL checks if a URL looks like a login/auth endpoint.
func isLoginURL(url string) bool {
	if url == "" {
		return false
	}
	lower := strings.ToLower(url)
	patterns := []string{"/login", "/signin", "/sign-in", "/auth", "/sso", "/oauth", "/authenticate"}
	for _, p := range patterns {
		if strings.Contains(lower, p) {
			return true
		}
	}
	return false
}

// isCredentialSelector checks if a selector targets a username/password/email field.
func isCredentialSelector(selector string) bool {
	if selector == "" {
		return false
	}
	lower := strings.ToLower(selector)
	patterns := []string{
		"password", "passwd", "pass",
		"username", "user-name", "user_name",
		"email", "e-mail",
		"login", "signin",
		"type=\"password\"",
		"#password", "#username", "#email",
		"name=\"password\"", "name=\"username\"", "name=\"email\"",
	}
	for _, p := range patterns {
		if strings.Contains(lower, p) {
			return true
		}
	}
	return false
}

// isLoginButton checks if a selector targets a login/submit button.
func isLoginButton(selector string) bool {
	if selector == "" {
		return false
	}
	lower := strings.ToLower(selector)
	patterns := []string{
		"login", "log-in", "log_in",
		"signin", "sign-in", "sign_in",
		"submit", "btn-login", "btn-submit",
		"type=\"submit\"",
	}
	for _, p := range patterns {
		if strings.Contains(lower, p) {
			return true
		}
	}
	return false
}

// appendUnique appends a string to a slice only if it's not already present.
func appendUnique(slice []string, s string) []string {
	for _, existing := range slice {
		if existing == s {
			return slice
		}
	}
	return append(slice, s)
}
