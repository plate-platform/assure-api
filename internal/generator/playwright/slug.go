package playwright

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
	"unicode"
)

// Slug-length budget: base ≤ 73 chars + "-XXXXXX" suffix → ≤ 80 chars final,
// before the ".spec.ts" extension is appended on disk.
const (
	maxBaseSlugLen      = 73
	maxFinalSlugLen     = 80
	collisionSuffixLen  = 6
	collisionHashSource = "assure-collision"
)

// reservedNames are Windows-reserved device names. MVP runs on macOS/Linux but
// users may export the workspace, so the slug avoids them defensively.
var reservedNames = map[string]struct{}{
	"con": {}, "nul": {}, "prn": {}, "aux": {},
	"com1": {}, "com2": {}, "com3": {}, "com4": {}, "com5": {},
	"com6": {}, "com7": {}, "com8": {}, "com9": {},
	"lpt1": {}, "lpt2": {}, "lpt3": {}, "lpt4": {}, "lpt5": {},
	"lpt6": {}, "lpt7": {}, "lpt8": {}, "lpt9": {},
}

var dashCollapse = regexp.MustCompile(`[-_\s]+`)

// Slug sanitises a human name into a deterministic on-disk slug. See the MVP
// plan's slug-sanitization rules for the full spec; the rule summary:
//   1. ASCII-lowercase fold; drop non-ASCII.
//   2. Strip path separators and reserved characters (/ \ : * ? " < > | .).
//   3. Collapse whitespace/underscore runs to a single dash.
//   4. Trim leading/trailing dashes.
//   5. Empty → "untitled-<6-char id-hash>".
//   6. Windows-reserved name → "t-<name>".
//   7. Truncate to 73 chars (collision suffix reserves the remaining 7).
func Slug(name, fallbackID string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r + ('a' - 'A'))
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-' || r == '_' || unicode.IsSpace(r):
			b.WriteRune('-')
		case r == '/' || r == '\\' || r == ':' || r == '*' || r == '?' ||
			r == '"' || r == '<' || r == '>' || r == '|' || r == '.':
			// drop entirely — collapses "../../x" attempts to "x".
		default:
			// drop non-ASCII letters/digits, punctuation, symbols.
		}
	}

	s := dashCollapse.ReplaceAllString(b.String(), "-")
	s = strings.Trim(s, "-")

	if s == "" {
		s = "untitled-" + shortHash(fallbackID)
	}
	if _, reserved := reservedNames[s]; reserved {
		s = "t-" + s
	}
	if len(s) > maxBaseSlugLen {
		s = strings.TrimRight(s[:maxBaseSlugLen], "-")
	}
	if s == "" {
		s = "untitled-" + shortHash(fallbackID)
	}
	return s
}

// AppendCollisionSuffix returns base + "-" + 6-char deterministic hash of id.
// Used when multiple TestCases (or TestSuites) in the same parent produce the
// same Slug; the generator suffixes ALL colliding siblings so naming stays
// stable across runs.
func AppendCollisionSuffix(base, id string) string {
	out := base + "-" + shortHash(id)
	if len(out) > maxFinalSlugLen {
		out = out[:maxFinalSlugLen]
	}
	return out
}

func shortHash(id string) string {
	if id == "" {
		id = "anonymous"
	}
	sum := sha256.Sum256([]byte(collisionHashSource + ":" + id))
	return hex.EncodeToString(sum[:])[:collisionSuffixLen]
}
