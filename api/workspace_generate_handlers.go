package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/plate-platform/assure-api/drivers"
	"github.com/plate-platform/assure-api/internal/generator"
	"github.com/plate-platform/assure-api/models"
)

// ── Shared response shape ─────────────────────────────────────────────────────

// WorkspaceView is the single source of truth for the Repo View. It bundles
// the workspaces row, the *current* generator identity (so the frontend
// doesn't hardcode constants), the is_stale verdict, and capability flags
// computed server-side from origin/status/dirty_state.
type WorkspaceView struct {
	Workspace        *models.Workspace `json:"workspace"`
	CurrentGenerator GeneratorIdentity `json:"current_generator"`
	IsStale          bool              `json:"is_stale"`
	CanGenerate      bool              `json:"can_generate"`
	CanRegenerate    bool              `json:"can_regenerate"`
	CanDetach        bool              `json:"can_detach"`
	CanWrite         bool              `json:"can_write"`
}

type GeneratorIdentity struct {
	GeneratorID string `json:"generator_id"`
	Framework   string `json:"framework"`
	Language    string `json:"language"`
}

// currentGenerator returns the identity the frontend should compare against
// when deciding stale state.
func currentGenerator() GeneratorIdentity {
	return GeneratorIdentity{
		GeneratorID: generator.CurrentGeneratorID,
		Framework:   generator.CurrentFramework,
		Language:    generator.CurrentLanguage,
	}
}

// buildWorkspaceView assembles the full response from the workspace row, the
// project's native updated_at high-water mark, and whether the project has a
// non-empty Base URL (gates first-time generate).
func buildWorkspaceView(ws *models.Workspace, nativeMax time.Time, hasBaseURL bool) WorkspaceView {
	cur := currentGenerator()
	v := WorkspaceView{
		Workspace:        ws,
		CurrentGenerator: cur,
	}

	if ws == nil {
		// Native project with no workspace row yet. Generation gated by
		// the project having a Base URL.
		v.CanGenerate = hasBaseURL
		return v
	}

	switch ws.Origin {
	case models.WorkspaceOriginImported:
		// Imported workspaces: read+write as today, no generator surface.
		v.CanWrite = true
	case models.WorkspaceOriginGenerated:
		v.CanRegenerate = ws.Status != models.WorkspaceStatusGenerating
		v.CanDetach = ws.Status != models.WorkspaceStatusGenerating
		// Generated workspaces are read-only until detach.
		v.CanWrite = false
		// Stale when native rows are newer than the workspace, or the
		// generator identity has drifted.
		if ws.LastGeneratedAt != nil && !nativeMax.IsZero() && nativeMax.After(*ws.LastGeneratedAt) {
			v.IsStale = true
		}
		if ws.GeneratorID != "" && ws.GeneratorID != cur.GeneratorID {
			v.IsStale = true
		}
		if ws.Framework != "" && ws.Framework != cur.Framework {
			v.IsStale = true
		}
		if ws.Language != "" && ws.Language != cur.Language {
			v.IsStale = true
		}
	case models.WorkspaceOriginDetached:
		v.CanWrite = true
		// Detached workspaces never report stale — the user owns the code.
	default:
		// Unknown origin (rare — synthesised fallback rows during legacy
		// transition). Treat conservatively as imported.
		v.CanWrite = true
	}
	return v
}

// ── GET /workspace ────────────────────────────────────────────────────────────

type GetWorkspaceInput struct {
	ProjectID string `path:"projectId"`
}

type GetWorkspaceOutput struct {
	Body WorkspaceView
}

func (s *Server) GetWorkspace(ctx context.Context, input *GetWorkspaceInput) (*GetWorkspaceOutput, error) {
	if s.services.DB == nil {
		return nil, huma.Error500InternalServerError("database not configured")
	}
	project, err := s.services.DB.GetTestProject(input.ProjectID)
	if err != nil {
		return nil, huma.Error500InternalServerError(err.Error())
	}
	if project == nil {
		return nil, huma.Error404NotFound("project not found")
	}
	ws, err := s.services.DB.GetWorkspaceByProjectID(input.ProjectID)
	if err != nil {
		return nil, huma.Error500InternalServerError(err.Error())
	}
	if ws != nil {
		ws.WorkDir = filepath.Join(s.workspaceRoot, input.ProjectID)
	}

	var nativeMax time.Time
	if ws != nil && ws.Origin == models.WorkspaceOriginGenerated {
		nativeMax, err = s.services.DB.GetProjectNativeUpdatedAt(input.ProjectID)
		if err != nil {
			// Non-fatal: log and proceed with zero (never stale).
			log.Printf("workspace: native updated_at lookup failed for %s: %v", input.ProjectID, err)
		}
	}

	view := buildWorkspaceView(ws, nativeMax, project.BaseURL != "")
	return &GetWorkspaceOutput{Body: view}, nil
}

// ── POST /workspace/generate ──────────────────────────────────────────────────

type GenerateWorkspaceInput struct {
	ProjectID string `path:"projectId"`
	Body      struct {
		Framework string `json:"framework,omitempty"`
		Language  string `json:"language,omitempty"`
		Force     bool   `json:"force,omitempty"`
	}
}

type GenerateWorkspaceOutput struct {
	Body WorkspaceView
}

func (s *Server) GenerateWorkspace(ctx context.Context, input *GenerateWorkspaceInput) (*GenerateWorkspaceOutput, error) {
	return s.runGenerate(ctx, input.ProjectID, generator.Options{
		Framework:  input.Body.Framework,
		Language:   input.Body.Language,
		Force:      input.Body.Force,
		Regenerate: false,
	})
}

// ── POST /workspace/regenerate ────────────────────────────────────────────────

type RegenerateWorkspaceInput struct {
	ProjectID string `path:"projectId"`
	Body      struct {
		Force bool `json:"force,omitempty"`
	}
}

func (s *Server) RegenerateWorkspace(ctx context.Context, input *RegenerateWorkspaceInput) (*GenerateWorkspaceOutput, error) {
	// Regenerate semantics: only allowed for origin=generated; the underlying
	// claim SQL already enforces this.
	return s.runGenerate(ctx, input.ProjectID, generator.Options{
		Framework:  generator.CurrentFramework,
		Language:   generator.CurrentLanguage,
		Force:      input.Body.Force,
		Regenerate: true,
	})
}

// runGenerate is shared by Generate and Regenerate. It maps the structured
// generator errors to precise HTTP status codes.
func (s *Server) runGenerate(ctx context.Context, projectID string, opts generator.Options) (*GenerateWorkspaceOutput, error) {
	if s.services.DB == nil {
		return nil, huma.Error500InternalServerError("database not configured")
	}
	svc := &generator.Service{
		Storage:       s.services.DB,
		WorkspaceRoot: s.workspaceRoot,
		Log:           log.Default(),
	}
	if _, err := svc.Generate(ctx, projectID, opts); err != nil {
		return nil, mapGenerateError(err)
	}
	// Return the fresh view so the frontend can swap state without a second round trip.
	return wrapView(s.viewForProject(ctx, projectID))
}

// ── POST /workspace/detach ────────────────────────────────────────────────────

type DetachWorkspaceInput struct {
	ProjectID string `path:"projectId"`
}

func (s *Server) DetachWorkspace(ctx context.Context, input *DetachWorkspaceInput) (*GenerateWorkspaceOutput, error) {
	if s.services.DB == nil {
		return nil, huma.Error500InternalServerError("database not configured")
	}
	_, err := s.services.DB.DetachWorkspace(input.ProjectID)
	if err != nil {
		switch {
		case errors.Is(err, drivers.ErrWorkspaceNotFound):
			return nil, huma.Error404NotFound("No workspace to detach.")
		case errors.Is(err, drivers.ErrWorkspaceCannotDetach):
			return nil, huma.Error409Conflict("Cannot detach an imported workspace.")
		default:
			return nil, huma.Error500InternalServerError(err.Error())
		}
	}
	return wrapView(s.viewForProject(ctx, input.ProjectID))
}

// ── Helpers ───────────────────────────────────────────────────────────────────

func wrapView(v WorkspaceView, err error) (*GenerateWorkspaceOutput, error) {
	if err != nil {
		return nil, err
	}
	return &GenerateWorkspaceOutput{Body: v}, nil
}

// viewForProject mirrors GetWorkspace's body construction without the route
// scaffolding. Used to return a fresh state from generate/regenerate/detach.
func (s *Server) viewForProject(_ context.Context, projectID string) (WorkspaceView, error) {
	project, err := s.services.DB.GetTestProject(projectID)
	if err != nil {
		return WorkspaceView{}, huma.Error500InternalServerError(err.Error())
	}
	if project == nil {
		return WorkspaceView{}, huma.Error404NotFound("project not found")
	}
	ws, err := s.services.DB.GetWorkspaceByProjectID(projectID)
	if err != nil {
		return WorkspaceView{}, huma.Error500InternalServerError(err.Error())
	}
	if ws != nil {
		ws.WorkDir = filepath.Join(s.workspaceRoot, projectID)
	}
	var nativeMax time.Time
	if ws != nil && ws.Origin == models.WorkspaceOriginGenerated {
		nativeMax, _ = s.services.DB.GetProjectNativeUpdatedAt(projectID)
	}
	return buildWorkspaceView(ws, nativeMax, project.BaseURL != ""), nil
}

// mapGenerateError turns generator/storage errors into Huma error types so the
// API surface returns precise status codes.
func mapGenerateError(err error) error {
	var pe *generator.PreflightError
	if errors.As(err, &pe) {
		switch pe.Code {
		case "project_not_found":
			return huma.Error404NotFound(pe.Message)
		case "imported_workspace":
			return huma.Error409Conflict(pe.Message)
		default:
			return huma.Error400BadRequest(pe.Message)
		}
	}
	var ce *drivers.ErrWorkspaceClaimRefused
	if errors.As(err, &ce) {
		return huma.Error409Conflict(ce.Message)
	}
	return huma.Error500InternalServerError(fmt.Sprintf("generate: %v", err))
}
