package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/plate-platform/assure-api/models"
)

// AuthProvider applies an authentication strategy to a live browser session
// before page capture. Keeping this an interface lets future strategies
// (storageState, SSO) slot in without changing capture callers. MVP ships only
// LoginStepsAuthProvider.
type AuthProvider interface {
	Apply(ctx context.Context, session *BrowserSession, cfg *models.ProjectAuthConfig, vars map[string]string) models.AuthResult
}

// LoginStepsAuthProvider drives a configured login form using the existing step
// dispatcher. It delegates to BrowserbaseService.ApplyAuth.
type LoginStepsAuthProvider struct{ svc *BrowserbaseService }

func NewLoginStepsAuthProvider(svc *BrowserbaseService) *LoginStepsAuthProvider {
	return &LoginStepsAuthProvider{svc: svc}
}

func (p *LoginStepsAuthProvider) Apply(ctx context.Context, session *BrowserSession, cfg *models.ProjectAuthConfig, vars map[string]string) models.AuthResult {
	return p.svc.ApplyAuth(ctx, session, cfg, vars)
}

var (
	errAuthTimeout     = errors.New("auth_timeout")
	errAuthMissingVar  = errors.New("auth_missing_variable")
)

// ApplyAuth runs the configured login sequence inside `session` and classifies
// the resulting page. It currently supports Type == login_steps; anything else
// returns not_configured. Never returns secret values in the result.
func (s *BrowserbaseService) ApplyAuth(ctx context.Context, session *BrowserSession, cfg *models.ProjectAuthConfig, vars map[string]string) models.AuthResult {
	if !cfg.IsAuthEnabled() {
		return models.AuthResult{Status: models.AuthStatusNotConfigured, CapturedSurface: models.AuthSurfacePublicPage}
	}

	res := models.AuthResult{Attempted: true, CapturedSurface: models.AuthSurfaceUnknown}
	timeout := time.Duration(cfg.EffectiveTimeoutSeconds()) * time.Second

	if err := s.ExecuteAuthStepsOnSession(ctx, session, cfg.LoginSteps, vars, timeout); err != nil {
		res.Status = models.AuthStatusFailed
		res.LoginPageOnly = true
		res.CapturedSurface = models.AuthSurfaceLoginPage
		res.Reason = err.Error()
		switch {
		case errors.Is(err, errAuthTimeout):
			res.FailureCode = models.AuthFailTimeout
		case errors.Is(err, errAuthMissingVar):
			res.FailureCode = models.AuthFailMissingVariable
		default:
			res.FailureCode = models.AuthFailStepFailed
		}
		// A captcha/MFA wall is a more useful signal than a generic step failure.
		if h := s.loginHeuristic(session); h.HasCaptcha {
			res.FailureCode = models.AuthFailCaptchaDetected
		} else if h.HasMFA {
			res.FailureCode = models.AuthFailMFADetected
		}
		return res
	}

	// Let the post-submit navigation/redirect settle before classifying. The
	// success heuristic (and even PostLoginURLPattern) otherwise races the
	// redirect and false-negatives with "login_page_still_visible" even when the
	// login actually succeeded.
	time.Sleep(2 * time.Second)

	// Steps executed — classify the resulting surface.
	strongConfigured := cfg.SuccessSelector != "" || cfg.PostLoginURLPattern != ""
	passStrong := true
	var strongMiss string

	if cfg.PostLoginURLPattern != "" {
		if re, err := regexp.Compile(cfg.PostLoginURLPattern); err == nil {
			if !re.MatchString(s.currentURL(session)) {
				passStrong = false
				strongMiss = models.AuthFailPostLoginURLNoMatch
			}
		}
	}
	if passStrong && cfg.SuccessSelector != "" {
		if !s.selectorVisible(session, cfg.SuccessSelector) {
			passStrong = false
			strongMiss = models.AuthFailSuccessSelectorMiss
		}
	}

	h := s.loginHeuristic(session)

	if strongConfigured {
		if passStrong {
			res.Status = models.AuthStatusSucceeded
			res.Succeeded = true
			res.CapturedSurface = models.AuthSurfaceAuthenticatedApp
			return res
		}
		res.Status = models.AuthStatusFailed
		res.LoginPageOnly = true
		res.CapturedSurface = models.AuthSurfaceLoginPage
		res.FailureCode = pickFailureCode(h, strongMiss)
		return res
	}

	// No strong success signal configured → the heuristic decides.
	switch {
	case h.HasCaptcha:
		res.Status, res.LoginPageOnly, res.CapturedSurface, res.FailureCode =
			models.AuthStatusFailed, true, models.AuthSurfaceLoginPage, models.AuthFailCaptchaDetected
	case h.HasMFA:
		res.Status, res.LoginPageOnly, res.CapturedSurface, res.FailureCode =
			models.AuthStatusFailed, true, models.AuthSurfaceLoginPage, models.AuthFailMFADetected
	case h.HasPassword || strings.Contains(strings.ToLower(s.currentURL(session)), "/login"):
		res.Status, res.LoginPageOnly, res.CapturedSurface, res.FailureCode =
			models.AuthStatusFailed, true, models.AuthSurfaceLoginPage, models.AuthFailLoginPageStillVisible
	default:
		res.Status = models.AuthStatusUnknownSuccess
		res.CapturedSurface = models.AuthSurfaceUnknown
	}
	return res
}

func pickFailureCode(h loginHeuristic, fallback string) string {
	switch {
	case h.HasCaptcha:
		return models.AuthFailCaptchaDetected
	case h.HasMFA:
		return models.AuthFailMFADetected
	case fallback != "":
		return fallback
	case h.HasPassword:
		return models.AuthFailLoginPageStillVisible
	default:
		return models.AuthFailUnknown
	}
}

// ExecuteAuthStepsOnSession converts restricted AuthSteps into canonical
// TestSteps (enforcing the allowlist + resolving credential variables) and runs
// them through the existing step dispatcher in the same session, bounded by
// `timeout`. Resolved credential values are NEVER logged.
func (s *BrowserbaseService) ExecuteAuthStepsOnSession(
	ctx context.Context, session *BrowserSession, steps []models.AuthStep, vars map[string]string, timeout time.Duration,
) error {
	if session == nil || session.ChromeCtx == nil {
		return fmt.Errorf("auth: no live browser session")
	}

	authCtx, cancel := context.WithTimeout(session.ChromeCtx, timeout)
	defer cancel()
	cdpCtx := context.WithValue(authCtx, cdpURLContextKey{}, session.ConnectURL)

	for i := range steps {
		if authCtx.Err() != nil {
			return fmt.Errorf("%w before step %d", errAuthTimeout, i+1)
		}
		ts, err := steps[i].ToTestStep(vars)
		if err != nil {
			if strings.Contains(err.Error(), "missing variable") {
				return fmt.Errorf("%w: %v", errAuthMissingVar, err)
			}
			return fmt.Errorf("auth step %d (%s): %w", i+1, steps[i].Action, err)
		}

		// Safe to log: action/selector/value_key — never the resolved value.
		fmt.Printf("[auth] step %d action=%s selector=%q value_source=%s value_key=%s\n",
			i+1, steps[i].Action, steps[i].Selector, steps[i].ValueSource, steps[i].ValueKey)

		if err := s.executeStep(cdpCtx, &ts); err != nil {
			if err == errStepSkipped || steps[i].Optional {
				continue
			}
			if authCtx.Err() != nil {
				return fmt.Errorf("%w during step %d", errAuthTimeout, i+1)
			}
			// Redact this step's resolved value out of the error, just in case.
			msg := err.Error()
			if ts.Value != "" {
				msg = strings.ReplaceAll(msg, ts.Value, "[REDACTED]")
			}
			return fmt.Errorf("auth step %d (%s) failed: %s", i+1, steps[i].Action, msg)
		}
	}

	if errors.Is(authCtx.Err(), context.DeadlineExceeded) {
		return errAuthTimeout
	}
	return nil
}

// loginHeuristic is a best-effort read of the post-login page state, used only
// to classify failures. It is internal chromedp introspection — NOT a user
// AuthStep — so it is exempt from the AuthStep allowlist.
type loginHeuristic struct {
	HasPassword bool `json:"hasPassword"`
	HasCaptcha  bool `json:"hasCaptcha"`
	HasMFA      bool `json:"hasMFA"`
}

const loginHeuristicJS = `(function(){
  function has(sel){ try { return document.querySelector(sel) != null; } catch(e){ return false; } }
  var body = document.body ? (document.body.innerText || "") : "";
  var hasPassword = has("input[type='password']");
  var hasCaptcha = has("iframe[src*='recaptcha']") || has("iframe[src*='hcaptcha']") ||
                   has(".g-recaptcha") || has("[class*='captcha']") || has("[id*='captcha']");
  var hasMFA = has("input[autocomplete='one-time-code']") ||
               /one[\s-]?time code|verification code|two[\s-]?factor|\b2fa\b|\bmfa\b|authenticator app/i.test(body);
  return JSON.stringify({hasPassword: hasPassword, hasCaptcha: hasCaptcha, hasMFA: hasMFA});
})()`

func (s *BrowserbaseService) loginHeuristic(session *BrowserSession) loginHeuristic {
	if session == nil || session.ChromeCtx == nil {
		return loginHeuristic{}
	}
	ctx, cancel := context.WithTimeout(session.ChromeCtx, 3*time.Second)
	defer cancel()
	var raw string
	if err := chromedp.Run(ctx, chromedp.Evaluate(loginHeuristicJS, &raw)); err != nil {
		return loginHeuristic{}
	}
	var h loginHeuristic
	_ = json.Unmarshal([]byte(raw), &h)
	return h
}

func (s *BrowserbaseService) currentURL(session *BrowserSession) string {
	if session == nil || session.ChromeCtx == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(session.ChromeCtx, 3*time.Second)
	defer cancel()
	var u string
	_ = chromedp.Run(ctx, chromedp.Location(&u))
	return u
}

// ─── Runner auto-login (Issue 2a) ────────────────────────────────────────────
//
// For a login-gated project, the test runner logs in on the execution session
// before running the test's steps — so generated/recorded tests stay clean (no
// login in the body) yet run authenticated. The auth_config + resolved variables
// ride on the run context; the browser execution methods call applyRunAuth right
// after the session connects.

type runAuthCtxKey struct{}

type runAuth struct {
	cfg  *models.ProjectAuthConfig
	vars map[string]string
}

// WithRunAuth attaches a project's auth_config + resolved variables to ctx so the
// runner authenticates the execution session before the test steps. No-op (ctx
// returned unchanged) when auth is not enabled.
func WithRunAuth(ctx context.Context, cfg *models.ProjectAuthConfig, vars map[string]string) context.Context {
	if !cfg.IsAuthEnabled() {
		return ctx
	}
	return context.WithValue(ctx, runAuthCtxKey{}, runAuth{cfg: cfg, vars: vars})
}

// applyRunAuth runs the configured login on `session` when the ctx carries
// run-auth, returning a descriptive error if login fails so the caller can fail
// the run cleanly. No-op when no auth is configured. Credentials are never
// logged (ApplyAuth/ExecuteAuthStepsOnSession only log safe fields).
func (s *BrowserbaseService) applyRunAuth(ctx context.Context, session *BrowserSession) error {
	ra, ok := ctx.Value(runAuthCtxKey{}).(runAuth)
	if !ok || !ra.cfg.IsAuthEnabled() {
		return nil
	}
	fmt.Printf("[run-auth] authenticating session %s before test steps\n", session.ID)
	res := s.ApplyAuth(ctx, session, ra.cfg, ra.vars)
	if res.Status != models.AuthStatusFailed {
		return nil
	}
	// The login STEPS ran, but success detection reports a failure. Distinguish a
	// definitive failure (login could not run, hit a wall, or a configured strong
	// signal explicitly missed) from the racy heuristic "login page still
	// visible". With no SuccessSelector / PostLoginURLPattern configured,
	// detection relies on a DOM heuristic that races the post-submit redirect and
	// false-negatives even when login actually worked. Abort on definitive
	// failures; for the racy heuristic, warn and PROCEED — the session cookie is
	// set, the run navigates to the app, and the loop's own vision (or a
	// downstream auth wall) surfaces a genuine failure. This mirrors how
	// analyze/generate capture-anyway instead of aborting.
	if res.FailureCode == models.AuthFailLoginPageStillVisible {
		fmt.Printf("[run-auth] ⚠️ login not confirmed by heuristic (%s) — proceeding anyway; "+
			"set a SuccessSelector or PostLoginURLPattern on the project for deterministic detection\n", res.FailureCode)
		return nil
	}
	return fmt.Errorf("auto-login failed (%s): %s", res.FailureCode, res.Reason)
}

func (s *BrowserbaseService) selectorVisible(session *BrowserSession, sel string) bool {
	if session == nil || session.ChromeCtx == nil || sel == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(session.ChromeCtx, 4*time.Second)
	defer cancel()
	return chromedp.Run(ctx, chromedp.WaitVisible(sel, chromedp.ByQuery)) == nil
}
