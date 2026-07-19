package models

import (
	"fmt"
	"regexp"
	"strings"
)

// ProjectAuthConfig describes an optional login sequence that runs in the same
// browser session immediately before analyze/generate capture, so analysis runs
// against the authenticated application instead of the login screen.
//
// Credentials are NOT stored here — login steps reference project Variables via
// AuthStep.ValueSource/ValueKey. The config holds structure only (steps,
// selectors, URL patterns, variable keys, timeout).
type ProjectAuthConfig struct {
	Type                string     `json:"type"` // AuthTypeNone | AuthTypeLoginSteps
	LoginSteps          []AuthStep `json:"login_steps,omitempty"`
	SuccessSelector     string     `json:"success_selector,omitempty"`
	PostLoginURLPattern string     `json:"post_login_url_pattern,omitempty"`
	AuthTimeoutSeconds  int        `json:"auth_timeout_seconds,omitempty"` // default 60; valid 5..180
}

// AuthStep is a restricted login-bootstrap step. It is deliberately NOT the full
// TestStep surface — only the verbs needed to drive a login form are allowed, so
// auth setup can't run assertions, scripts, uploads, or destructive actions.
type AuthStep struct {
	Action      string `json:"action"`
	Selector    string `json:"selector,omitempty"`
	Value       string `json:"value,omitempty"`
	ValueSource string `json:"value_source,omitempty"` // AuthValueSourceProjectVariable | AuthValueSourceEnv (legacy)
	ValueKey    string `json:"value_key,omitempty"`
	Optional    bool   `json:"optional,omitempty"`
}

// AuthResult is the outcome of applying ProjectAuthConfig before capture. It is
// threaded back to handlers so results can be flagged/tagged. Consumers branch
// on Status / FailureCode / CapturedSurface, not the free-text Reason.
type AuthResult struct {
	Attempted       bool   `json:"attempted"`
	Succeeded       bool   `json:"succeeded"`
	Status          string `json:"status"`                     // AuthStatus*
	FailureCode     string `json:"failure_code,omitempty"`     // AuthFail*
	Reason          string `json:"reason,omitempty"`
	LoginPageOnly   bool   `json:"login_page_only"`
	CapturedSurface string `json:"captured_surface,omitempty"` // AuthSurface*
}

// Auth config types.
const (
	AuthTypeNone       = "none"
	AuthTypeLoginSteps = "login_steps"
)

// AuthStep value sources. "project_variable" is canonical; "env" is the legacy
// alias kept for compatibility — both resolve against project Variables.
const (
	AuthValueSourceProjectVariable = "project_variable"
	AuthValueSourceEnv             = "env"
)

// AuthStep actions (MVP allowlist).
const (
	AuthActionNavigate        = "navigate"
	AuthActionFill            = "fill"
	AuthActionClick           = "click"
	AuthActionPress           = "press"
	AuthActionSelect          = "select"
	AuthActionWaitForSelector = "wait_for_selector"
)

// AuthResult.Status values.
const (
	AuthStatusNotConfigured  = "not_configured"
	AuthStatusSkipped        = "skipped"
	AuthStatusSucceeded      = "succeeded"
	AuthStatusFailed         = "failed"
	AuthStatusUnknownSuccess = "unknown_success"
)

// AuthResult.CapturedSurface values.
const (
	AuthSurfaceAuthenticatedApp = "authenticated_app"
	AuthSurfaceLoginPage        = "login_page"
	AuthSurfacePublicPage       = "public_page"
	AuthSurfaceUnknown          = "unknown"
)

// AuthResult.FailureCode values.
const (
	AuthFailMissingAuthConfig    = "missing_auth_config"
	AuthFailUnsupportedAuthType  = "unsupported_auth_type"
	AuthFailMissingVariable      = "missing_variable"
	AuthFailStepFailed           = "step_failed"
	AuthFailTimeout              = "timeout"
	AuthFailPostLoginURLNoMatch  = "post_login_url_not_matched"
	AuthFailSuccessSelectorMiss  = "success_selector_not_found"
	AuthFailLoginPageStillVisible = "login_page_still_visible"
	AuthFailMFADetected          = "mfa_detected"
	AuthFailCaptchaDetected      = "captcha_detected"
	AuthFailUnknown              = "unknown"
)

// Timeout bounds.
const (
	AuthTimeoutDefaultSeconds = 60
	AuthTimeoutMinSeconds     = 5
	AuthTimeoutMaxSeconds     = 180
)

// authActionVerb maps each allowlisted AuthStep action to the canonical
// TestStep verb (step_verbs.go) the live dispatcher understands.
var authActionVerb = map[string]string{
	AuthActionNavigate:        StepNavigate,
	AuthActionFill:            StepFill,
	AuthActionClick:           StepClick,
	AuthActionPress:           StepPressKey,
	AuthActionSelect:          StepSelect,
	AuthActionWaitForSelector: StepWaitForVisible,
}

// pressKeyAllowlist bounds what `press` may send — navigation/submit keys only,
// never arbitrary text (text entry goes through `fill`).
var pressKeyAllowlist = map[string]bool{
	"Enter": true, "Tab": true, "Escape": true,
	"ArrowDown": true, "ArrowUp": true, "ArrowLeft": true, "ArrowRight": true,
}

// IsAuthEnabled reports whether the config requests a login sequence.
func (c *ProjectAuthConfig) IsAuthEnabled() bool {
	return c != nil && c.Type == AuthTypeLoginSteps
}

// EffectiveTimeoutSeconds returns the configured timeout or the default.
func (c *ProjectAuthConfig) EffectiveTimeoutSeconds() int {
	if c == nil || c.AuthTimeoutSeconds == 0 {
		return AuthTimeoutDefaultSeconds
	}
	return c.AuthTimeoutSeconds
}

func isProjectVariableSource(src string) bool {
	return src == AuthValueSourceProjectVariable || src == AuthValueSourceEnv
}

// AuthConfigValidationResult carries structured validation output: hard Errors
// (reject) plus advisory Warnings (accept, but surface to the user).
type AuthConfigValidationResult struct {
	Valid    bool     `json:"valid"`
	Warnings []string `json:"warnings,omitempty"`
	Errors   []string `json:"errors,omitempty"`
}

// ValidateProjectAuthConfig validates an auth config for persistence and
// execution. When vars is nil, credential-variable references are not verified
// (a warning is emitted) — callers pass nil at project-create time, when
// Variables may not exist yet, and a real map at update/runtime where missing
// references are hard errors. Non-mutating: the timeout default is applied at
// runtime via EffectiveTimeoutSeconds, not here.
func ValidateProjectAuthConfig(cfg *ProjectAuthConfig, vars map[string]string) AuthConfigValidationResult {
	res := AuthConfigValidationResult{Valid: true}
	if cfg == nil {
		return res
	}

	switch cfg.Type {
	case "", AuthTypeNone:
		return res // disabled — nothing else to validate
	case AuthTypeLoginSteps:
		// validate below
	default:
		res.Errors = append(res.Errors, fmt.Sprintf("unsupported auth type %q", cfg.Type))
		res.Valid = false
		return res
	}

	if cfg.AuthTimeoutSeconds != 0 &&
		(cfg.AuthTimeoutSeconds < AuthTimeoutMinSeconds || cfg.AuthTimeoutSeconds > AuthTimeoutMaxSeconds) {
		res.Errors = append(res.Errors,
			fmt.Sprintf("auth_timeout_seconds must be between %d and %d", AuthTimeoutMinSeconds, AuthTimeoutMaxSeconds))
		res.Valid = false
	}

	if cfg.PostLoginURLPattern != "" {
		if _, err := regexp.Compile(cfg.PostLoginURLPattern); err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("invalid post_login_url_pattern: %v", err))
			res.Valid = false
		}
	}

	if len(cfg.LoginSteps) == 0 {
		res.Errors = append(res.Errors, "login_steps must not be empty when type is login_steps")
		res.Valid = false
	}

	for i, step := range cfg.LoginSteps {
		for _, e := range validateAuthStep(step, vars) {
			res.Errors = append(res.Errors, fmt.Sprintf("login_steps[%d]: %s", i, e))
			res.Valid = false
		}
	}

	if vars == nil && len(cfg.LoginSteps) > 0 {
		res.Warnings = append(res.Warnings,
			"credential variable references were not verified (no variables available at this time)")
	}
	if cfg.SuccessSelector == "" && cfg.PostLoginURLPattern == "" {
		res.Warnings = append(res.Warnings,
			"no success_selector or post_login_url_pattern configured; auth result will be unknown_success unless the login-page heuristic detects failure")
	}

	return res
}

// ValidateAuthSteps validates a bare step list against the same allowlist as
// login steps. Used for browser-environment InitSteps, which reuse the
// AuthStep shape outside a ProjectAuthConfig.
func ValidateAuthSteps(steps []AuthStep, vars map[string]string) []string {
	var errs []string
	for i, step := range steps {
		for _, e := range validateAuthStep(step, vars) {
			errs = append(errs, fmt.Sprintf("steps[%d]: %s", i, e))
		}
	}
	return errs
}

// validateAuthStep returns zero or more error strings for one step. When vars is
// non-nil, referenced ValueKeys must exist in it.
func validateAuthStep(s AuthStep, vars map[string]string) []string {
	var errs []string
	if _, ok := authActionVerb[s.Action]; !ok {
		return []string{fmt.Sprintf("unsupported action %q", s.Action)}
	}

	requireVar := func() {
		if !isProjectVariableSource(s.ValueSource) {
			errs = append(errs, "requires value_source=project_variable and value_key")
			return
		}
		if s.ValueKey == "" {
			errs = append(errs, "requires value_key")
			return
		}
		if vars != nil {
			if _, ok := vars[s.ValueKey]; !ok {
				errs = append(errs, fmt.Sprintf("references missing variable %q", s.ValueKey))
			}
		}
	}
	forbidValueFields := func() {
		if s.Value != "" || s.ValueSource != "" || s.ValueKey != "" {
			errs = append(errs, "must not set value/value_source/value_key")
		}
	}

	switch s.Action {
	case AuthActionNavigate:
		if s.Value == "" {
			errs = append(errs, "navigate requires value (URL)")
		}
		if s.ValueSource != "" || s.ValueKey != "" {
			errs = append(errs, "navigate must not set value_source/value_key")
		}
	case AuthActionFill:
		if s.Selector == "" {
			errs = append(errs, "fill requires selector")
		}
		if s.Value != "" {
			errs = append(errs, "fill must not set a literal value; use value_source=project_variable + value_key")
		}
		requireVar()
	case AuthActionClick:
		if s.Selector == "" {
			errs = append(errs, "click requires selector")
		}
		forbidValueFields()
	case AuthActionPress:
		if !pressKeyAllowlist[strings.TrimSpace(s.Value)] {
			errs = append(errs, "press requires value from the safe key allowlist (Enter, Tab, Escape, Arrow*)")
		}
		if s.ValueSource != "" || s.ValueKey != "" {
			errs = append(errs, "press must not set value_source/value_key")
		}
	case AuthActionSelect:
		if s.Selector == "" {
			errs = append(errs, "select requires selector")
		}
		if s.ValueSource != "" {
			requireVar()
		} else if s.Value == "" {
			errs = append(errs, "select requires a literal value or value_source+value_key")
		}
	case AuthActionWaitForSelector:
		if s.Selector == "" {
			errs = append(errs, "wait_for_selector requires selector")
		}
		forbidValueFields()
	}
	return errs
}

// ToTestStep converts a validated AuthStep into the canonical TestStep the live
// dispatcher executes, resolving credential references against vars. Secrets are
// injected as the literal TestStep.Value here (and must be redacted from logs by
// the caller). Returns an error for disallowed actions or missing variables.
func (s AuthStep) ToTestStep(vars map[string]string) (TestStep, error) {
	verb, ok := authActionVerb[s.Action]
	if !ok {
		return TestStep{}, fmt.Errorf("unsupported auth action %q", s.Action)
	}
	ts := TestStep{Type: verb, Selector: s.Selector, Optional: s.Optional}

	resolve := func() (string, error) {
		if !isProjectVariableSource(s.ValueSource) || s.ValueKey == "" {
			return "", fmt.Errorf("action %q requires value_source=project_variable + value_key", s.Action)
		}
		v, ok := vars[s.ValueKey]
		if !ok {
			return "", fmt.Errorf("missing variable %q", s.ValueKey)
		}
		return v, nil
	}

	switch s.Action {
	case AuthActionNavigate:
		ts.URL = s.Value
		ts.Value = s.Value
	case AuthActionFill:
		v, err := resolve()
		if err != nil {
			return TestStep{}, err
		}
		ts.Value = v
	case AuthActionPress:
		ts.Value = s.Value
	case AuthActionSelect:
		if s.ValueSource != "" {
			v, err := resolve()
			if err != nil {
				return TestStep{}, err
			}
			ts.Value = v
		} else {
			ts.Value = s.Value
		}
	case AuthActionClick, AuthActionWaitForSelector:
		// no value
	}
	return ts, nil
}
