package drivers

import "github.com/plate-platform/assure-api/models"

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
