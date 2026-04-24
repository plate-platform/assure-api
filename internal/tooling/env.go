package tooling

import "strings"

// BuildEnv returns the final subprocess env slice (base + resolved tool vars).
// Populates r.EnvKeys as a side effect — records env var names only (no values).
func BuildEnv(base []string, r *ResolutionManifest) []string {
	env := make([]string, len(base), len(base)+4)
	copy(env, base)

	var added []string

	if r.RuntimeTool != nil && r.RuntimeTool.Path != "" {
		switch r.RuntimeTool.Source {
		case "system_path", "cache":
			if !containsKey(base, "CHROMEDRIVER_PATH") {
				env = append(env, "CHROMEDRIVER_PATH="+r.RuntimeTool.Path)
				added = append(added, "CHROMEDRIVER_PATH")
			}
		}
	}

	// Record tooling-relevant keys that were already in base
	var baseKeys []string
	for _, kv := range base {
		if k := keyOf(kv); k == "ASSURE_BROWSER_MODE" {
			baseKeys = append(baseKeys, k)
		}
	}

	r.EnvKeys = append(baseKeys, added...)
	return env
}

func keyOf(kv string) string {
	if i := strings.IndexByte(kv, '='); i >= 0 {
		return kv[:i]
	}
	return kv
}

func containsKey(env []string, key string) bool {
	prefix := key + "="
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			return true
		}
	}
	return false
}
