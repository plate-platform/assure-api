package playwright

import "testing"

func TestSlug(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		input      string
		fallbackID string
		want       string
	}{
		{"simple", "Login Page", "", "login-page"},
		{"underscores", "user_signup_flow", "", "user-signup-flow"},
		{"trim_dashes", "  Hello   World  ", "", "hello-world"},
		{"strip_dots", "v1.2.3 release", "", "v123-release"},
		{"path_traversal", "../../etc/passwd", "", "etcpasswd"},
		{"empty_fallback", "", "abc-123", "untitled-a2c4af"},
		{"only_separators", "   ___   ", "abc-123", "untitled-a2c4af"},
		{"non_ascii", "Café tests", "", "caf-tests"},
		{"reserved_con", "CON", "", "t-con"},
		{"reserved_lpt1", "LPT1", "", "t-lpt1"},
		{"long_truncated", "this-is-a-very-long-name-that-should-be-truncated-because-it-exceeds-the-maximum-allowed-length-of-73-characters-and-beyond", "", "this-is-a-very-long-name-that-should-be-truncated-because-it-exceeds-the"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := Slug(tc.input, tc.fallbackID)
			if got != tc.want {
				t.Errorf("Slug(%q, %q) = %q; want %q", tc.input, tc.fallbackID, got, tc.want)
			}
			if len(got) > maxBaseSlugLen {
				t.Errorf("slug %q exceeds base length cap %d", got, maxBaseSlugLen)
			}
		})
	}
}

func TestSlugDeterministic(t *testing.T) {
	t.Parallel()
	const id = "test-case-uuid-fixture"
	a := Slug("Anonymous Test", "")
	b := Slug("Anonymous Test", "")
	if a != b {
		t.Errorf("non-deterministic slug: %q vs %q", a, b)
	}
	c := Slug("", id)
	d := Slug("", id)
	if c != d {
		t.Errorf("non-deterministic empty-fallback slug: %q vs %q", c, d)
	}
}

func TestAppendCollisionSuffix(t *testing.T) {
	t.Parallel()
	base := "login"
	a := AppendCollisionSuffix(base, "id-aaa")
	b := AppendCollisionSuffix(base, "id-bbb")
	if a == b {
		t.Errorf("collision suffixes should differ for different ids: a=%q b=%q", a, b)
	}
	if len(a) > maxFinalSlugLen || len(b) > maxFinalSlugLen {
		t.Errorf("collision suffix exceeded max final length: %q %q (cap=%d)", a, b, maxFinalSlugLen)
	}
	// Determinism: same id ⇒ same suffix.
	if AppendCollisionSuffix(base, "id-aaa") != a {
		t.Errorf("collision suffix non-deterministic for id-aaa")
	}
}

func TestSlugLengthCapWithCollisionSuffix(t *testing.T) {
	t.Parallel()
	// A 73-char base + "-XXXXXX" must stay within 80 chars.
	veryLong := "abcdefghijklmnopqrstuvwxyz-0123456789-abcdefghijklmnopqrstuvwxyz-abcdefghijklmnopqrstuvwxyz"
	base := Slug(veryLong, "")
	if len(base) > maxBaseSlugLen {
		t.Fatalf("base slug %q over cap (len=%d, cap=%d)", base, len(base), maxBaseSlugLen)
	}
	final := AppendCollisionSuffix(base, "any-id")
	if len(final) > maxFinalSlugLen {
		t.Fatalf("final slug %q over cap (len=%d, cap=%d)", final, len(final), maxFinalSlugLen)
	}
}
