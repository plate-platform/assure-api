// Package security provides best-effort helpers to keep target-app secrets out
// of AI payloads, logs, traces, and responses. These are conservative and
// intentionally narrow — they reduce accidental leakage, they do not guarantee
// completeness, and they must not mangle the structural DOM the AI analyzes.
package security

import (
	"regexp"
	"strings"
)

var (
	// password <input ... value="..."> in either attribute order.
	pwInputTypeFirst = regexp.MustCompile(`(?i)(<input\b[^>]*\btype\s*=\s*["']password["'][^>]*\bvalue\s*=\s*["'])[^"']*(["'])`)
	pwInputValueFirst = regexp.MustCompile(`(?i)(<input\b[^>]*\bvalue\s*=\s*["'])[^"']*(["'][^>]*\btype\s*=\s*["']password["'])`)

	// "access_token": "…" / api_key=… style literals in inline scripts/bootstrap blobs.
	tokenLiteral = regexp.MustCompile(`(?i)("?(?:access_token|refresh_token|id_token|session_token|api[_-]?key|client_secret|authorization)"?\s*[:=]\s*["'])[^"']+(["'])`)

	// Authorization: Bearer <token> headers rendered into the page.
	bearerToken = regexp.MustCompile(`(?i)(bearer\s+)[A-Za-z0-9._\-]{8,}`)
)

const redacted = "[REDACTED]"

// SanitizeCapturedHTMLForAI masks obvious secret material in captured HTML
// before it is sent to an AI provider. Best-effort; preserves DOM structure.
func SanitizeCapturedHTMLForAI(html string) string {
	if html == "" {
		return html
	}
	html = pwInputTypeFirst.ReplaceAllString(html, `${1}`+redacted+`${2}`)
	html = pwInputValueFirst.ReplaceAllString(html, `${1}`+redacted+`${2}`)
	html = tokenLiteral.ReplaceAllString(html, `${1}`+redacted+`${2}`)
	html = bearerToken.ReplaceAllString(html, `${1}`+redacted)
	return html
}

// RedactSecrets replaces every non-empty secret value in s with [REDACTED].
// Call before logging, returning warnings/errors, or persisting any string that
// may have passed through resolved credential values.
func RedactSecrets(s string, secrets map[string]string) string {
	if s == "" || len(secrets) == 0 {
		return s
	}
	for _, v := range secrets {
		if len(v) < 3 {
			continue // too short to redact safely without corrupting unrelated text
		}
		s = strings.ReplaceAll(s, v, redacted)
	}
	return s
}
