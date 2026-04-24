package tooling

import (
	"os"
	"path/filepath"
)

// CacheRoot returns the shared tool cache root directory (~/.plate/tools).
func CacheRoot() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".plate", "tools")
}

// ToolDir returns the directory where a specific tool version is cached.
func ToolDir(name, version string) string {
	return filepath.Join(CacheRoot(), name, version)
}

// ToolExists reports whether a tool version has already been cached.
func ToolExists(name, version string) bool {
	_, err := os.Stat(ToolDir(name, version))
	return err == nil
}
