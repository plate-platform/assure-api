package models

import "testing"

func loginStep(action, selector, value, src, key string) AuthStep {
	return AuthStep{Action: action, Selector: selector, Value: value, ValueSource: src, ValueKey: key}
}

func validLoginSteps() []AuthStep {
	return []AuthStep{
		{Action: AuthActionNavigate, Value: "https://app.example.com/login"},
		{Action: AuthActionFill, Selector: "#email", ValueSource: AuthValueSourceProjectVariable, ValueKey: "LOGIN_USER"},
		{Action: AuthActionFill, Selector: "#password", ValueSource: AuthValueSourceProjectVariable, ValueKey: "LOGIN_PASS"},
		{Action: AuthActionClick, Selector: "button[type=submit]"},
		{Action: AuthActionWaitForSelector, Selector: "[data-testid=dashboard]"},
	}
}

func TestValidate_OK_WithVars(t *testing.T) {
	cfg := &ProjectAuthConfig{Type: AuthTypeLoginSteps, SuccessSelector: "#dash", LoginSteps: validLoginSteps()}
	vars := map[string]string{"LOGIN_USER": "alice", "LOGIN_PASS": "secret"}
	res := ValidateProjectAuthConfig(cfg, vars)
	if !res.Valid {
		t.Fatalf("expected valid, got errors: %v", res.Errors)
	}
	if len(res.Warnings) != 0 {
		t.Fatalf("expected no warnings, got: %v", res.Warnings)
	}
}

func TestValidate_NilCfgAndNone(t *testing.T) {
	if !ValidateProjectAuthConfig(nil, nil).Valid {
		t.Fatal("nil cfg should be valid")
	}
	if !ValidateProjectAuthConfig(&ProjectAuthConfig{Type: AuthTypeNone}, nil).Valid {
		t.Fatal("type=none should be valid")
	}
}

func TestValidate_UnsupportedType(t *testing.T) {
	res := ValidateProjectAuthConfig(&ProjectAuthConfig{Type: "oauth"}, nil)
	if res.Valid {
		t.Fatal("unsupported type should be invalid")
	}
}

func TestValidate_CreateTimeWarnsOnUnverifiedVars(t *testing.T) {
	cfg := &ProjectAuthConfig{Type: AuthTypeLoginSteps, SuccessSelector: "#dash", LoginSteps: validLoginSteps()}
	res := ValidateProjectAuthConfig(cfg, nil) // nil vars = create time
	if !res.Valid {
		t.Fatalf("create-time should still be valid, got: %v", res.Errors)
	}
	if len(res.Warnings) == 0 {
		t.Fatal("expected an unverified-variables warning at create time")
	}
}

func TestValidate_MissingVariableIsError(t *testing.T) {
	cfg := &ProjectAuthConfig{Type: AuthTypeLoginSteps, SuccessSelector: "#dash", LoginSteps: validLoginSteps()}
	vars := map[string]string{"LOGIN_USER": "alice"} // LOGIN_PASS missing
	res := ValidateProjectAuthConfig(cfg, vars)
	if res.Valid {
		t.Fatal("missing variable should be an error when vars provided")
	}
}

func TestValidate_FillLiteralRejected(t *testing.T) {
	cfg := &ProjectAuthConfig{Type: AuthTypeLoginSteps, SuccessSelector: "#d", LoginSteps: []AuthStep{
		{Action: AuthActionFill, Selector: "#password", Value: "PlainTextPassword123"},
	}}
	res := ValidateProjectAuthConfig(cfg, map[string]string{})
	if res.Valid {
		t.Fatal("fill with literal value must be rejected")
	}
}

func TestValidate_DisallowedAction(t *testing.T) {
	cfg := &ProjectAuthConfig{Type: AuthTypeLoginSteps, SuccessSelector: "#d", LoginSteps: []AuthStep{
		{Action: "evaluate_js", Value: "localStorage.clear()"},
	}}
	res := ValidateProjectAuthConfig(cfg, map[string]string{})
	if res.Valid {
		t.Fatal("evaluate_js must be rejected")
	}
}

func TestValidate_PressKeyAllowlist(t *testing.T) {
	bad := &ProjectAuthConfig{Type: AuthTypeLoginSteps, SuccessSelector: "#d", LoginSteps: []AuthStep{
		{Action: AuthActionPress, Selector: "#p", Value: "secrettext"},
	}}
	if ValidateProjectAuthConfig(bad, map[string]string{}).Valid {
		t.Fatal("press with non-allowlisted key must be rejected")
	}
	ok := &ProjectAuthConfig{Type: AuthTypeLoginSteps, SuccessSelector: "#d", LoginSteps: []AuthStep{
		{Action: AuthActionPress, Selector: "#p", Value: "Enter"},
	}}
	if !ValidateProjectAuthConfig(ok, map[string]string{}).Valid {
		t.Fatalf("press Enter should be valid: %v", ValidateProjectAuthConfig(ok, map[string]string{}).Errors)
	}
}

func TestValidate_TimeoutBounds(t *testing.T) {
	mk := func(s int) *ProjectAuthConfig {
		return &ProjectAuthConfig{Type: AuthTypeLoginSteps, SuccessSelector: "#d", AuthTimeoutSeconds: s, LoginSteps: validLoginSteps()}
	}
	vars := map[string]string{"LOGIN_USER": "a", "LOGIN_PASS": "b"}
	if ValidateProjectAuthConfig(mk(3), vars).Valid {
		t.Fatal("timeout 3 should be rejected")
	}
	if ValidateProjectAuthConfig(mk(200), vars).Valid {
		t.Fatal("timeout 200 should be rejected")
	}
	if !ValidateProjectAuthConfig(mk(0), vars).Valid {
		t.Fatal("timeout 0 (default) should be valid")
	}
	if !ValidateProjectAuthConfig(mk(60), vars).Valid {
		t.Fatal("timeout 60 should be valid")
	}
}

func TestValidate_BadRegex(t *testing.T) {
	cfg := &ProjectAuthConfig{Type: AuthTypeLoginSteps, PostLoginURLPattern: "([", LoginSteps: validLoginSteps()}
	vars := map[string]string{"LOGIN_USER": "a", "LOGIN_PASS": "b"}
	if ValidateProjectAuthConfig(cfg, vars).Valid {
		t.Fatal("invalid regex should be rejected")
	}
}

func TestValidate_WarnWhenNoSuccessSignal(t *testing.T) {
	cfg := &ProjectAuthConfig{Type: AuthTypeLoginSteps, LoginSteps: validLoginSteps()}
	vars := map[string]string{"LOGIN_USER": "a", "LOGIN_PASS": "b"}
	res := ValidateProjectAuthConfig(cfg, vars)
	if !res.Valid {
		t.Fatalf("should be valid: %v", res.Errors)
	}
	if len(res.Warnings) == 0 {
		t.Fatal("expected warning about missing success signal")
	}
}

func TestToTestStep_ResolvesAndMapsVerbs(t *testing.T) {
	vars := map[string]string{"LOGIN_USER": "alice", "LOGIN_PASS": "s3cr3t"}

	nav, err := AuthStep{Action: AuthActionNavigate, Value: "/login"}.ToTestStep(vars)
	if err != nil || nav.Type != StepNavigate || nav.URL != "/login" {
		t.Fatalf("navigate conversion wrong: %+v err=%v", nav, err)
	}

	fill, err := AuthStep{Action: AuthActionFill, Selector: "#p", ValueSource: AuthValueSourceProjectVariable, ValueKey: "LOGIN_PASS"}.ToTestStep(vars)
	if err != nil || fill.Type != StepFill || fill.Value != "s3cr3t" {
		t.Fatalf("fill conversion should resolve secret: %+v err=%v", fill, err)
	}

	press, err := AuthStep{Action: AuthActionPress, Selector: "#p", Value: "Enter"}.ToTestStep(vars)
	if err != nil || press.Type != StepPressKey || press.Value != "Enter" {
		t.Fatalf("press conversion wrong: %+v err=%v", press, err)
	}

	wait, err := AuthStep{Action: AuthActionWaitForSelector, Selector: "#d"}.ToTestStep(vars)
	if err != nil || wait.Type != StepWaitForVisible {
		t.Fatalf("wait conversion wrong: %+v err=%v", wait, err)
	}

	// env alias resolves identically
	envFill, err := loginStep(AuthActionFill, "#u", "", AuthValueSourceEnv, "LOGIN_USER").ToTestStep(vars)
	if err != nil || envFill.Value != "alice" {
		t.Fatalf("env alias should resolve: %+v err=%v", envFill, err)
	}
}

func TestToTestStep_MissingVarErrors(t *testing.T) {
	_, err := AuthStep{Action: AuthActionFill, Selector: "#p", ValueSource: AuthValueSourceProjectVariable, ValueKey: "NOPE"}.ToTestStep(map[string]string{})
	if err == nil {
		t.Fatal("expected error for missing variable")
	}
}
