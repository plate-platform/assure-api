package importer

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// ─── Stage 2: Dependency Resolver ──────────────────────────────
//
// Goal: Build the import graph across files so that helpers,
// fixtures, and shared utilities referenced by spec files are
// included in the AST cache.
//
// Input:  FileIndex (spec files with content loaded)
// Output: DependencyGraph (edges + newly discovered files)

var importRe = regexp.MustCompile(`(?m)import\s+(?:{[^}]*}|[^;'"]+)\s+from\s+['"]([^'"]+)['"]`)

// ResolveDependencies scans spec file content for relative imports and
// resolves them to files in the repository.
func ResolveDependencies(index *FileIndex, repoDir string) (*DependencyGraph, []string) {
	var warnings []string
	graph := &DependencyGraph{
		Edges:         make(map[string][]string),
		ResolvedFiles: make(map[string]*DiscoveredFile),
	}

	// Build a set of files already known (so we don't re-discover them)
	known := make(map[string]bool)
	for _, f := range index.AllFiles() {
		known[f.RelPath] = true
	}

	// Process spec files
	for _, spec := range index.SpecFiles {
		resolveDeps(spec, repoDir, graph, known, &warnings, 0)
	}

	return graph, warnings
}

// resolveDeps recursively resolves imports for a file up to a max depth.
func resolveDeps(file DiscoveredFile, repoDir string, graph *DependencyGraph, known map[string]bool, warnings *[]string, depth int) {
	if depth > 5 {
		return // avoid deep recursion
	}

	matches := importRe.FindAllStringSubmatch(file.Content, -1)
	for _, m := range matches {
		importPath := m[1]

		// Skip package imports (not relative paths)
		if !strings.HasPrefix(importPath, ".") {
			continue
		}

		// Resolve the import relative to the importing file's directory
		importerDir := filepath.Dir(filepath.Join(repoDir, file.RelPath))
		resolved := resolveImportPath(importerDir, importPath, repoDir)
		if resolved == "" {
			continue
		}

		relPath, _ := filepath.Rel(repoDir, resolved)

		// Record the edge
		graph.Edges[file.RelPath] = appendUniqueStr(graph.Edges[file.RelPath], relPath)

		// If already known, skip
		if known[relPath] {
			continue
		}
		known[relPath] = true

		// Load the newly discovered dependency
		content, err := os.ReadFile(resolved)
		if err != nil {
			*warnings = append(*warnings, "dependency not readable: "+relPath)
			continue
		}

		dep := &DiscoveredFile{
			Path:     resolved,
			RelPath:  relPath,
			Content:  string(content),
			Category: categoriseFile(relPath),
		}
		graph.ResolvedFiles[relPath] = dep

		// Recurse into the dependency
		resolveDeps(*dep, repoDir, graph, known, warnings, depth+1)
	}
}

// resolveImportPath tries to resolve a relative import to an actual file,
// trying common TypeScript/JavaScript extensions and index files.
func resolveImportPath(fromDir, importPath, repoDir string) string {
	base := filepath.Join(fromDir, importPath)
	extensions := []string{".ts", ".js", ".mjs", "/index.ts", "/index.js"}

	// Try exact path first (already has extension)
	if _, err := os.Stat(base); err == nil {
		return base
	}

	// Try with extensions
	for _, ext := range extensions {
		candidate := base + ext
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return ""
}

func appendUniqueStr(slice []string, s string) []string {
	for _, existing := range slice {
		if existing == s {
			return slice
		}
	}
	return append(slice, s)
}
