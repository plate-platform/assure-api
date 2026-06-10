package security

import (
	"strings"
	"testing"
)

func TestSanitize_PasswordInputs(t *testing.T) {
	in := `<input type="password" value="hunter2" name="pw">`
	got := SanitizeCapturedHTMLForAI(in)
	if strings.Contains(got, "hunter2") {
		t.Fatalf("password value leaked: %s", got)
	}
	if !strings.Contains(got, "[REDACTED]") {
		t.Fatalf("expected redaction marker: %s", got)
	}

	// value-before-type ordering
	in2 := `<input value="s3cr3t" type='password'/>`
	if strings.Contains(SanitizeCapturedHTMLForAI(in2), "s3cr3t") {
		t.Fatalf("password value leaked (value-first): %s", SanitizeCapturedHTMLForAI(in2))
	}
}

func TestSanitize_TokenLiterals(t *testing.T) {
	in := `<script>var cfg={"access_token":"abc.def.ghi","user":"alice"};</script>`
	got := SanitizeCapturedHTMLForAI(in)
	if strings.Contains(got, "abc.def.ghi") {
		t.Fatalf("access_token leaked: %s", got)
	}
	if !strings.Contains(got, "alice") {
		t.Fatalf("over-redacted non-secret content: %s", got)
	}
}

func TestSanitize_Bearer(t *testing.T) {
	got := SanitizeCapturedHTMLForAI(`Authorization: Bearer eyJhbGciOiJI.payload.sig`)
	if strings.Contains(got, "eyJhbGciOiJI.payload.sig") {
		t.Fatalf("bearer token leaked: %s", got)
	}
}

func TestSanitize_PreservesStructure(t *testing.T) {
	in := `<div class="login"><input type="text" name="email" value="alice@example.com"></div>`
	got := SanitizeCapturedHTMLForAI(in)
	// non-password input values are kept — needed for analysis
	if !strings.Contains(got, "alice@example.com") {
		t.Fatalf("non-secret input value should be preserved: %s", got)
	}
	if !strings.Contains(got, `class="login"`) {
		t.Fatalf("DOM structure mangled: %s", got)
	}
}

func TestRedactSecrets(t *testing.T) {
	got := RedactSecrets("logged in as alice with pw hunter2 ok", map[string]string{"u": "alice", "p": "hunter2"})
	if strings.Contains(got, "alice") || strings.Contains(got, "hunter2") {
		t.Fatalf("secret leaked: %s", got)
	}
	// too-short secrets are skipped to avoid corrupting unrelated text
	if RedactSecrets("a b c", map[string]string{"x": "a"}) != "a b c" {
		t.Fatal("short secret should be skipped")
	}
}
