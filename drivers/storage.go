package drivers

import (
	"errors"
	"time"

	"github.com/plate-platform/assure-api/models"
)

// FinalizeWorkspaceParams carries the metadata recorded on the workspaces row
// at the end of a successful generation run (Tx 2 of the two-transaction flow
// in internal/generator/service.go).
type FinalizeWorkspaceParams struct {
	Origin            string                 // typically models.WorkspaceOriginGenerated
	Framework         string                 // e.g. "playwright"
	Language          string                 // e.g. "typescript"
	GeneratorID       string                 // e.g. "playwright_ts_v1"
	GeneratorConfig   map[string]interface{} // generator-specific knobs (serialised as JSONB)
	WorkspaceChecksum string                 // SHA-256 over sorted (path, sha256(content)) pairs
	LastGeneratedAt   time.Time
}

// ClaimRefusalReason is the reason ClaimWorkspaceForGeneration declined to
// flip a row into status='generating'. The matching error surfaces this so
// the API layer can map to a precise 4xx + message.
type ClaimRefusalReason int

const (
	ClaimRefusalUnknown ClaimRefusalReason = iota
	ClaimRefusalAlreadyGenerating
	ClaimRefusalImported
	ClaimRefusalDetached
	ClaimRefusalDirty
)

// ErrWorkspaceClaimRefused is returned by ClaimWorkspaceForGeneration when the
// existing workspace row is ineligible for a new generation claim. Current
// carries the row as observed at the refusal point so the handler can echo it
// back in the 4xx response.
type ErrWorkspaceClaimRefused struct {
	Reason  ClaimRefusalReason
	Message string
	Current *models.Workspace
}

func (e *ErrWorkspaceClaimRefused) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

// ErrWorkspaceCannotDetach is returned by DetachWorkspace when the row is
// origin='imported' (only generated/detached workspaces can be detached).
var ErrWorkspaceCannotDetach = errors.New("workspace has origin='imported'; only generated workspaces can be detached")

// ErrWorkspaceNotFound is returned by Detach and Finalize when the row is
// absent — callers should map this to 404.
var ErrWorkspaceNotFound = errors.New("workspace not found for project")

// Storage is the persistence boundary for the assure service.
//
// It enumerates every domain operation today handled by the Supabase client so
// callers can talk to any backing store. The existing *database.SupabaseClient
// satisfies this interface implicitly; Plan 03 Phase 2c will add a Postgres
// implementation so OSS users don't need a Supabase account.
//
// Grouped by domain for readability — the interface itself is flat.
type Storage interface {
	// --- Projects ---
	ListTestProjects() ([]models.TestProject, error)
	GetTestProject(id string) (*models.TestProject, error)
	CreateTestProject(project *models.TestProject) error
	UpdateTestProject(id string, project *models.TestProject) error
	DeleteTestProject(id string) error
	CountSuitesByProject() (map[string]int, error)
	CountRunStatusesByProject() (passed map[string]int, failed map[string]int, err error)

	// --- Suites ---
	ListTestSuites(projectID string) ([]models.TestSuite, error)
	GetTestSuite(id string) (*models.TestSuite, error)
	CreateTestSuite(suite *models.TestSuite) error
	UpdateTestSuite(id string, suite *models.TestSuite) error
	DeleteTestSuite(id string) error

	// --- Test cases ---
	ListTestCases(suiteID string) ([]models.TestCase, error)
	GetTestCase(id string) (*models.TestCase, error)
	CreateTestCase(tc *models.TestCase) error
	UpdateTestCase(id string, tc *models.TestCase) error
	DeleteTestCase(id string) error

	// --- Scenarios ---
	ListTestScenarios(projectID string) ([]models.TestScenario, error)
	GetTestScenario(id string) (*models.TestScenario, error)
	CreateTestScenario(scenario *models.TestScenario) error
	UpdateTestScenario(id string, scenario *models.TestScenario) error
	DeleteTestScenario(id string) error

	// --- Test runs ---
	ListTestRuns(suiteIDOrScenarioID string, page, limit int) ([]models.TestRun, error)
	ListAllTestRuns(page, limit int) ([]models.TestRun, error)
	ListTestRunsByProject(projectID string, page, limit int) ([]models.TestRun, error)
	GetTestRun(id string) (*models.TestRun, error)
	CreateTestRun(run *models.TestRun) error
	UpdateTestRun(id string, run *models.TestRun) error
	MarkRunningTestRunsAsCancelled() (int, error)
	DeleteProjectTestRuns(projectID string) error
	DeleteOrphanTestRuns() (int64, error)

	// --- RAG sources (enterprise-only feature in practice) ---
	ListRAGSources(projectID string) ([]models.RAGSource, error)
	GetRAGSource(id string) (*models.RAGSource, error)
	CreateRAGSource(source *models.RAGSource) error
	DeleteRAGSource(id string) error

	// --- Cost metrics ---
	GetCostMetrics(startDate, endDate string, projectID string) (map[string]interface{}, error)

	// --- Agent suggestions (Playwright agent bridge) ---
	CreateAgentSuggestion(s *models.AgentSuggestion) error
	ListAgentSuggestions(projectID string) ([]models.AgentSuggestion, error)
	ResolveAgentSuggestion(id string, status models.AgentSuggestionStatus, acceptedBy string) error

	// --- Workspaces (per-project git clone metadata) ---
	UpsertWorkspace(w *models.Workspace) error
	GetWorkspaceByProjectID(projectID string) (*models.Workspace, error)
	DeleteWorkspaceByProjectID(projectID string) error
	MarkWorkspaceStale(projectID string) error
	SetWorkspaceDirty(projectID string, dirty bool) error

	// --- Workspace generation (native projects only) ---
	//
	// ClaimWorkspaceForGeneration atomically transitions an existing
	// (or absent) generated workspace into status='generating'. Returns
	// ErrWorkspaceClaimRefused with the current row when the existing state
	// is ineligible (already generating, imported, detached, dirty without
	// force, etc.).
	ClaimWorkspaceForGeneration(projectID string, force bool) (*models.Workspace, error)

	// FinalizeGeneratedWorkspace records the successful end of a generation
	// run: flips status to 'ready', stamps generator metadata, and clears
	// last_error + dirty_state. Must be called from outside the disk-work
	// scope.
	FinalizeGeneratedWorkspace(projectID string, p FinalizeWorkspaceParams) (*models.Workspace, error)

	// MarkWorkspaceGenerationFailed records a post-claim failure: sets
	// status='error' and stores the message in last_error. Pre-claim
	// validation failures must NOT call this — they return 400 and leave
	// the row untouched.
	MarkWorkspaceGenerationFailed(projectID, errMsg string) error

	// DetachWorkspace flips origin from generated to detached. Idempotent:
	// already-detached rows return the current row unchanged; imported
	// rows return ErrWorkspaceCannotDetach.
	DetachWorkspace(projectID string) (*models.Workspace, error)

	// UpdateTestCaseSource records the generated workspace path + line for
	// a test case, enabling Repo View ↔ Native View navigation later.
	UpdateTestCaseSource(testCaseID, sourceFile string, sourceLine int) error

	// GetProjectNativeUpdatedAt returns the latest updated_at across the
	// project itself and its suites + test cases. Used by GET /workspace to
	// compute is_stale: stale when this exceeds workspace.last_generated_at.
	// Returns the zero time when the project has no rows yet.
	GetProjectNativeUpdatedAt(projectID string) (time.Time, error)

	// --- Environments & variables ---
	ListEnvironments(projectID string) ([]models.Environment, error)
	CreateEnvironment(env *models.Environment) error
	DeleteEnvironment(id string) error
	ListVariables(projectID string, environmentID string) ([]models.Variable, error)
	CreateVariable(v *models.Variable) error
	UpdateVariable(id string, v *models.Variable) error
	DeleteVariable(id string) error
	UpsertVariable(v *models.Variable) error
	GetVariablesMap(projectID string, environmentID string) (map[string]string, error)
}
