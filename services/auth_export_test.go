package services

import (
	"strings"
	"testing"

	"github.com/plate-platform/assure-api/models"
)

func TestPlaywrightAuthFixture(t *testing.T) {
	cfg := &models.ProjectAuthConfig{
		Type: models.AuthTypeLoginSteps,
		LoginSteps: []models.AuthStep{
			{Action: models.AuthActionNavigate, Value: "https://127.0.0.1:5001/"},
			{Action: models.AuthActionFill, Selector: "input[name='email']", ValueSource: models.AuthValueSourceProjectVariable, ValueKey: "LOGIN_USER"},
			{Action: models.AuthActionFill, Selector: "input[type='password']", ValueSource: models.AuthValueSourceProjectVariable, ValueKey: "LOGIN_PASSWORD"},
			{Action: models.AuthActionClick, Selector: "button[type='submit']"},
		},
		PostLoginURLPattern: "/stocks/dashboard",
	}
	e := NewExporterService()
	setup, config := e.PlaywrightAuthFixture(cfg)

	checks := map[string]bool{
		"storageState save":      strings.Contains(setup, "storageState({ path: authFile })"),
		"goto from navigate":     strings.Contains(setup, "page.goto('https://127.0.0.1:5001/')"),
		"user from env":          strings.Contains(setup, "process.env['LOGIN_USER']"),
		"password from env":      strings.Contains(setup, "process.env['LOGIN_PASSWORD']"),
		"submit click":           strings.Contains(setup, ").click();") && strings.Contains(setup, "submit"),
		"success url wait":       strings.Contains(setup, "waitForURL(new RegExp('/stocks/dashboard'))"),
		"required env header":    strings.Contains(setup, "LOGIN_PASSWORD, LOGIN_USER"),
		"config setup dep":       strings.Contains(config, "dependencies: ['setup']"),
		"config storageState":    strings.Contains(config, "storageState: authFile"),
		"config setup testMatch": strings.Contains(config, "auth\\.setup\\.ts"),
	}
	for name, ok := range checks {
		if !ok {
			t.Errorf("fixture missing %q\n--- auth.setup.ts ---\n%s\n--- config ---\n%s", name, setup, config)
		}
	}

	// SECURITY: no credential literals may appear in the export, only env keys.
	for _, leak := range []string{"rc123@gmail.com", "Test@1234"} {
		if strings.Contains(setup, leak) {
			t.Errorf("credential literal %q leaked into auth.setup.ts", leak)
		}
	}

	// No auth fixture for a non-login-gated project, and nil-safe.
	if s, c := e.PlaywrightAuthFixture(&models.ProjectAuthConfig{Type: models.AuthTypeNone}); s != "" || c != "" {
		t.Errorf("expected empty fixture for non-login-gated project")
	}
	if s, _ := e.PlaywrightAuthFixture(nil); s != "" {
		t.Errorf("expected empty fixture for nil config")
	}
}
