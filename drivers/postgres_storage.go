package drivers

// Plan 03 Phase 2c — plain-Postgres implementation of the Storage interface.
//
// This replaces the Supabase/PostgREST requirement for OSS deployments. It
// talks to any standard Postgres via pgx (through database/sql) + sqlx. The
// schema is created by the embedded golang-migrate migrations (see
// migrate.go / migrations/).
//
// Faithfulness note: this mirrors the *observable behaviour* of
// database.SupabaseClient (return values, "not found" errors, computed fields
// like suite TestCount/ImportStatus, the scenario TestSteps alias) — not the
// legacy PostgREST schema workarounds.

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jmoiron/sqlx"

	// stdlib registers the "pgx" database/sql driver via init().
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/plate-platform/assure-api/models"
)

// PostgresStorage implements Storage against a plain Postgres database.
type PostgresStorage struct {
	db *sqlx.DB
}

// Compile-time check.
var _ Storage = (*PostgresStorage)(nil)

// NewPostgresStorage opens a connection pool to dsn and verifies it with a
// ping. dsn is a standard Postgres URL:
//
//	postgres://user:pass@host:5432/assure?sslmode=disable
//
// Callers are responsible for running RunMigrations(dsn) — Manager does this
// at startup.
func NewPostgresStorage(dsn string) (*PostgresStorage, error) {
	db, err := sqlx.Connect("pgx", dsn)
	if err != nil {
		return nil, fmt.Errorf("postgres: connect: %w", err)
	}
	db.SetMaxOpenConns(20)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(30 * time.Minute)
	return &PostgresStorage{db: db}, nil
}

// Close releases the connection pool.
func (s *PostgresStorage) Close() error { return s.db.Close() }

// ─── helpers ─────────────────────────────────────────────────────

// nullStr returns nil for an empty string so it lands as SQL NULL.
func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// fromNull converts a sql.NullString back to a plain string.
func fromNull(n sql.NullString) string {
	if n.Valid {
		return n.String
	}
	return ""
}

// jsonbArray marshals v, coercing a nil/null result to an empty JSON array so
// it satisfies NOT NULL DEFAULT '[]' columns.
func jsonbArray(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil || b == nil || string(b) == "null" {
		return []byte("[]")
	}
	return b
}

// jsonbObject is jsonbArray's object counterpart for '{}'-default columns.
func jsonbObject(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil || b == nil || string(b) == "null" {
		return []byte("{}")
	}
	return b
}

// jsonbNullable marshals v for a nullable JSONB column, returning nil (SQL
// NULL) when v is nil or marshals to "null".
func jsonbNullable(v any) any {
	if v == nil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil || string(b) == "null" {
		return nil
	}
	return b
}

// scanJSON unmarshals a JSONB column into dest, tolerating NULL/empty input.
func scanJSON(raw []byte, dest any) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return json.Unmarshal(raw, dest)
}

// isFullUUID reports whether s is a canonical 36-char UUID.
func isFullUUID(s string) bool {
	return len(s) == 36 && strings.Count(s, "-") == 4
}

// setBuilder accumulates "col = $n" fragments for partial UPDATE statements,
// mirroring the "only touch non-empty fields" semantics of the Supabase client.
type setBuilder struct {
	frags []string
	args  []any
}

func (b *setBuilder) set(col string, val any) {
	b.frags = append(b.frags, fmt.Sprintf("%s = $%d", col, len(b.args)+1))
	b.args = append(b.args, val)
}

func (b *setBuilder) setIf(cond bool, col string, val any) {
	if cond {
		b.set(col, val)
	}
}

// build returns the SET clause body plus the args slice, with the WHERE id
// placeholder appended. updated_at is always bumped.
func (b *setBuilder) build(table, idCol string, id string) (string, []any) {
	b.set("updated_at", time.Now().UTC())
	args := append(b.args, id)
	q := fmt.Sprintf("UPDATE %s SET %s WHERE %s = $%d",
		table, strings.Join(b.frags, ", "), idCol, len(args))
	return q, args
}

// ─── column lists ────────────────────────────────────────────────

const projectCols = `id, name, description, base_url, framework, language, status, repository_url, auth_config, created_at, updated_at`

const suiteCols = `id, project_id, name, description, status, created_at, updated_at`

const caseCols = `id, suite_id, name, description, status, priority, tags, test_type, source_file, source_line, generated_code, steps, self_healing_enabled, visual_validation_enabled, robust_click_enabled, feature_toggles, created_at, updated_at`

const scenarioCols = `id, project_id, name, description, status, generated_steps, test_data, self_healing_enabled, visual_validation_enabled, robust_click_enabled, feature_toggles, created_at, updated_at`

const runCols = `id, scenario_id, suite_id, project_id, status, error_message, duration_ms, total_tests, passed_tests, failed_tests, session_replay, execution_mode, environment, session_id, steps_executed, results, token_usage, started_at, completed_at, created_at, updated_at`

const ragCols = `id, project_id, type, name, url, file_path, content, status, error_message, created_at, updated_at`

const suggestionCols = `id, project_id, test_case_id, run_id, step_index, trigger, agent_type, confidence, status, payload, accepted_by, created_at, resolved_at`

const workspaceCols = `id, project_id, repo_url, branch, commit_sha, status, dirty_state, last_synced_at, last_opened_at, origin, framework, language, generator_id, last_generated_at, generator_config, workspace_checksum, last_error, created_at, updated_at`

const environmentCols = `id, project_id, name, is_default, created_at, updated_at`

const variableCols = `id, project_id, environment_id, name, value, var_type, source, required, description, created_at, updated_at`

// scanner is satisfied by both *sql.Row and *sql.Rows.
type scanner interface{ Scan(dest ...any) error }

// ─── scan functions ──────────────────────────────────────────────

func scanProject(sc scanner) (*models.TestProject, error) {
	var p models.TestProject
	var authConfig []byte
	err := sc.Scan(&p.ID, &p.Name, &p.Description, &p.BaseURL, &p.Framework,
		&p.Language, &p.Status, &p.RepositoryURL, &authConfig, &p.CreatedAt, &p.UpdatedAt)
	if err != nil {
		return nil, err
	}
	if len(authConfig) > 0 && string(authConfig) != "null" {
		var cfg models.ProjectAuthConfig
		if err := json.Unmarshal(authConfig, &cfg); err != nil {
			return nil, fmt.Errorf("postgres: decode auth_config: %w", err)
		}
		p.AuthConfig = &cfg
	}
	return &p, nil
}

func scanSuite(sc scanner) (*models.TestSuite, error) {
	var s models.TestSuite
	err := sc.Scan(&s.ID, &s.ProjectID, &s.Name, &s.Description, &s.Status,
		&s.CreatedAt, &s.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &s, nil
}

func scanCase(sc scanner) (*models.TestCase, error) {
	var (
		tc       models.TestCase
		tags     []byte
		steps    []byte
		toggles  []byte
	)
	err := sc.Scan(&tc.ID, &tc.SuiteID, &tc.Name, &tc.Description, &tc.Status,
		&tc.Priority, &tags, &tc.TestType, &tc.SourceFile, &tc.SourceLine,
		&tc.GeneratedCode, &steps, &tc.SelfHealingEnabled, &tc.VisualValidationEnabled,
		&tc.RobustClickEnabled, &toggles, &tc.CreatedAt, &tc.UpdatedAt)
	if err != nil {
		return nil, err
	}
	if err := scanJSON(tags, &tc.Tags); err != nil {
		return nil, fmt.Errorf("postgres: decode test_case.tags: %w", err)
	}
	if err := scanJSON(steps, &tc.Steps); err != nil {
		return nil, fmt.Errorf("postgres: decode test_case.steps: %w", err)
	}
	if len(toggles) > 0 && string(toggles) != "null" {
		var ft models.FeatureToggleConfig
		if err := json.Unmarshal(toggles, &ft); err != nil {
			return nil, fmt.Errorf("postgres: decode test_case.feature_toggles: %w", err)
		}
		tc.FeatureToggles = &ft
	}
	return &tc, nil
}

func scanScenario(sc scanner) (*models.TestScenario, error) {
	var (
		ts       models.TestScenario
		steps    []byte
		testData []byte
		toggles  []byte
	)
	err := sc.Scan(&ts.ID, &ts.ProjectID, &ts.Name, &ts.Description, &ts.Status,
		&steps, &testData, &ts.SelfHealingEnabled, &ts.VisualValidationEnabled,
		&ts.RobustClickEnabled, &toggles, &ts.CreatedAt, &ts.UpdatedAt)
	if err != nil {
		return nil, err
	}
	if err := scanJSON(steps, &ts.GeneratedSteps); err != nil {
		return nil, fmt.Errorf("postgres: decode test_scenario.generated_steps: %w", err)
	}
	if err := scanJSON(testData, &ts.TestData); err != nil {
		return nil, fmt.Errorf("postgres: decode test_scenario.test_data: %w", err)
	}
	if len(toggles) > 0 && string(toggles) != "null" {
		var ft models.FeatureToggleConfig
		if err := json.Unmarshal(toggles, &ft); err != nil {
			return nil, fmt.Errorf("postgres: decode test_scenario.feature_toggles: %w", err)
		}
		ts.FeatureToggles = &ft
	}
	// Mirror the Supabase client's TestSteps alias.
	if len(ts.TestSteps) == 0 && len(ts.GeneratedSteps) > 0 {
		ts.TestSteps = ts.GeneratedSteps
	}
	return &ts, nil
}

func scanRun(sc scanner) (*models.TestRun, error) {
	var (
		r           models.TestRun
		scenarioID  sql.NullString
		suiteID     sql.NullString
		projectID   sql.NullString
		stepsExec   []byte
		results     []byte
		tokenUsage  []byte
	)
	err := sc.Scan(&r.ID, &scenarioID, &suiteID, &projectID, &r.Status,
		&r.ErrorMessage, &r.DurationMs, &r.TotalTests, &r.PassedTests, &r.FailedTests,
		&r.SessionReplay, &r.ExecutionMode, &r.Environment, &r.SessionID,
		&stepsExec, &results, &tokenUsage, &r.StartedAt, &r.CompletedAt,
		&r.CreatedAt, &r.UpdatedAt)
	if err != nil {
		return nil, err
	}
	r.ScenarioID = fromNull(scenarioID)
	r.SuiteID = fromNull(suiteID)
	r.ProjectID = fromNull(projectID)
	if err := scanJSON(stepsExec, &r.StepsExecuted); err != nil {
		return nil, fmt.Errorf("postgres: decode test_run.steps_executed: %w", err)
	}
	if err := scanJSON(results, &r.Results); err != nil {
		return nil, fmt.Errorf("postgres: decode test_run.results: %w", err)
	}
	if len(tokenUsage) > 0 && string(tokenUsage) != "null" {
		var tu models.TokenUsage
		if err := json.Unmarshal(tokenUsage, &tu); err != nil {
			return nil, fmt.Errorf("postgres: decode test_run.token_usage: %w", err)
		}
		r.TokenUsage = &tu
	}
	return &r, nil
}

func scanRAG(sc scanner) (*models.RAGSource, error) {
	var r models.RAGSource
	err := sc.Scan(&r.ID, &r.ProjectID, &r.Type, &r.Name, &r.URL, &r.FilePath,
		&r.Content, &r.Status, &r.ErrorMessage, &r.CreatedAt, &r.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func scanSuggestion(sc scanner) (*models.AgentSuggestion, error) {
	var (
		s          models.AgentSuggestion
		testCaseID sql.NullString
		runID      sql.NullString
		payload    []byte
		status     string
	)
	err := sc.Scan(&s.ID, &s.ProjectID, &testCaseID, &runID, &s.StepIndex,
		&s.Trigger, &s.AgentType, &s.Confidence, &status, &payload, &s.AcceptedBy,
		&s.CreatedAt, &s.ResolvedAt)
	if err != nil {
		return nil, err
	}
	s.TestCaseID = fromNull(testCaseID)
	s.RunID = fromNull(runID)
	s.Status = models.AgentSuggestionStatus(status)
	if err := scanJSON(payload, &s.Payload); err != nil {
		return nil, fmt.Errorf("postgres: decode agent_suggestion.payload: %w", err)
	}
	return &s, nil
}

func scanWorkspace(sc scanner) (*models.Workspace, error) {
	var (
		w               models.Workspace
		generatorConfig []byte
	)
	err := sc.Scan(&w.ID, &w.ProjectID, &w.RepoURL, &w.Branch, &w.CommitSHA,
		&w.Status, &w.DirtyState, &w.LastSyncedAt, &w.LastOpenedAt,
		&w.Origin, &w.Framework, &w.Language, &w.GeneratorID,
		&w.LastGeneratedAt, &generatorConfig, &w.WorkspaceChecksum, &w.LastError,
		&w.CreatedAt, &w.UpdatedAt)
	if err != nil {
		return nil, err
	}
	if err := scanJSON(generatorConfig, &w.GeneratorConfig); err != nil {
		return nil, fmt.Errorf("postgres: scan workspace generator_config: %w", err)
	}
	return &w, nil
}

func scanEnvironment(sc scanner) (*models.Environment, error) {
	var e models.Environment
	err := sc.Scan(&e.ID, &e.ProjectID, &e.Name, &e.IsDefault, &e.CreatedAt, &e.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &e, nil
}

func scanVariable(sc scanner) (*models.Variable, error) {
	var (
		v     models.Variable
		envID sql.NullString
	)
	err := sc.Scan(&v.ID, &v.ProjectID, &envID, &v.Name, &v.Value, &v.VarType,
		&v.Source, &v.Required, &v.Description, &v.CreatedAt, &v.UpdatedAt)
	if err != nil {
		return nil, err
	}
	v.EnvironmentID = fromNull(envID)
	return &v, nil
}

// ─── Projects ────────────────────────────────────────────────────

func (s *PostgresStorage) ListTestProjects() ([]models.TestProject, error) {
	rows, err := s.db.Query(`SELECT ` + projectCols + ` FROM test_projects ORDER BY created_at DESC`)
	if err != nil {
		return nil, fmt.Errorf("postgres: list test projects: %w", err)
	}
	defer rows.Close()

	out := []models.TestProject{}
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

func (s *PostgresStorage) GetTestProject(id string) (*models.TestProject, error) {
	row := s.db.QueryRow(`SELECT `+projectCols+` FROM test_projects WHERE id = $1`, id)
	p, err := scanProject(row)
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("test project not found")
	}
	if err != nil {
		return nil, fmt.Errorf("postgres: get test project: %w", err)
	}
	return p, nil
}

func (s *PostgresStorage) CreateTestProject(project *models.TestProject) error {
	status := project.Status
	if status == "" {
		status = "active"
	}
	row := s.db.QueryRow(
		`INSERT INTO test_projects (name, description, base_url, framework, language, status, repository_url, auth_config)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING `+projectCols,
		project.Name, project.Description, project.BaseURL, project.Framework,
		project.Language, status, project.RepositoryURL, jsonbNullable(project.AuthConfig))
	created, err := scanProject(row)
	if err != nil {
		return fmt.Errorf("postgres: create test project: %w", err)
	}
	*project = *created
	return nil
}

func (s *PostgresStorage) UpdateTestProject(id string, project *models.TestProject) error {
	b := &setBuilder{}
	b.setIf(project.Name != "", "name", project.Name)
	b.setIf(project.Description != "", "description", project.Description)
	b.setIf(project.BaseURL != "", "base_url", project.BaseURL)
	b.setIf(project.Framework != "", "framework", project.Framework)
	b.setIf(project.Language != "", "language", project.Language)
	b.setIf(project.Status != "", "status", project.Status)
	b.setIf(project.AuthConfig != nil, "auth_config", jsonbNullable(project.AuthConfig))
	q, args := b.build("test_projects", "id", id)
	if _, err := s.db.Exec(q, args...); err != nil {
		return fmt.Errorf("postgres: update test project: %w", err)
	}
	return nil
}

func (s *PostgresStorage) DeleteTestProject(id string) error {
	if _, err := s.db.Exec(`DELETE FROM test_projects WHERE id = $1`, id); err != nil {
		return fmt.Errorf("postgres: delete test project: %w", err)
	}
	return nil
}

func (s *PostgresStorage) CountSuitesByProject() (map[string]int, error) {
	rows, err := s.db.Query(`SELECT project_id, count(*) FROM test_suites GROUP BY project_id`)
	if err != nil {
		return nil, fmt.Errorf("postgres: count suites by project: %w", err)
	}
	defer rows.Close()

	counts := map[string]int{}
	for rows.Next() {
		var pid string
		var n int
		if err := rows.Scan(&pid, &n); err != nil {
			return nil, err
		}
		counts[pid] = n
	}
	return counts, rows.Err()
}

func (s *PostgresStorage) CountRunStatusesByProject() (passed map[string]int, failed map[string]int, err error) {
	passed, failed = map[string]int{}, map[string]int{}
	rows, qErr := s.db.Query(`
		SELECT COALESCE(tr.project_id, ts.project_id) AS pid, tr.status, count(*)
		FROM test_runs tr
		LEFT JOIN test_suites ts ON ts.id = tr.suite_id
		WHERE tr.status IN ('passed','failed')
		  AND COALESCE(tr.project_id, ts.project_id) IS NOT NULL
		GROUP BY pid, tr.status`)
	if qErr != nil {
		return passed, failed, fmt.Errorf("postgres: count run statuses: %w", qErr)
	}
	defer rows.Close()

	for rows.Next() {
		var pid, status string
		var n int
		if err := rows.Scan(&pid, &status, &n); err != nil {
			return passed, failed, err
		}
		switch status {
		case "passed":
			passed[pid] = n
		case "failed":
			failed[pid] = n
		}
	}
	return passed, failed, rows.Err()
}

// ─── Suites ──────────────────────────────────────────────────────

func (s *PostgresStorage) ListTestSuites(projectID string) ([]models.TestSuite, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if projectID != "" {
		rows, err = s.db.Query(`SELECT `+suiteCols+` FROM test_suites WHERE project_id = $1 ORDER BY created_at DESC`, projectID)
	} else {
		rows, err = s.db.Query(`SELECT ` + suiteCols + ` FROM test_suites ORDER BY created_at DESC`)
	}
	if err != nil {
		return nil, fmt.Errorf("postgres: list test suites: %w", err)
	}
	defer rows.Close()

	out := []models.TestSuite{}
	for rows.Next() {
		su, err := scanSuite(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *su)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Populate computed TestCount + ImportStatus, mirroring the Supabase client.
	for i := range out {
		cases, err := s.ListTestCases(out[i].ID)
		if err == nil {
			out[i].TestCount = len(cases)
			out[i].ImportStatus = computeSuiteImportStatus(cases)
		}
	}
	return out, nil
}

// computeSuiteImportStatus mirrors database.computeSuiteImportStatus — derives
// a suite-level import-health badge from the step types on its cases.
func computeSuiteImportStatus(cases []models.TestCase) string {
	if len(cases) == 0 {
		return ""
	}
	complete, partial, needs := 0, 0, 0
	for _, tc := range cases {
		if len(tc.Steps) == 0 {
			needs++
			continue
		}
		unresolved := 0
		for _, st := range tc.Steps {
			if st.Type == "unresolved_helper" {
				unresolved++
			}
		}
		switch {
		case unresolved == 0:
			complete++
		case unresolved == len(tc.Steps):
			needs++
		default:
			partial++
		}
	}
	switch {
	case complete == len(cases):
		return "complete"
	case needs == len(cases):
		return "needs_review"
	default:
		return "partial"
	}
}

func (s *PostgresStorage) GetTestSuite(id string) (*models.TestSuite, error) {
	row := s.db.QueryRow(`SELECT `+suiteCols+` FROM test_suites WHERE id = $1`, id)
	su, err := scanSuite(row)
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("test suite not found")
	}
	if err != nil {
		return nil, fmt.Errorf("postgres: get test suite: %w", err)
	}
	return su, nil
}

func (s *PostgresStorage) CreateTestSuite(suite *models.TestSuite) error {
	status := suite.Status
	if status == "" {
		status = "draft"
	}
	row := s.db.QueryRow(
		`INSERT INTO test_suites (project_id, name, description, status)
		 VALUES ($1, $2, $3, $4) RETURNING `+suiteCols,
		suite.ProjectID, suite.Name, suite.Description, status)
	created, err := scanSuite(row)
	if err != nil {
		return fmt.Errorf("postgres: create test suite: %w", err)
	}
	*suite = *created
	return nil
}

func (s *PostgresStorage) UpdateTestSuite(id string, suite *models.TestSuite) error {
	b := &setBuilder{}
	b.setIf(suite.Name != "", "name", suite.Name)
	b.setIf(suite.Description != "", "description", suite.Description)
	b.setIf(suite.Status != "", "status", suite.Status)
	q, args := b.build("test_suites", "id", id)
	if _, err := s.db.Exec(q, args...); err != nil {
		return fmt.Errorf("postgres: update test suite: %w", err)
	}
	return nil
}

func (s *PostgresStorage) DeleteTestSuite(id string) error {
	if _, err := s.db.Exec(`DELETE FROM test_suites WHERE id = $1`, id); err != nil {
		return fmt.Errorf("postgres: delete test suite: %w", err)
	}
	return nil
}

// ─── Test cases ──────────────────────────────────────────────────

func (s *PostgresStorage) ListTestCases(suiteID string) ([]models.TestCase, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if suiteID != "" {
		rows, err = s.db.Query(`SELECT `+caseCols+` FROM test_cases WHERE suite_id = $1 ORDER BY created_at DESC`, suiteID)
	} else {
		rows, err = s.db.Query(`SELECT ` + caseCols + ` FROM test_cases ORDER BY created_at DESC`)
	}
	if err != nil {
		return nil, fmt.Errorf("postgres: list test cases: %w", err)
	}
	defer rows.Close()

	out := []models.TestCase{}
	for rows.Next() {
		tc, err := scanCase(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *tc)
	}
	return out, rows.Err()
}

func (s *PostgresStorage) GetTestCase(id string) (*models.TestCase, error) {
	row := s.db.QueryRow(`SELECT `+caseCols+` FROM test_cases WHERE id = $1`, id)
	tc, err := scanCase(row)
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("test case not found")
	}
	if err != nil {
		return nil, fmt.Errorf("postgres: get test case: %w", err)
	}
	return tc, nil
}

func (s *PostgresStorage) CreateTestCase(tc *models.TestCase) error {
	status := tc.Status
	if status == "" {
		status = "draft"
	}
	row := s.db.QueryRow(
		`INSERT INTO test_cases
		   (suite_id, name, description, status, priority, tags, test_type,
		    source_file, source_line, generated_code, steps,
		    self_healing_enabled, visual_validation_enabled, robust_click_enabled,
		    feature_toggles)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)
		 RETURNING `+caseCols,
		tc.SuiteID, tc.Name, tc.Description, status, tc.Priority,
		jsonbArray(tc.Tags), tc.TestType, tc.SourceFile, tc.SourceLine,
		tc.GeneratedCode, jsonbArray(tc.Steps), tc.SelfHealingEnabled,
		tc.VisualValidationEnabled, tc.RobustClickEnabled, jsonbNullable(tc.FeatureToggles))
	created, err := scanCase(row)
	if err != nil {
		return fmt.Errorf("postgres: create test case: %w", err)
	}
	*tc = *created
	return nil
}

func (s *PostgresStorage) UpdateTestCase(id string, tc *models.TestCase) error {
	b := &setBuilder{}
	b.setIf(tc.Name != "", "name", tc.Name)
	b.setIf(tc.Description != "", "description", tc.Description)
	b.setIf(tc.Priority != "", "priority", tc.Priority)
	b.setIf(tc.Status != "", "status", tc.Status)
	b.setIf(tc.GeneratedCode != "", "generated_code", tc.GeneratedCode)
	// Steps update mirrors Supabase: applied whenever non-nil, even if empty.
	if tc.Steps != nil {
		b.set("steps", jsonbArray(tc.Steps))
	}
	q, args := b.build("test_cases", "id", id)
	if _, err := s.db.Exec(q, args...); err != nil {
		return fmt.Errorf("postgres: update test case: %w", err)
	}
	return nil
}

func (s *PostgresStorage) DeleteTestCase(id string) error {
	if _, err := s.db.Exec(`DELETE FROM test_cases WHERE id = $1`, id); err != nil {
		return fmt.Errorf("postgres: delete test case: %w", err)
	}
	return nil
}

// ─── Scenarios ───────────────────────────────────────────────────

func (s *PostgresStorage) ListTestScenarios(projectID string) ([]models.TestScenario, error) {
	rows, err := s.db.Query(`SELECT `+scenarioCols+` FROM test_scenarios WHERE project_id = $1 ORDER BY created_at DESC`, projectID)
	if err != nil {
		return nil, fmt.Errorf("postgres: list test scenarios: %w", err)
	}
	defer rows.Close()

	out := []models.TestScenario{}
	for rows.Next() {
		sc, err := scanScenario(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *sc)
	}
	return out, rows.Err()
}

func (s *PostgresStorage) GetTestScenario(id string) (*models.TestScenario, error) {
	row := s.db.QueryRow(`SELECT `+scenarioCols+` FROM test_scenarios WHERE id = $1`, id)
	sc, err := scanScenario(row)
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("test scenario not found")
	}
	if err != nil {
		return nil, fmt.Errorf("postgres: get test scenario: %w", err)
	}
	return sc, nil
}

// scenarioSteps picks the canonical step slice — GeneratedSteps, falling back
// to the TestSteps alias — matching the Supabase client.
func scenarioSteps(scenario *models.TestScenario) []models.TestStep {
	if len(scenario.GeneratedSteps) > 0 {
		return scenario.GeneratedSteps
	}
	return scenario.TestSteps
}

func (s *PostgresStorage) CreateTestScenario(scenario *models.TestScenario) error {
	status := scenario.Status
	if status == "" {
		status = "draft"
	}
	testData := scenario.TestData
	if testData == nil {
		testData = models.TestData{}
	}
	testData["self_healing_enabled"] = scenario.SelfHealingEnabled

	row := s.db.QueryRow(
		`INSERT INTO test_scenarios
		   (project_id, name, description, status, generated_steps, test_data,
		    self_healing_enabled, visual_validation_enabled, robust_click_enabled,
		    feature_toggles)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
		 RETURNING `+scenarioCols,
		scenario.ProjectID, scenario.Name, scenario.Description, status,
		jsonbArray(scenarioSteps(scenario)), jsonbObject(testData),
		scenario.SelfHealingEnabled, scenario.VisualValidationEnabled,
		scenario.RobustClickEnabled, jsonbNullable(scenario.FeatureToggles))
	created, err := scanScenario(row)
	if err != nil {
		return fmt.Errorf("postgres: create test scenario: %w", err)
	}
	*scenario = *created
	return nil
}

func (s *PostgresStorage) UpdateTestScenario(id string, scenario *models.TestScenario) error {
	// Merge test_data with the existing row, mirroring the Supabase client.
	existing, err := s.GetTestScenario(id)
	testData := models.TestData{}
	if err == nil && existing != nil && existing.TestData != nil {
		testData = existing.TestData
	}
	for k, v := range scenario.TestData {
		testData[k] = v
	}
	testData["self_healing_enabled"] = scenario.SelfHealingEnabled

	b := &setBuilder{}
	b.setIf(scenario.Name != "", "name", scenario.Name)
	b.setIf(scenario.Description != "", "description", scenario.Description)
	if steps := scenarioSteps(scenario); steps != nil {
		b.set("generated_steps", jsonbArray(steps))
	}
	b.setIf(scenario.Status != "", "status", scenario.Status)
	b.set("test_data", jsonbObject(testData))
	b.set("self_healing_enabled", scenario.SelfHealingEnabled)
	q, args := b.build("test_scenarios", "id", id)
	if _, err := s.db.Exec(q, args...); err != nil {
		return fmt.Errorf("postgres: update test scenario: %w", err)
	}
	return nil
}

func (s *PostgresStorage) DeleteTestScenario(id string) error {
	if _, err := s.db.Exec(`DELETE FROM test_scenarios WHERE id = $1`, id); err != nil {
		return fmt.Errorf("postgres: delete test scenario: %w", err)
	}
	return nil
}

// ─── Test runs ───────────────────────────────────────────────────

func (s *PostgresStorage) ListTestRuns(suiteIDOrScenarioID string, page, limit int) ([]models.TestRun, error) {
	offset := (page - 1) * limit
	rows, err := s.db.Query(
		`SELECT `+runCols+` FROM test_runs
		 WHERE suite_id = $1 OR scenario_id = $1
		 ORDER BY started_at DESC NULLS LAST
		 LIMIT $2 OFFSET $3`,
		suiteIDOrScenarioID, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("postgres: list test runs: %w", err)
	}
	return collectRuns(rows)
}

func (s *PostgresStorage) ListAllTestRuns(page, limit int) ([]models.TestRun, error) {
	offset := (page - 1) * limit
	rows, err := s.db.Query(
		`SELECT `+runCols+` FROM test_runs
		 ORDER BY started_at DESC NULLS LAST
		 LIMIT $1 OFFSET $2`,
		limit, offset)
	if err != nil {
		return nil, fmt.Errorf("postgres: list all test runs: %w", err)
	}
	return collectRuns(rows)
}

func (s *PostgresStorage) ListTestRunsByProject(projectID string, page, limit int) ([]models.TestRun, error) {
	offset := (page - 1) * limit
	// Handles both new runs (project_id set directly) and old runs linked only
	// via suite_id / scenario_id.
	rows, err := s.db.Query(
		`SELECT `+runCols+` FROM test_runs
		 WHERE project_id = $1
		    OR suite_id IN (SELECT id FROM test_suites WHERE project_id = $1)
		    OR scenario_id IN (SELECT id FROM test_scenarios WHERE project_id = $1)
		 ORDER BY started_at DESC NULLS LAST
		 LIMIT $2 OFFSET $3`,
		projectID, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("postgres: list project test runs: %w", err)
	}
	return collectRuns(rows)
}

func collectRuns(rows *sql.Rows) ([]models.TestRun, error) {
	defer rows.Close()
	out := []models.TestRun{}
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

func (s *PostgresStorage) GetTestRun(id string) (*models.TestRun, error) {
	var row *sql.Row
	if isFullUUID(id) {
		row = s.db.QueryRow(`SELECT `+runCols+` FROM test_runs WHERE id = $1`, id)
	} else {
		// Short display suffix — match the de-hyphenated UUID tail.
		suffix := strings.ToLower(strings.ReplaceAll(id, "-", ""))
		row = s.db.QueryRow(
			`SELECT `+runCols+` FROM test_runs
			 WHERE replace(lower(id::text), '-', '') LIKE '%' || $1
			 ORDER BY started_at DESC NULLS LAST
			 LIMIT 1`, suffix)
	}
	r, err := scanRun(row)
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("test run not found")
	}
	if err != nil {
		return nil, fmt.Errorf("postgres: get test run: %w", err)
	}
	return r, nil
}

func (s *PostgresStorage) CreateTestRun(run *models.TestRun) error {
	row := s.db.QueryRow(
		`INSERT INTO test_runs
		   (scenario_id, suite_id, project_id, status, error_message, duration_ms,
		    total_tests, passed_tests, failed_tests, session_replay, execution_mode,
		    environment, session_id, steps_executed, results, token_usage,
		    started_at, completed_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18)
		 RETURNING `+runCols,
		nullStr(run.ScenarioID), nullStr(run.SuiteID), nullStr(run.ProjectID),
		run.Status, run.ErrorMessage, run.DurationMs, run.TotalTests,
		run.PassedTests, run.FailedTests, run.SessionReplay, run.ExecutionMode,
		run.Environment, run.SessionID, jsonbNullable(run.StepsExecuted),
		jsonbNullable(run.Results), jsonbNullable(run.TokenUsage),
		run.StartedAt, run.CompletedAt)
	created, err := scanRun(row)
	if err != nil {
		return fmt.Errorf("postgres: create test run: %w", err)
	}
	*run = *created
	return nil
}

func (s *PostgresStorage) UpdateTestRun(id string, run *models.TestRun) error {
	b := &setBuilder{}
	b.setIf(run.Status != "", "status", run.Status)
	if run.StepsExecuted != nil {
		b.set("steps_executed", jsonbNullable(run.StepsExecuted))
	}
	b.setIf(run.ErrorMessage != "", "error_message", run.ErrorMessage)
	b.setIf(run.DurationMs > 0, "duration_ms", run.DurationMs)
	b.setIf(run.SessionReplay != "", "session_replay", run.SessionReplay)
	if run.CompletedAt != nil {
		b.set("completed_at", run.CompletedAt)
	}
	if run.Results != nil {
		b.set("results", jsonbNullable(run.Results))
	}
	q, args := b.build("test_runs", "id", id)
	if _, err := s.db.Exec(q, args...); err != nil {
		return fmt.Errorf("postgres: update test run: %w", err)
	}
	return nil
}

func (s *PostgresStorage) MarkRunningTestRunsAsCancelled() (int, error) {
	res, err := s.db.Exec(
		`UPDATE test_runs
		 SET status = 'cancelled',
		     error_message = 'Server restarted — test run was orphaned',
		     updated_at = now()
		 WHERE status = 'running'`)
	if err != nil {
		return 0, fmt.Errorf("postgres: mark running runs cancelled: %w", err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

func (s *PostgresStorage) DeleteProjectTestRuns(projectID string) error {
	_, err := s.db.Exec(
		`DELETE FROM test_runs
		 WHERE project_id = $1
		    OR suite_id IN (SELECT id FROM test_suites WHERE project_id = $1)
		    OR scenario_id IN (SELECT id FROM test_scenarios WHERE project_id = $1)`,
		projectID)
	if err != nil {
		return fmt.Errorf("postgres: delete project test runs: %w", err)
	}
	return nil
}

func (s *PostgresStorage) DeleteOrphanTestRuns() (int64, error) {
	res, err := s.db.Exec(
		`DELETE FROM test_runs
		 WHERE suite_id IS NULL AND scenario_id IS NULL AND project_id IS NULL
		   AND (results IS NULL
		        OR results->>'project_id' IS NULL
		        OR results->>'project_id' = '')`)
	if err != nil {
		return 0, fmt.Errorf("postgres: delete orphan test runs: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// ─── RAG sources ─────────────────────────────────────────────────

func (s *PostgresStorage) ListRAGSources(projectID string) ([]models.RAGSource, error) {
	rows, err := s.db.Query(`SELECT `+ragCols+` FROM rag_sources WHERE project_id = $1 ORDER BY created_at DESC`, projectID)
	if err != nil {
		return nil, fmt.Errorf("postgres: list RAG sources: %w", err)
	}
	defer rows.Close()

	out := []models.RAGSource{}
	for rows.Next() {
		r, err := scanRAG(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

func (s *PostgresStorage) GetRAGSource(id string) (*models.RAGSource, error) {
	row := s.db.QueryRow(`SELECT `+ragCols+` FROM rag_sources WHERE id = $1`, id)
	r, err := scanRAG(row)
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("RAG source not found")
	}
	if err != nil {
		return nil, fmt.Errorf("postgres: get RAG source: %w", err)
	}
	return r, nil
}

func (s *PostgresStorage) CreateRAGSource(source *models.RAGSource) error {
	status := source.Status
	if status == "" {
		status = "pending"
	}
	row := s.db.QueryRow(
		`INSERT INTO rag_sources (project_id, type, name, url, file_path, content, status, error_message)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8) RETURNING `+ragCols,
		source.ProjectID, source.Type, source.Name, source.URL, source.FilePath,
		source.Content, status, source.ErrorMessage)
	created, err := scanRAG(row)
	if err != nil {
		return fmt.Errorf("postgres: create RAG source: %w", err)
	}
	*source = *created
	return nil
}

func (s *PostgresStorage) DeleteRAGSource(id string) error {
	if _, err := s.db.Exec(`DELETE FROM rag_sources WHERE id = $1`, id); err != nil {
		return fmt.Errorf("postgres: delete RAG source: %w", err)
	}
	return nil
}

// ─── Cost metrics ────────────────────────────────────────────────

func (s *PostgresStorage) GetCostMetrics(startDate, endDate string, projectID string) (map[string]interface{}, error) {
	// Cost constants for Gemini 1.5 Pro (per 1M tokens) — same as the Supabase
	// implementation so the cost dashboard stays consistent across backends.
	const (
		inputCostPer1M  = 3.50
		outputCostPer1M = 10.50
	)

	q := `SELECT id, status, token_usage, steps_executed, started_at FROM test_runs WHERE 1=1`
	args := []any{}
	add := func(cond string, val any) {
		args = append(args, val)
		q += fmt.Sprintf(" AND %s $%d", cond, len(args))
	}
	if projectID != "" {
		args = append(args, projectID)
		q += fmt.Sprintf(` AND (project_id = $%d
		     OR suite_id IN (SELECT id FROM test_suites WHERE project_id = $%d)
		     OR scenario_id IN (SELECT id FROM test_scenarios WHERE project_id = $%d)
		     OR results->>'project_id' = $%d)`,
			len(args), len(args), len(args), len(args))
	}
	if startDate != "" {
		add("started_at >=", startDate)
	}
	if endDate != "" {
		if len(endDate) == 10 {
			add("started_at <=", endDate+"T23:59:59Z")
		} else {
			add("started_at <=", endDate)
		}
	}

	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("postgres: cost metrics query: %w", err)
	}
	defer rows.Close()

	var totalTokens, promptTokens, completionTokens int
	var totalExecutions, totalSteps, executionsWithSteps int
	var totalEstimatedCost float64

	for rows.Next() {
		var (
			id, status string
			tokenUsage []byte
			stepsExec  []byte
			startedAt  *time.Time
		)
		if err := rows.Scan(&id, &status, &tokenUsage, &stepsExec, &startedAt); err != nil {
			return nil, err
		}
		totalExecutions++

		if len(tokenUsage) > 0 && string(tokenUsage) != "null" {
			var tu models.TokenUsage
			if err := json.Unmarshal(tokenUsage, &tu); err == nil {
				totalTokens += tu.TotalTokens
				promptTokens += tu.PromptTokens
				completionTokens += tu.CompletionTokens
				totalEstimatedCost += (float64(tu.PromptTokens)*inputCostPer1M +
					float64(tu.CompletionTokens)*outputCostPer1M) / 1_000_000
			}
		}
		if len(stepsExec) > 0 && string(stepsExec) != "null" {
			var steps []models.TestStep
			if err := json.Unmarshal(stepsExec, &steps); err == nil && len(steps) > 0 {
				totalSteps += len(steps)
				executionsWithSteps++
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	avgTokensPerTest := 0.0
	if totalExecutions > 0 {
		avgTokensPerTest = float64(totalTokens) / float64(totalExecutions)
	}
	avgStepsPerTest := 0.0
	if executionsWithSteps > 0 {
		avgStepsPerTest = float64(totalSteps) / float64(executionsWithSteps)
	}

	return map[string]interface{}{
		"total_tokens":         totalTokens,
		"prompt_tokens":        promptTokens,
		"completion_tokens":    completionTokens,
		"total_executions":     totalExecutions,
		"avg_tokens_per_test":  avgTokensPerTest,
		"avg_steps_per_test":   avgStepsPerTest,
		"total_estimated_cost": totalEstimatedCost,
		"model_name":           "Gemini 1.5 Pro",
	}, nil
}

// ─── Agent suggestions ───────────────────────────────────────────

func (s *PostgresStorage) CreateAgentSuggestion(sg *models.AgentSuggestion) error {
	status := string(sg.Status)
	if status == "" {
		status = string(models.AgentSuggestionPending)
	}
	row := s.db.QueryRow(
		`INSERT INTO agent_suggestions
		   (project_id, test_case_id, run_id, step_index, trigger, agent_type,
		    confidence, status, payload, accepted_by)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
		 RETURNING `+suggestionCols,
		sg.ProjectID, nullStr(sg.TestCaseID), nullStr(sg.RunID), sg.StepIndex,
		sg.Trigger, sg.AgentType, sg.Confidence, status, jsonbObject(sg.Payload),
		sg.AcceptedBy)
	created, err := scanSuggestion(row)
	if err != nil {
		return fmt.Errorf("postgres: create agent suggestion: %w", err)
	}
	*sg = *created
	return nil
}

func (s *PostgresStorage) ListAgentSuggestions(projectID string) ([]models.AgentSuggestion, error) {
	rows, err := s.db.Query(
		`SELECT `+suggestionCols+` FROM agent_suggestions
		 WHERE project_id = $1 AND status = 'pending'
		 ORDER BY created_at DESC`, projectID)
	if err != nil {
		return nil, fmt.Errorf("postgres: list agent suggestions: %w", err)
	}
	defer rows.Close()

	out := []models.AgentSuggestion{}
	for rows.Next() {
		sg, err := scanSuggestion(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *sg)
	}
	return out, rows.Err()
}

func (s *PostgresStorage) ResolveAgentSuggestion(id string, status models.AgentSuggestionStatus, acceptedBy string) error {
	_, err := s.db.Exec(
		`UPDATE agent_suggestions
		 SET status = $1, resolved_at = now(), accepted_by = COALESCE(NULLIF($2,''), accepted_by)
		 WHERE id = $3`,
		string(status), acceptedBy, id)
	if err != nil {
		return fmt.Errorf("postgres: resolve agent suggestion: %w", err)
	}
	return nil
}

// ─── Workspaces ──────────────────────────────────────────────────

func (s *PostgresStorage) UpsertWorkspace(w *models.Workspace) error {
	status := w.Status
	if status == "" {
		status = models.WorkspaceStatusReady
	}
	origin := w.Origin
	if origin == "" {
		origin = models.WorkspaceOriginImported
	}
	row := s.db.QueryRow(
		`INSERT INTO workspaces
		   (project_id, repo_url, branch, commit_sha, status, dirty_state, last_synced_at, origin)
		 VALUES ($1,$2,$3,$4,$5,$6, now(), $7)
		 ON CONFLICT (project_id) DO UPDATE SET
		   repo_url = EXCLUDED.repo_url,
		   branch = EXCLUDED.branch,
		   commit_sha = EXCLUDED.commit_sha,
		   status = EXCLUDED.status,
		   dirty_state = EXCLUDED.dirty_state,
		   last_synced_at = now(),
		   origin = EXCLUDED.origin,
		   updated_at = now()
		 RETURNING `+workspaceCols,
		w.ProjectID, w.RepoURL, w.Branch, w.CommitSHA, status, w.DirtyState, origin)
	created, err := scanWorkspace(row)
	if err != nil {
		return fmt.Errorf("postgres: upsert workspace: %w", err)
	}
	workDir := w.WorkDir // runtime-only field, preserved across the upsert
	*w = *created
	w.WorkDir = workDir
	return nil
}

func (s *PostgresStorage) GetWorkspaceByProjectID(projectID string) (*models.Workspace, error) {
	row := s.db.QueryRow(`SELECT `+workspaceCols+` FROM workspaces WHERE project_id = $1`, projectID)
	w, err := scanWorkspace(row)
	if err == sql.ErrNoRows {
		// Mirror the Supabase client — a missing workspace is (nil, nil), not
		// an error.
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("postgres: get workspace: %w", err)
	}
	return w, nil
}

func (s *PostgresStorage) DeleteWorkspaceByProjectID(projectID string) error {
	if _, err := s.db.Exec(`DELETE FROM workspaces WHERE project_id = $1`, projectID); err != nil {
		return fmt.Errorf("postgres: delete workspace: %w", err)
	}
	return nil
}

func (s *PostgresStorage) MarkWorkspaceStale(projectID string) error {
	_, err := s.db.Exec(
		`UPDATE workspaces SET status = 'stale', updated_at = now() WHERE project_id = $1`,
		projectID)
	if err != nil {
		return fmt.Errorf("postgres: mark workspace stale: %w", err)
	}
	return nil
}

func (s *PostgresStorage) SetWorkspaceDirty(projectID string, dirty bool) error {
	_, err := s.db.Exec(
		`UPDATE workspaces SET dirty_state = $1, updated_at = now() WHERE project_id = $2`,
		dirty, projectID)
	if err != nil {
		return fmt.Errorf("postgres: set workspace dirty: %w", err)
	}
	return nil
}

// ─── Workspace generation flow (native projects) ─────────────────

// ClaimWorkspaceForGeneration runs a WHERE-guarded UPSERT to atomically
// transition the row to status='generating'. See drivers/storage.go for the
// state machine. Concurrent claims for the same project resolve to one
// success and one refusal because workspaces.project_id is UNIQUE.
func (s *PostgresStorage) ClaimWorkspaceForGeneration(projectID string, force bool) (*models.Workspace, error) {
	row := s.db.QueryRow(
		`INSERT INTO workspaces (project_id, status, origin)
		 VALUES ($1, 'generating', 'generated')
		 ON CONFLICT (project_id) DO UPDATE SET
		   status = 'generating',
		   last_error = '',
		   updated_at = now()
		   WHERE workspaces.origin = 'generated'
		     AND workspaces.status IN ('ready', 'stale', 'error')
		     AND (workspaces.dirty_state = false OR $2::bool = true)
		 RETURNING `+workspaceCols,
		projectID, force)
	claimed, err := scanWorkspace(row)
	if err == nil {
		return claimed, nil
	}
	if err != sql.ErrNoRows {
		return nil, fmt.Errorf("postgres: claim workspace: %w", err)
	}
	// Conflict-WHERE refused the update. Read the existing row so the caller
	// can produce a precise refusal message.
	current, getErr := s.GetWorkspaceByProjectID(projectID)
	if getErr != nil {
		return nil, fmt.Errorf("postgres: claim refusal lookup: %w", getErr)
	}
	if current == nil {
		// Vanishingly unlikely (another transaction inserted then deleted)
		// but treat as unknown refusal so the caller still gets a 4xx.
		return nil, &ErrWorkspaceClaimRefused{
			Reason:  ClaimRefusalUnknown,
			Message: "workspace claim refused: row not found",
		}
	}
	refusal := mapClaimRefusal(current, force)
	return nil, refusal
}

func mapClaimRefusal(current *models.Workspace, force bool) *ErrWorkspaceClaimRefused {
	switch current.Status {
	case models.WorkspaceStatusGenerating:
		return &ErrWorkspaceClaimRefused{
			Reason:  ClaimRefusalAlreadyGenerating,
			Message: "Generation already in progress.",
			Current: current,
		}
	}
	switch current.Origin {
	case models.WorkspaceOriginImported:
		return &ErrWorkspaceClaimRefused{
			Reason:  ClaimRefusalImported,
			Message: "This project has an imported workspace; cannot generate.",
			Current: current,
		}
	case models.WorkspaceOriginDetached:
		return &ErrWorkspaceClaimRefused{
			Reason:  ClaimRefusalDetached,
			Message: "Workspace is detached; reattach is not supported in MVP.",
			Current: current,
		}
	}
	if current.Origin == models.WorkspaceOriginGenerated && current.DirtyState && !force {
		return &ErrWorkspaceClaimRefused{
			Reason:  ClaimRefusalDirty,
			Message: "Workspace has unsaved edits; pass force=true or detach instead.",
			Current: current,
		}
	}
	return &ErrWorkspaceClaimRefused{
		Reason:  ClaimRefusalUnknown,
		Message: "Workspace claim refused.",
		Current: current,
	}
}

// FinalizeGeneratedWorkspace records the successful end of a generation run.
// Called from the generator after disk work + atomic rename succeed.
func (s *PostgresStorage) FinalizeGeneratedWorkspace(projectID string, p FinalizeWorkspaceParams) (*models.Workspace, error) {
	origin := p.Origin
	if origin == "" {
		origin = models.WorkspaceOriginGenerated
	}
	row := s.db.QueryRow(
		`UPDATE workspaces SET
		   origin = $2,
		   framework = $3,
		   language = $4,
		   generator_id = $5,
		   generator_config = $6,
		   workspace_checksum = $7,
		   last_generated_at = $8,
		   status = 'ready',
		   last_error = '',
		   dirty_state = false,
		   updated_at = now()
		 WHERE project_id = $1
		 RETURNING `+workspaceCols,
		projectID, origin, p.Framework, p.Language, p.GeneratorID,
		jsonbObject(p.GeneratorConfig), p.WorkspaceChecksum, p.LastGeneratedAt)
	updated, err := scanWorkspace(row)
	if err == sql.ErrNoRows {
		return nil, ErrWorkspaceNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("postgres: finalize workspace: %w", err)
	}
	return updated, nil
}

// MarkWorkspaceGenerationFailed records a post-claim failure on the row.
// Pre-claim validation failures should return 400 instead and never call this.
func (s *PostgresStorage) MarkWorkspaceGenerationFailed(projectID, errMsg string) error {
	_, err := s.db.Exec(
		`UPDATE workspaces SET status = 'error', last_error = $2, updated_at = now()
		 WHERE project_id = $1`,
		projectID, errMsg)
	if err != nil {
		return fmt.Errorf("postgres: mark workspace generation failed: %w", err)
	}
	return nil
}

// DetachWorkspace flips a generated workspace to detached. Idempotent:
// already-detached rows return unchanged; imported rows return
// ErrWorkspaceCannotDetach; missing rows return ErrWorkspaceNotFound.
func (s *PostgresStorage) DetachWorkspace(projectID string) (*models.Workspace, error) {
	current, err := s.GetWorkspaceByProjectID(projectID)
	if err != nil {
		return nil, fmt.Errorf("postgres: detach lookup: %w", err)
	}
	if current == nil {
		return nil, ErrWorkspaceNotFound
	}
	switch current.Origin {
	case models.WorkspaceOriginImported:
		return nil, ErrWorkspaceCannotDetach
	case models.WorkspaceOriginDetached:
		// Idempotent no-op.
		return current, nil
	}
	row := s.db.QueryRow(
		`UPDATE workspaces SET
		   origin = 'detached',
		   dirty_state = true,
		   status = 'ready',
		   last_error = '',
		   updated_at = now()
		 WHERE project_id = $1
		 RETURNING `+workspaceCols,
		projectID)
	updated, err := scanWorkspace(row)
	if err == sql.ErrNoRows {
		return nil, ErrWorkspaceNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("postgres: detach workspace: %w", err)
	}
	return updated, nil
}

// UpdateTestCaseSource stamps the generated workspace's spec file location on
// a test case so future round-trip (post-MVP) and "jump to native step" UX
// have a stable pointer.
func (s *PostgresStorage) UpdateTestCaseSource(testCaseID, sourceFile string, sourceLine int) error {
	_, err := s.db.Exec(
		`UPDATE test_cases SET source_file = $2, source_line = $3, updated_at = now()
		 WHERE id = $1`,
		testCaseID, sourceFile, sourceLine)
	if err != nil {
		return fmt.Errorf("postgres: update test case source: %w", err)
	}
	return nil
}

// GetProjectNativeUpdatedAt returns the latest updated_at across the project
// row, its suites, and its test cases. Drives the staleness check in
// GET /workspace.
func (s *PostgresStorage) GetProjectNativeUpdatedAt(projectID string) (time.Time, error) {
	var ts sql.NullTime
	err := s.db.QueryRow(
		`SELECT GREATEST(
		    (SELECT updated_at FROM test_projects WHERE id = $1),
		    (SELECT COALESCE(MAX(updated_at), 'epoch'::timestamptz) FROM test_suites WHERE project_id = $1),
		    (SELECT COALESCE(MAX(tc.updated_at), 'epoch'::timestamptz)
		       FROM test_cases tc
		       JOIN test_suites ts ON tc.suite_id = ts.id
		      WHERE ts.project_id = $1)
		 )`,
		projectID).Scan(&ts)
	if err != nil {
		return time.Time{}, fmt.Errorf("postgres: project native updated_at: %w", err)
	}
	if !ts.Valid {
		return time.Time{}, nil
	}
	return ts.Time, nil
}

// ─── Environments ────────────────────────────────────────────────

func (s *PostgresStorage) ListEnvironments(projectID string) ([]models.Environment, error) {
	rows, err := s.db.Query(
		`SELECT `+environmentCols+` FROM environments
		 WHERE project_id = $1
		 ORDER BY is_default DESC, name ASC`, projectID)
	if err != nil {
		return nil, fmt.Errorf("postgres: list environments: %w", err)
	}
	defer rows.Close()

	out := []models.Environment{}
	for rows.Next() {
		e, err := scanEnvironment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *e)
	}
	return out, rows.Err()
}

func (s *PostgresStorage) CreateEnvironment(env *models.Environment) error {
	row := s.db.QueryRow(
		`INSERT INTO environments (project_id, name, is_default)
		 VALUES ($1,$2,$3) RETURNING `+environmentCols,
		env.ProjectID, env.Name, env.IsDefault)
	created, err := scanEnvironment(row)
	if err != nil {
		return fmt.Errorf("postgres: create environment: %w", err)
	}
	*env = *created
	return nil
}

func (s *PostgresStorage) DeleteEnvironment(id string) error {
	if _, err := s.db.Exec(`DELETE FROM environments WHERE id = $1`, id); err != nil {
		return fmt.Errorf("postgres: delete environment: %w", err)
	}
	return nil
}

// ─── Variables ───────────────────────────────────────────────────

func (s *PostgresStorage) ListVariables(projectID string, environmentID string) ([]models.Variable, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if environmentID != "" {
		// Globals (no env) plus env-specific.
		rows, err = s.db.Query(
			`SELECT `+variableCols+` FROM variables
			 WHERE project_id = $1 AND (environment_id IS NULL OR environment_id = $2)
			 ORDER BY name ASC`, projectID, environmentID)
	} else {
		rows, err = s.db.Query(
			`SELECT `+variableCols+` FROM variables
			 WHERE project_id = $1 ORDER BY name ASC`, projectID)
	}
	if err != nil {
		return nil, fmt.Errorf("postgres: list variables: %w", err)
	}
	defer rows.Close()

	out := []models.Variable{}
	for rows.Next() {
		v, err := scanVariable(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *v)
	}
	return out, rows.Err()
}

func (s *PostgresStorage) CreateVariable(v *models.Variable) error {
	varType := v.VarType
	if varType == "" {
		varType = "string"
	}
	row := s.db.QueryRow(
		`INSERT INTO variables
		   (project_id, environment_id, name, value, var_type, source, required, description)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8) RETURNING `+variableCols,
		v.ProjectID, nullStr(v.EnvironmentID), v.Name, v.Value, varType,
		v.Source, v.Required, v.Description)
	created, err := scanVariable(row)
	if err != nil {
		return fmt.Errorf("postgres: create variable: %w", err)
	}
	*v = *created
	return nil
}

func (s *PostgresStorage) UpdateVariable(id string, v *models.Variable) error {
	b := &setBuilder{}
	b.setIf(v.Name != "", "name", v.Name)
	b.setIf(v.Value != "", "value", v.Value)
	b.setIf(v.VarType != "", "var_type", v.VarType)
	b.setIf(v.Description != "", "description", v.Description)
	b.set("required", v.Required)
	q, args := b.build("variables", "id", id)
	if _, err := s.db.Exec(q, args...); err != nil {
		return fmt.Errorf("postgres: update variable: %w", err)
	}
	return nil
}

func (s *PostgresStorage) DeleteVariable(id string) error {
	if _, err := s.db.Exec(`DELETE FROM variables WHERE id = $1`, id); err != nil {
		return fmt.Errorf("postgres: delete variable: %w", err)
	}
	return nil
}

func (s *PostgresStorage) UpsertVariable(v *models.Variable) error {
	varType := v.VarType
	if varType == "" {
		varType = "string"
	}
	// The partial unique indexes (idx_variables_global_name /
	// idx_variables_env_name) can't be named in ON CONFLICT, so we branch on
	// whether the variable is global or env-scoped — same approach as the
	// Supabase client's check-then-write.
	var row *sql.Row
	if v.EnvironmentID == "" {
		row = s.db.QueryRow(
			`INSERT INTO variables
			   (project_id, environment_id, name, value, var_type, source, required, description)
			 VALUES ($1, NULL, $2, $3, $4, $5, $6, $7)
			 ON CONFLICT (project_id, name) WHERE environment_id IS NULL
			 DO UPDATE SET value = EXCLUDED.value, var_type = EXCLUDED.var_type,
			   source = EXCLUDED.source, required = EXCLUDED.required,
			   description = EXCLUDED.description, updated_at = now()
			 RETURNING `+variableCols,
			v.ProjectID, v.Name, v.Value, varType, v.Source, v.Required, v.Description)
	} else {
		row = s.db.QueryRow(
			`INSERT INTO variables
			   (project_id, environment_id, name, value, var_type, source, required, description)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			 ON CONFLICT (project_id, environment_id, name) WHERE environment_id IS NOT NULL
			 DO UPDATE SET value = EXCLUDED.value, var_type = EXCLUDED.var_type,
			   source = EXCLUDED.source, required = EXCLUDED.required,
			   description = EXCLUDED.description, updated_at = now()
			 RETURNING `+variableCols,
			v.ProjectID, v.EnvironmentID, v.Name, v.Value, varType, v.Source, v.Required, v.Description)
	}
	created, err := scanVariable(row)
	if err != nil {
		return fmt.Errorf("postgres: upsert variable: %w", err)
	}
	*v = *created
	return nil
}

func (s *PostgresStorage) GetVariablesMap(projectID string, environmentID string) (map[string]string, error) {
	vars, err := s.ListVariables(projectID, environmentID)
	if err != nil {
		return nil, err
	}
	result := make(map[string]string)
	// Globals first, then env-specific overrides.
	for _, v := range vars {
		if v.EnvironmentID == "" {
			result[v.Name] = v.Value
		}
	}
	for _, v := range vars {
		if v.EnvironmentID != "" {
			result[v.Name] = v.Value
		}
	}
	return result, nil
}
