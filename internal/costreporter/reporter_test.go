package costreporter

import (
	"testing"
)

func TestCanonicalProviderName(t *testing.T) {
	cases := []struct {
		in    string
		want  CanonicalProvider
		ok    bool
	}{
		// Canonical names
		{"anthropic", ProviderAnthropic, true},
		{"openai", ProviderOpenAI, true},
		{"google", ProviderGoogle, true},
		// Case-insensitive
		{"ANTHROPIC", ProviderAnthropic, true},
		{"OpenAI", ProviderOpenAI, true},
		// The GEMINI trap: env-var-style name → google
		{"gemini", ProviderGoogle, true},
		{"GEMINI", ProviderGoogle, true},
		// Trim whitespace
		{"  anthropic  ", ProviderAnthropic, true},
		// Dropped — ollama is excluded from v1 (plan §5.5)
		{"ollama", "", false},
		// Dropped — unknown
		{"cohere", "", false},
		{"", "", false},
	}
	for _, c := range cases {
		got, ok := CanonicalProviderName(c.in)
		if got != c.want || ok != c.ok {
			t.Errorf("CanonicalProviderName(%q) = (%q, %v), want (%q, %v)", c.in, got, ok, c.want, c.ok)
		}
	}
}
