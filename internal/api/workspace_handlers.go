package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/plate-platform/assure-api/internal/models"
)

// ── Tree ─────────────────────────────────────────────────────────────────────

// FileNode represents a single entry in the workspace file tree.
type FileNode struct {
	Type     string      `json:"type"`               // "file" | "directory"
	Name     string      `json:"name"`
	Path     string      `json:"path"`               // relative path from workspace root
	Size     int64       `json:"size,omitempty"`     // bytes (files only)
	Language string      `json:"language,omitempty"` // Monaco language hint (files only)
	Children []*FileNode `json:"children,omitempty"` // directories only
}

type GetWorkspaceTreeInput struct {
	ProjectID string `path:"projectId"`
}

type GetWorkspaceTreeOutput struct {
	Body struct {
		Tree      *FileNode        `json:"tree"`
		Workspace *models.Workspace `json:"workspace"`
	}
}

var excludedDirs = map[string]bool{
	"node_modules": true,
	".git":         true,
	"dist":         true,
	"build":        true,
	".next":        true,
	".nuxt":        true,
	"coverage":     true,
	".nyc_output":  true,
	"__pycache__":  true,
	".pytest_cache": true,
}

func (s *Server) GetWorkspaceTree(ctx context.Context, input *GetWorkspaceTreeInput) (*GetWorkspaceTreeOutput, error) {
	if s.services.DB == nil {
		return nil, fmt.Errorf("database not configured")
	}

	ws, err := s.services.DB.GetWorkspaceByProjectID(input.ProjectID)
	if err != nil {
		// Lookup error (e.g. table not yet created) — degrade gracefully so the
		// UI shows "no workspace" rather than a generic error state.
		fmt.Printf("[workspace] GetWorkspaceTree lookup error (project=%s): %v\n", input.ProjectID, err)
		return &GetWorkspaceTreeOutput{}, nil
	}

	workDir := filepath.Join(s.workspaceRoot, input.ProjectID)

	// No DB record — check if workspace directory exists on disk anyway.
	// This covers the case where the workspaces table has not been created yet
	// but the directory was persisted during import.
	if ws == nil {
		if _, statErr := os.Stat(workDir); os.IsNotExist(statErr) {
			// Truly no workspace — return empty 200 so UI shows helpful message.
			return &GetWorkspaceTreeOutput{}, nil
		}
		// Directory exists: synthesise a minimal workspace record.
		ws = &models.Workspace{
			ProjectID: input.ProjectID,
			Status:    "ready",
			WorkDir:   workDir,
		}
	} else {
		if _, statErr := os.Stat(workDir); os.IsNotExist(statErr) {
			_ = s.services.DB.MarkWorkspaceStale(input.ProjectID)
			ws.Status = "stale"
		}
		ws.WorkDir = workDir
	}

	out := &GetWorkspaceTreeOutput{}
	out.Body.Workspace = ws

	// Stale workspace: dir is gone, can't walk tree — return metadata only.
	if ws.Status == "stale" {
		return out, nil
	}

	root, err := buildFileTree(workDir, workDir)
	if err != nil {
		return nil, fmt.Errorf("failed to build file tree: %w", err)
	}
	out.Body.Tree = root
	return out, nil
}

func buildFileTree(root, dir string) (*FileNode, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}

	relPath, _ := filepath.Rel(root, dir)
	if relPath == "." {
		relPath = ""
	}

	node := &FileNode{
		Type: "directory",
		Name: info.Name(),
		Path: relPath,
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return node, nil
	}

	for _, entry := range entries {
		name := entry.Name()
		// Skip hidden files/dirs except .env* files
		if strings.HasPrefix(name, ".") && !strings.HasPrefix(name, ".env") {
			continue
		}
		if entry.IsDir() && excludedDirs[name] {
			continue
		}

		childPath := filepath.Join(dir, name)
		childRel, _ := filepath.Rel(root, childPath)

		if entry.IsDir() {
			child, err := buildFileTree(root, childPath)
			if err == nil {
				node.Children = append(node.Children, child)
			}
		} else {
			fi, _ := entry.Info()
			size := int64(0)
			if fi != nil {
				size = fi.Size()
			}
			node.Children = append(node.Children, &FileNode{
				Type:     "file",
				Name:     name,
				Path:     childRel,
				Size:     size,
				Language: extToLanguage(filepath.Ext(name)),
			})
		}
	}

	return node, nil
}

// ── File Read ─────────────────────────────────────────────────────────────────

const (
	maxFilePreviewBytes = 1 * 1024 * 1024 // 1 MB — truncate above this
	maxFileSizeBytes    = 5 * 1024 * 1024 // 5 MB — refuse above this
	binaryCheckBytes    = 8 * 1024        // 8 KB — check for null bytes
)

type ReadWorkspaceFileInput struct {
	ProjectID string `path:"projectId"`
	Body      struct {
		Path string `json:"path" required:"true"`
	}
}

type ReadWorkspaceFileOutput struct {
	Body struct {
		Path      string `json:"path"`
		Content   string `json:"content"`
		Language  string `json:"language"`
		Truncated bool   `json:"truncated"`
		Size      int64  `json:"size"`
	}
}

func (s *Server) ReadWorkspaceFile(ctx context.Context, input *ReadWorkspaceFileInput) (*ReadWorkspaceFileOutput, error) {
	_, workDir, err := s.resolveWorkspace(input.ProjectID)
	if err != nil {
		return nil, err
	}

	absPath, err := safeJoin(workDir, input.Body.Path)
	if err != nil {
		return nil, fmt.Errorf("invalid path: %w", err)
	}

	fi, err := os.Stat(absPath)
	if err != nil {
		return nil, fmt.Errorf("file not found: %s", input.Body.Path)
	}

	if fi.Size() > maxFileSizeBytes {
		return nil, fmt.Errorf("file too large to preview (%d bytes)", fi.Size())
	}

	data, err := os.ReadFile(absPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read file: %w", err)
	}

	// Binary detection: check for null bytes in first 8 KB
	checkLen := len(data)
	if checkLen > binaryCheckBytes {
		checkLen = binaryCheckBytes
	}
	for _, b := range data[:checkLen] {
		if b == 0 {
			return nil, fmt.Errorf("binary file — no preview available")
		}
	}

	if !utf8.Valid(data) {
		return nil, fmt.Errorf("file is not valid UTF-8 — no preview available")
	}

	content := string(data)
	truncated := false
	if len(data) > maxFilePreviewBytes {
		content = string(data[:maxFilePreviewBytes])
		truncated = true
	}

	out := &ReadWorkspaceFileOutput{}
	out.Body.Path = input.Body.Path
	out.Body.Content = content
	out.Body.Language = extToLanguage(filepath.Ext(input.Body.Path))
	out.Body.Truncated = truncated
	out.Body.Size = fi.Size()
	return out, nil
}

// ── File Write ────────────────────────────────────────────────────────────────

type WriteWorkspaceFileInput struct {
	ProjectID string `path:"projectId"`
	Body      struct {
		Path    string `json:"path"    required:"true"`
		Content string `json:"content" required:"true"`
	}
}

type WriteWorkspaceFileOutput struct {
	Body struct {
		Path    string    `json:"path"`
		Size    int64     `json:"size"`
		SavedAt time.Time `json:"saved_at"`
	}
}

func (s *Server) WriteWorkspaceFile(ctx context.Context, input *WriteWorkspaceFileInput) (*WriteWorkspaceFileOutput, error) {
	ws, workDir, err := s.resolveWorkspace(input.ProjectID)
	if err != nil {
		return nil, err
	}

	if ws.Status == "stale" {
		return nil, fmt.Errorf("workspace is stale — re-import the project before editing")
	}

	absPath, err := safeJoin(workDir, input.Body.Path)
	if err != nil {
		return nil, fmt.Errorf("invalid path: %w", err)
	}

	if err := os.MkdirAll(filepath.Dir(absPath), 0755); err != nil {
		return nil, fmt.Errorf("failed to create directory: %w", err)
	}

	if err := os.WriteFile(absPath, []byte(input.Body.Content), 0644); err != nil {
		return nil, fmt.Errorf("failed to write file: %w", err)
	}

	if s.services.DB != nil {
		_ = s.services.DB.SetWorkspaceDirty(input.ProjectID, true)
	}

	fi, _ := os.Stat(absPath)
	size := int64(len(input.Body.Content))
	if fi != nil {
		size = fi.Size()
	}

	now := time.Now().UTC()
	fmt.Printf("[workspace] write: project=%s path=%s size=%d at=%s\n",
		input.ProjectID, input.Body.Path, size, now.Format(time.RFC3339))

	out := &WriteWorkspaceFileOutput{}
	out.Body.Path = input.Body.Path
	out.Body.Size = size
	out.Body.SavedAt = now
	return out, nil
}

// ── Get Workspace Metadata ────────────────────────────────────────────────────

type GetWorkspaceInput struct {
	ProjectID string `path:"projectId"`
}

type GetWorkspaceOutput struct {
	Body *models.Workspace
}

func (s *Server) GetWorkspace(ctx context.Context, input *GetWorkspaceInput) (*GetWorkspaceOutput, error) {
	ws, workDir, err := s.resolveWorkspace(input.ProjectID)
	if err != nil {
		return nil, err
	}
	ws.WorkDir = workDir
	return &GetWorkspaceOutput{Body: ws}, nil
}

// ── Internal helpers ──────────────────────────────────────────────────────────

func (s *Server) resolveWorkspace(projectID string) (*models.Workspace, string, error) {
	if s.services.DB == nil {
		return nil, "", fmt.Errorf("database not configured")
	}

	ws, err := s.services.DB.GetWorkspaceByProjectID(projectID)
	if err != nil {
		// DB error (e.g. table missing) — fall through to filesystem check below.
		ws = nil
	}

	workDir := filepath.Join(s.workspaceRoot, projectID)

	if ws == nil {
		// No DB record: check if directory was persisted on disk anyway.
		if _, statErr := os.Stat(workDir); os.IsNotExist(statErr) {
			return nil, "", fmt.Errorf("no workspace found for project %s — import from GitHub first", projectID)
		}
		ws = &models.Workspace{
			ProjectID: projectID,
			Status:    "ready",
			WorkDir:   workDir,
		}
		return ws, workDir, nil
	}

	if _, err := os.Stat(workDir); os.IsNotExist(err) {
		_ = s.services.DB.MarkWorkspaceStale(projectID)
		ws.Status = "stale"
	}

	ws.WorkDir = workDir
	return ws, workDir, nil
}

// safeJoin joins base + rel and verifies the result stays inside base.
func safeJoin(base, rel string) (string, error) {
	if filepath.IsAbs(rel) {
		return "", fmt.Errorf("absolute paths not allowed")
	}
	abs := filepath.Clean(filepath.Join(base, rel))
	cleanBase := filepath.Clean(base)
	if abs != cleanBase && !strings.HasPrefix(abs, cleanBase+string(os.PathSeparator)) {
		return "", fmt.Errorf("path traversal detected")
	}
	return abs, nil
}

// extToLanguage maps a file extension to a Monaco editor language ID.
func extToLanguage(ext string) string {
	m := map[string]string{
		".ts": "typescript", ".tsx": "typescript",
		".js": "javascript", ".jsx": "javascript", ".mjs": "javascript", ".cjs": "javascript",
		".json": "json", ".jsonc": "json",
		".md": "markdown", ".mdx": "markdown",
		".yaml": "yaml", ".yml": "yaml",
		".go": "go",
		".py": "python",
		".sh": "shell", ".bash": "shell", ".zsh": "shell",
		".html": "html", ".htm": "html",
		".css": "css", ".scss": "scss", ".sass": "scss", ".less": "less",
		".sql": "sql",
		".xml": "xml",
		".toml": "ini",
		".env": "ini",
	}
	lang, ok := m[strings.ToLower(ext)]
	if !ok {
		return "plaintext"
	}
	return lang
}

// gitOutput runs a git subcommand inside dir and returns trimmed stdout.
// Returns an empty string on any error (best-effort).
func gitOutput(dir string, args ...string) string {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// copyDir recursively copies src into dst (used when os.Rename crosses devices).
func copyDir(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode())
		}
		return copyFile(path, target, info.Mode())
	})
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return err
	}

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	defer out.Close()

	_, err = io.Copy(out, in)
	return err
}

// FileNode uses standard JSON marshalling; this alias prevents infinite recursion.
func (n *FileNode) MarshalJSON() ([]byte, error) {
	type Alias FileNode
	return json.Marshal((*Alias)(n))
}
