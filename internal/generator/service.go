package generator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/plate-platform/assure-api/drivers"
	"github.com/plate-platform/assure-api/internal/generator/playwright"
	"github.com/plate-platform/assure-api/models"
)

// Storage is the subset of drivers.Storage the generator needs. Defining it
// here lets tests inject a fake without pulling the whole interface.
//
// NOTE: ListTestSuites does NOT populate each suite's TestCases slice (it only
// computes TestCount/ImportStatus), so the generator loads cases per suite via
// ListTestCases — never read suite.TestCases here.
type Storage interface {
	GetTestProject(id string) (*models.TestProject, error)
	ListTestSuites(projectID string) ([]models.TestSuite, error)
	ListTestCases(suiteID string) ([]models.TestCase, error)
	GetWorkspaceByProjectID(projectID string) (*models.Workspace, error)
	ClaimWorkspaceForGeneration(projectID string, force bool) (*models.Workspace, error)
	FinalizeGeneratedWorkspace(projectID string, p drivers.FinalizeWorkspaceParams) (*models.Workspace, error)
	MarkWorkspaceGenerationFailed(projectID, errMsg string) error
	UpdateTestCaseSource(testCaseID, sourceFile string, sourceLine int) error
}

// Logger is a tiny logging surface. Pass log.Default() or a no-op in tests.
type Logger interface {
	Printf(format string, args ...any)
}

type noopLogger struct{}

func (noopLogger) Printf(string, ...any) {}

// Service is the top-level generator: validation → claim → disk work →
// finalize. It is safe to construct once per process and call concurrently
// — concurrency between projects is fine; concurrency on the SAME project is
// rejected at the claim step because workspaces.project_id is UNIQUE.
type Service struct {
	Storage       Storage
	WorkspaceRoot string // e.g. ~/.plate/workspaces
	Log           Logger
}

// ensureLog guarantees s.Log is non-nil.
func (s *Service) log() Logger {
	if s.Log == nil {
		return noopLogger{}
	}
	return s.Log
}

// PreflightError carries a structured 4xx-ish reason from pre-claim validation
// so the API layer can map to a precise status code.
type PreflightError struct {
	Code    string // e.g. "no_base_url", "invalid_framework", "invalid_step", "project_not_found", "imported_workspace"
	Message string
}

func (e *PreflightError) Error() string { return e.Message }

// Generate runs the two-transaction flow described in the MVP plan. Callers
// pass a request-scoped context for cancellation; the disk work respects it.
func (s *Service) Generate(ctx context.Context, projectID string, opts Options) (*Result, error) {
	if s.Storage == nil {
		return nil, errors.New("generator: storage is nil")
	}
	if s.WorkspaceRoot == "" {
		return nil, errors.New("generator: workspace root is empty")
	}

	// 1. Pre-claim validation (no DB write — return 400-ish on failure).
	project, suites, preflightErr := s.preflight(projectID, opts)
	if preflightErr != nil {
		return nil, preflightErr
	}

	// 2. Tx 1 — claim.
	if _, err := s.Storage.ClaimWorkspaceForGeneration(projectID, opts.Force); err != nil {
		return nil, err
	}

	// 3. Disk work + Tx 2 finalize. Any post-claim failure marks the row
	// as errored so the next attempt can retry.
	result, err := s.runDiskWorkAndFinalize(ctx, projectID, project, suites)
	if err != nil {
		if markErr := s.Storage.MarkWorkspaceGenerationFailed(projectID, err.Error()); markErr != nil {
			s.log().Printf("generator: mark-failed on %s also errored: %v", projectID, markErr)
		}
		return nil, err
	}
	return result, nil
}

// preflight runs all the cheap, fail-fast checks before we touch any DB row.
// Returns project + suites for the caller, or a PreflightError that maps
// cleanly to a 4xx response.
func (s *Service) preflight(projectID string, opts Options) (*models.TestProject, []models.TestSuite, error) {
	if opts.Framework != "" && opts.Framework != CurrentFramework {
		return nil, nil, &PreflightError{
			Code:    "invalid_framework",
			Message: fmt.Sprintf("framework %q is not supported in MVP; only %q is available", opts.Framework, CurrentFramework),
		}
	}
	if opts.Language != "" && opts.Language != CurrentLanguage {
		return nil, nil, &PreflightError{
			Code:    "invalid_language",
			Message: fmt.Sprintf("language %q is not supported in MVP; only %q is available", opts.Language, CurrentLanguage),
		}
	}

	project, err := s.Storage.GetTestProject(projectID)
	if err != nil {
		return nil, nil, fmt.Errorf("load project: %w", err)
	}
	if project == nil {
		return nil, nil, &PreflightError{Code: "project_not_found", Message: "Project not found."}
	}
	if strings.TrimSpace(project.BaseURL) == "" {
		return nil, nil, &PreflightError{
			Code: "no_base_url",
			Message: "Cannot generate workspace because this project has no Base URL. " +
				"Generated Playwright tests use relative URLs such as /login. " +
				"Set a Base URL in project settings, then try again.",
		}
	}

	// Reject native generate against an imported workspace early — Tx 1 would
	// catch this too, but giving the user a 400 before claiming avoids
	// leaving the row in any transient state.
	if existing, _ := s.Storage.GetWorkspaceByProjectID(projectID); existing != nil &&
		existing.Origin == models.WorkspaceOriginImported {
		return nil, nil, &PreflightError{
			Code:    "imported_workspace",
			Message: "This project has an imported workspace; cannot generate.",
		}
	}

	suites, err := s.Storage.ListTestSuites(projectID)
	if err != nil {
		return nil, nil, fmt.Errorf("load suites: %w", err)
	}
	// ListTestSuites doesn't nest test cases, so load them per suite into the
	// TestCases field. Both validation below and the renderer downstream read
	// suite.TestCases, so this must happen before either.
	for i := range suites {
		cases, err := s.Storage.ListTestCases(suites[i].ID)
		if err != nil {
			return nil, nil, fmt.Errorf("load cases for suite %q: %w", suites[i].Name, err)
		}
		suites[i].TestCases = cases
	}
	for i := range suites {
		for j := range suites[i].TestCases {
			for k := range suites[i].TestCases[j].Steps {
				if err := models.ValidateStep(&suites[i].TestCases[j].Steps[k]); err != nil {
					return nil, nil, &PreflightError{
						Code: "invalid_step",
						Message: fmt.Sprintf("suite %q test %q step %d: %s",
							suites[i].Name, suites[i].TestCases[j].Name, k+1, err.Error()),
					}
				}
			}
		}
	}
	return project, suites, nil
}

// runDiskWorkAndFinalize performs the post-claim work: render → temp dir →
// checksum → atomic swap → finalize transaction → SourceFile/Line stamping.
// Returns nil + error if anything fails so the caller can mark the row.
func (s *Service) runDiskWorkAndFinalize(
	ctx context.Context,
	projectID string,
	project *models.TestProject,
	suites []models.TestSuite,
) (*Result, error) {
	// Render in-memory.
	playProject := playwright.Project{BaseURL: project.BaseURL}
	for _, suite := range suites {
		ps := playwright.Suite{
			ID:    suite.ID,
			Name:  suite.Name,
			Cases: suite.TestCases,
		}
		if suite.CreatedAt != nil {
			ps.CreatedAt = suite.CreatedAt.UTC().Format(time.RFC3339Nano)
		}
		playProject.Suites = append(playProject.Suites, ps)
	}
	files, err := playwright.Render(playProject)
	if err != nil {
		return nil, fmt.Errorf("render workspace: %w", err)
	}

	// Compute checksum BEFORE writing — the input order is already sorted
	// by Render so this matches the eventual on-disk layout.
	checksum := computeChecksum(files)

	// Write to a per-project temp dir, then atomic-rename into place. Mirror
	// the import flow's move pattern (handlers.go around the GitHub import).
	dest := filepath.Join(s.WorkspaceRoot, projectID)
	tmp := filepath.Join(s.WorkspaceRoot, ".tmp", fmt.Sprintf("%s-%d", projectID, time.Now().UnixNano()))
	bak := filepath.Join(s.WorkspaceRoot, ".bak", fmt.Sprintf("%s-%d", projectID, time.Now().UnixNano()))

	if err := writeTree(ctx, tmp, files); err != nil {
		_ = os.RemoveAll(tmp)
		return nil, fmt.Errorf("write tree: %w", err)
	}
	if err := atomicSwap(dest, tmp, bak); err != nil {
		_ = os.RemoveAll(tmp)
		return nil, fmt.Errorf("atomic swap: %w", err)
	}
	// Backup is now async-deletable; do it after finalize so we still have
	// a rollback target if Tx 2 errors. We'll RemoveAll(bak) at the end.

	previousChecksum := ""
	if existing, _ := s.Storage.GetWorkspaceByProjectID(projectID); existing != nil {
		previousChecksum = existing.WorkspaceChecksum
	}

	// 4. Tx 2 — finalize.
	now := time.Now().UTC()
	if _, err := s.Storage.FinalizeGeneratedWorkspace(projectID, drivers.FinalizeWorkspaceParams{
		Origin:            models.WorkspaceOriginGenerated,
		Framework:         CurrentFramework,
		Language:          CurrentLanguage,
		GeneratorID:       CurrentGeneratorID,
		GeneratorConfig:   map[string]interface{}{},
		WorkspaceChecksum: checksum,
		LastGeneratedAt:   now,
	}); err != nil {
		// Disk is updated but DB isn't — restore the backup so the two stay
		// consistent. Best-effort; log on failure.
		if restoreErr := atomicSwap(dest, bak, ""); restoreErr != nil {
			s.log().Printf("generator: backup restore failed for %s: %v", projectID, restoreErr)
		}
		return nil, fmt.Errorf("finalize: %w", err)
	}

	// 5. Stamp source pointers on test cases. Best-effort: a failure here
	// doesn't unwind generation, but it does get logged.
	stampSourceLocations(s.Storage, s.log(), suites, files)

	// 6. Backup cleanup. Failure is non-fatal.
	if bak != "" {
		if err := os.RemoveAll(bak); err != nil {
			s.log().Printf("generator: backup cleanup failed for %s: %v", projectID, err)
		}
	}

	filesWritten := make([]string, 0, len(files))
	for _, f := range files {
		filesWritten = append(filesWritten, f.Path)
	}
	return &Result{
		WorkspacePath:     dest,
		WorkspaceChecksum: checksum,
		FilesWritten:      filesWritten,
		LastGeneratedAt:   now,
		PreviousChecksum:  previousChecksum,
	}, nil
}

// computeChecksum is the canonical workspace checksum: sha256 over the sorted
// "<path>\x00<sha256-of-content>\n" lines. Deterministic given identical input.
func computeChecksum(files []playwright.File) string {
	sorted := make([]playwright.File, len(files))
	copy(sorted, files)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Path < sorted[j].Path })

	h := sha256.New()
	for _, f := range sorted {
		ch := sha256.Sum256(f.Content)
		h.Write([]byte(f.Path))
		h.Write([]byte{0})
		h.Write([]byte(hex.EncodeToString(ch[:])))
		h.Write([]byte{'\n'})
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// writeTree writes every file to dest, creating parent directories as needed.
// File mode is 0o644; directories are 0o755.
func writeTree(ctx context.Context, dest string, files []playwright.File) error {
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		full := filepath.Join(dest, filepath.FromSlash(f.Path))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		if err := writeFileAtomic(full, f.Content); err != nil {
			return err
		}
	}
	return nil
}

// writeFileAtomic writes via a sibling temp file + rename so concurrent
// readers never see a partial file.
func writeFileAtomic(path string, content []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".tmp-")
	if err != nil {
		return err
	}
	defer func() {
		_ = os.Remove(tmp.Name())
	}()
	if _, err := tmp.Write(content); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// atomicSwap moves tmp into dest. If dest exists, it is first renamed to bak
// (when bak != "") so the caller can roll back. On a swap-only call where the
// caller doesn't want a backup, pass bak="" — dest is simply replaced.
func atomicSwap(dest, tmp, bak string) error {
	if _, err := os.Stat(dest); err == nil {
		if bak != "" {
			if err := os.MkdirAll(filepath.Dir(bak), 0o755); err != nil {
				return err
			}
			if err := os.Rename(dest, bak); err != nil {
				return err
			}
		} else {
			// Caller wants a hard replace with no backup.
			if err := os.RemoveAll(dest); err != nil {
				return err
			}
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	if err := os.Rename(tmp, dest); err != nil {
		// Rollback: restore from bak so dest isn't left empty.
		if bak != "" {
			_ = os.Rename(bak, dest)
		}
		return err
	}
	return nil
}

// stampSourceLocations writes TestCase.SourceFile / SourceLine for every
// generated spec. Best-effort: per-row errors are logged but do not unwind
// the generation (the generator already committed the workspace).
func stampSourceLocations(storage Storage, log Logger, suites []models.TestSuite, files []playwright.File) {
	// Build a map from test_case_id → file path by searching each spec file
	// for the "// assure-test-case-id: <uuid>" header.
	idToPath := map[string]string{}
	for _, f := range files {
		if !strings.HasSuffix(f.Path, ".spec.ts") {
			continue
		}
		id := extractAssureTCID(f.Content)
		if id != "" {
			idToPath[id] = f.Path
		}
	}
	for _, suite := range suites {
		for _, tc := range suite.TestCases {
			path, ok := idToPath[tc.ID]
			if !ok {
				continue
			}
			line := findTestCallLine(findFile(files, path))
			if err := storage.UpdateTestCaseSource(tc.ID, path, line); err != nil {
				log.Printf("generator: stamp source on test_case %s: %v", tc.ID, err)
			}
		}
	}
}

func findFile(files []playwright.File, path string) []byte {
	for _, f := range files {
		if f.Path == path {
			return f.Content
		}
	}
	return nil
}

// extractAssureTCID pulls the UUID off the "// assure-test-case-id: <id>"
// header comment emitted by the renderer. Returns "" if absent.
func extractAssureTCID(content []byte) string {
	const prefix = "// assure-test-case-id: "
	idx := strings.Index(string(content), prefix)
	if idx == -1 {
		return ""
	}
	rest := string(content[idx+len(prefix):])
	if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
		rest = rest[:nl]
	}
	return strings.TrimSpace(rest)
}

// findTestCallLine returns the 1-based line number of the first "test(" call
// in a spec, or 1 if not found.
func findTestCallLine(content []byte) int {
	line := 1
	for i, r := range string(content) {
		if r == '\n' {
			line++
			continue
		}
		if i+5 <= len(content) && string(content[i:i+5]) == "test(" {
			return line
		}
	}
	return 1
}

