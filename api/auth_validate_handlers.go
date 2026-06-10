package api

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/danielgtaylor/huma/v2"
	"github.com/plate-platform/assure-api/models"
)

// ValidateAuthConfigInput drives the "Test Login" endpoint. It runs a project's
// login sequence in a fresh browser session and reports whether authentication
// reached the protected app — without calling the AI provider or creating any
// test cases.
type ValidateAuthConfigInput struct {
	ID   string `path:"id" doc:"Test project ID"`
	Body struct {
		// AuthConfig optionally overrides the project's saved auth_config for
		// this run (lets the UI test edits before saving). Defaults to the
		// saved config.
		AuthConfig *models.ProjectAuthConfig `json:"auth_config,omitempty" doc:"Config to test; defaults to the project's saved auth_config"`
		// IncludeScreenshot returns a base64 PNG of the post-login page. The
		// image may contain authenticated content — it is never persisted.
		IncludeScreenshot bool `json:"include_screenshot,omitempty" doc:"Return a base64 screenshot of the post-login page"`
	}
}

type ValidateAuthConfigOutput struct {
	Body struct {
		models.AuthResult
		ScreenshotBase64 string `json:"screenshot_base64,omitempty" doc:"base64 PNG of the post-login page (only when requested)"`
	}
}

// ValidateProjectAuthConfigEndpoint is the "Test Login" handler. It is gated by
// the platform's standard project-access auth (same as other project endpoints)
// and runs real credentials, so its screenshot is treated as sensitive: returned
// only on request, never stored.
func (s *Server) ValidateProjectAuthConfigEndpoint(ctx context.Context, input *ValidateAuthConfigInput) (*ValidateAuthConfigOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}
	if s.services.Browserbase == nil {
		return nil, huma.Error503ServiceUnavailable("browser service not configured")
	}

	project, err := s.services.DB.GetTestProject(input.ID)
	if err != nil {
		return nil, err
	}

	cfg := input.Body.AuthConfig
	if cfg == nil {
		cfg = project.AuthConfig
	}

	out := &ValidateAuthConfigOutput{}
	if !cfg.IsAuthEnabled() {
		out.Body.AuthResult = models.AuthResult{
			Status:          models.AuthStatusNotConfigured,
			CapturedSurface: models.AuthSurfacePublicPage,
		}
		return out, nil
	}

	vars, _ := s.services.DB.GetVariablesMap(input.ID, "")
	if res := models.ValidateProjectAuthConfig(cfg, vars); !res.Valid {
		return nil, huma.Error422UnprocessableEntity("invalid auth_config: " + strings.Join(res.Errors, "; "))
	}

	captureCtx, cancel := context.WithTimeout(ctx, time.Duration(cfg.EffectiveTimeoutSeconds()+15)*time.Second)
	defer cancel()

	// Use the configured default browser (local/cloud/headless), not a forced
	// "headless" that requires remote_cdp_url — see CapturePageDataWithAuth.
	session, err := s.services.Browserbase.CreateSessionWithType(captureCtx, "")
	if err != nil {
		return nil, err
	}
	defer s.services.Browserbase.StopSession(session.ID)
	if err := s.services.Browserbase.ConnectToSession(captureCtx, session); err != nil {
		return nil, err
	}

	out.Body.AuthResult = s.services.Browserbase.ApplyAuth(captureCtx, session, cfg, vars)

	if input.Body.IncludeScreenshot {
		var shot []byte
		if err := chromedp.Run(session.ChromeCtx, chromedp.CaptureScreenshot(&shot)); err == nil && len(shot) > 0 {
			out.Body.ScreenshotBase64 = base64.StdEncoding.EncodeToString(shot)
		}
	}
	return out, nil
}
