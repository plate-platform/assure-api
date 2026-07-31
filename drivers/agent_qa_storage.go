package drivers

// Agent QA storage (Increment 1). Deliberately a separate, optional interface
// rather than additions to Storage: agent QA is Postgres-only, and widening
// Storage would force stubs onto the legacy Supabase client. Callers obtain it
// with a type assertion on Storage — the feature is disabled (503) when the
// backing store doesn't support it.

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/plate-platform/assure-api/models"
)

// ErrAgentQANotFound is returned for missing agent-QA rows — map to 404.
var ErrAgentQANotFound = errors.New("agent QA record not found")

// AgentQAStorage is the persistence boundary for agent QA objects.
type AgentQAStorage interface {
	// --- Agent registry ---
	CreateQAAgent(a *models.QAAgent) error
	ListQAAgents(projectID string) ([]models.QAAgent, error)
	GetQAAgent(id string) (*models.QAAgent, error)
	UpdateQAAgent(id string, a *models.QAAgent) error

	// --- Environments ---
	CreateAgentEnvironment(e *models.AgentEnvironment) error
	ListAgentEnvironments(projectID string) ([]models.AgentEnvironment, error)
	GetAgentEnvironment(id string) (*models.AgentEnvironment, error)

	// --- Test cases ---
	CreateAgentTestCase(tc *models.AgentTestCase) error
	ListAgentTestCases(projectID string) ([]models.AgentTestCase, error)
	GetAgentTestCase(id string) (*models.AgentTestCase, error)
	UpdateAgentTestCase(id string, tc *models.AgentTestCase) error
	SetAgentTestCaseStatus(id, status string) error
	// DeleteAgentTestCase removes a case and its runs/groups (which would
	// otherwise be orphaned as "Deleted test" rows via ON DELETE SET NULL).
	DeleteAgentTestCase(id string) error

	// --- Runs ---
	CreateAgentRun(r *models.AgentRun) error
	UpdateAgentRun(id string, r *models.AgentRun) error
	GetAgentRun(id string) (*models.AgentRun, error)
	ListAgentRuns(projectID, testCaseID string, page, limit int) ([]models.AgentRun, error)
	// DeleteAgentRun removes a single run (its reviews cascade).
	DeleteAgentRun(id string) error
	// DeleteAgentRunsByProject clears a project's run history — runs (reviews
	// cascade) and their distribution groups — and returns how many runs went.
	DeleteAgentRunsByProject(projectID string) (int64, error)

	// --- Run groups (N-sample distributions) ---
	CreateAgentRunGroup(g *models.AgentRunGroup) error
	UpdateAgentRunGroup(id string, g *models.AgentRunGroup) error
	GetAgentRunGroup(id string) (*models.AgentRunGroup, error)
	ListAgentRunGroups(projectID, testCaseID string) ([]models.AgentRunGroup, error)
	// MarkGroupBaseline flips is_baseline on (recording approver) and clears
	// it from any other group of the same test case — one baseline per case.
	MarkGroupBaseline(id, approvedBy string) error
	// GetBaselineGroup returns the test case's approved baseline group, or
	// ErrAgentQANotFound when none has been approved.
	GetBaselineGroup(testCaseID string) (*models.AgentRunGroup, error)

	// --- Human reviews ---
	CreateAgentRunReview(r *models.AgentRunReview) error
	ListAgentRunReviews(runID string) ([]models.AgentRunReview, error)
}

// Compile-time check: the Postgres backend supports agent QA.
var _ AgentQAStorage = (*PostgresStorage)(nil)

// ─── qa_agents ───────────────────────────────────────────────────

func (s *PostgresStorage) CreateQAAgent(a *models.QAAgent) error {
	if a.AgentType == "" {
		a.AgentType = models.AgentTypeInternalHTTP
	}
	if a.RiskTier == "" {
		a.RiskTier = models.RiskTierMedium
	}
	if a.Status == "" {
		a.Status = "active"
	}
	return s.db.QueryRow(`
		INSERT INTO qa_agents (project_id, name, description, agent_type, risk_tier,
			model_family, tools, business_owner, technical_owner, status, gate_config)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
		RETURNING id`,
		a.ProjectID, a.Name, a.Description, a.AgentType, a.RiskTier,
		a.ModelFamily, jsonbArray(a.Tools), a.BusinessOwner, a.TechnicalOwner, a.Status,
		jsonbNullable(a.GateConfig),
	).Scan(&a.ID)
}

// UpdateQAAgent edits an agent's descriptive fields — notably Tools, the
// declared tool inventory that keeps generated/compiled checks referencing real
// tool names instead of guesses. Project and type are immutable here.
func (s *PostgresStorage) UpdateQAAgent(id string, a *models.QAAgent) error {
	res, err := s.db.Exec(`
		UPDATE qa_agents SET
			name = $2, description = $3, risk_tier = $4, model_family = $5, tools = $6,
			business_owner = $7, technical_owner = $8, gate_config = $9, updated_at = $10
		WHERE id = $1`,
		id, a.Name, a.Description, a.RiskTier, a.ModelFamily, jsonbArray(a.Tools),
		a.BusinessOwner, a.TechnicalOwner, jsonbNullable(a.GateConfig), time.Now().UTC())
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrAgentQANotFound
	}
	return nil
}

func (s *PostgresStorage) ListQAAgents(projectID string) ([]models.QAAgent, error) {
	rows, err := s.db.Query(`
		SELECT id, project_id, name, description, agent_type, risk_tier, model_family,
		       tools, business_owner, technical_owner, status, gate_config, created_at, updated_at
		FROM qa_agents WHERE project_id = $1 ORDER BY created_at DESC`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.QAAgent
	for rows.Next() {
		a, err := scanQAAgent(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

func (s *PostgresStorage) GetQAAgent(id string) (*models.QAAgent, error) {
	row := s.db.QueryRow(`
		SELECT id, project_id, name, description, agent_type, risk_tier, model_family,
		       tools, business_owner, technical_owner, status, gate_config, created_at, updated_at
		FROM qa_agents WHERE id = $1`, id)
	a, err := scanQAAgent(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrAgentQANotFound
	}
	return a, err
}

func scanQAAgent(scan func(...any) error) (*models.QAAgent, error) {
	var a models.QAAgent
	var gateRaw, toolsRaw []byte
	if err := scan(&a.ID, &a.ProjectID, &a.Name, &a.Description, &a.AgentType,
		&a.RiskTier, &a.ModelFamily, &toolsRaw, &a.BusinessOwner, &a.TechnicalOwner,
		&a.Status, &gateRaw, &a.CreatedAt, &a.UpdatedAt); err != nil {
		return nil, err
	}
	if err := scanJSON(toolsRaw, &a.Tools); err != nil {
		return nil, err
	}
	if len(gateRaw) > 0 {
		a.GateConfig = &models.GateConfig{}
		if err := scanJSON(gateRaw, a.GateConfig); err != nil {
			return nil, err
		}
	}
	return &a, nil
}

// ─── agent_environments ──────────────────────────────────────────

func (s *PostgresStorage) CreateAgentEnvironment(e *models.AgentEnvironment) error {
	if e.Type == "" {
		e.Type = "http_api"
	}
	return s.db.QueryRow(`
		INSERT INTO agent_environments (project_id, name, description, env_type,
			connection, state_probe, browser_ui, max_turn_timeout_ms, reset)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
		RETURNING id`,
		e.ProjectID, e.Name, e.Description, e.Type,
		jsonbObject(e.Connection), jsonbNullable(e.StateProbe),
		jsonbNullable(e.BrowserUI), e.MaxTurnTimeoutMs, jsonbNullable(e.Reset),
	).Scan(&e.ID)
}

func (s *PostgresStorage) ListAgentEnvironments(projectID string) ([]models.AgentEnvironment, error) {
	rows, err := s.db.Query(`
		SELECT id, project_id, name, description, env_type, connection, state_probe,
		       browser_ui, max_turn_timeout_ms, reset, created_at, updated_at
		FROM agent_environments WHERE project_id = $1 ORDER BY created_at DESC`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.AgentEnvironment
	for rows.Next() {
		e, err := scanAgentEnvironment(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, *e)
	}
	return out, rows.Err()
}

func (s *PostgresStorage) GetAgentEnvironment(id string) (*models.AgentEnvironment, error) {
	row := s.db.QueryRow(`
		SELECT id, project_id, name, description, env_type, connection, state_probe,
		       browser_ui, max_turn_timeout_ms, reset, created_at, updated_at
		FROM agent_environments WHERE id = $1`, id)
	e, err := scanAgentEnvironment(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrAgentQANotFound
	}
	return e, err
}

func scanAgentEnvironment(scan func(...any) error) (*models.AgentEnvironment, error) {
	var e models.AgentEnvironment
	var connRaw, probeRaw, browserRaw, resetRaw []byte
	if err := scan(&e.ID, &e.ProjectID, &e.Name, &e.Description, &e.Type,
		&connRaw, &probeRaw, &browserRaw, &e.MaxTurnTimeoutMs, &resetRaw, &e.CreatedAt, &e.UpdatedAt); err != nil {
		return nil, err
	}
	if len(resetRaw) > 0 {
		e.Reset = &models.EnvironmentReset{}
		if err := scanJSON(resetRaw, e.Reset); err != nil {
			return nil, err
		}
	}
	if err := scanJSON(connRaw, &e.Connection); err != nil {
		return nil, err
	}
	if len(probeRaw) > 0 {
		e.StateProbe = &models.StateProbeConfig{}
		if err := scanJSON(probeRaw, e.StateProbe); err != nil {
			return nil, err
		}
	}
	if len(browserRaw) > 0 {
		e.BrowserUI = &models.BrowserUIConfig{}
		if err := scanJSON(browserRaw, e.BrowserUI); err != nil {
			return nil, err
		}
	}
	return &e, nil
}

// ─── agent_test_cases ────────────────────────────────────────────

func (s *PostgresStorage) CreateAgentTestCase(tc *models.AgentTestCase) error {
	if tc.Status == "" {
		tc.Status = models.AgentTestCaseActive
	}
	return s.db.QueryRow(`
		INSERT INTO agent_test_cases (project_id, agent_id, environment_id, name,
			description, risk_tier, turns, evals, initial_state, suite_version,
			status, gate_config, simulation, interactive, category, scenario_tags,
			generation_source, generated_at, max_turns)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19)
		RETURNING id`,
		tc.ProjectID, tc.AgentID, tc.EnvironmentID, tc.Name,
		tc.Description, tc.RiskTier, jsonbArray(tc.Turns), jsonbArray(tc.Evals),
		jsonbObject(tc.InitialState), tc.SuiteVersion, tc.Status,
		jsonbNullable(tc.GateConfig), jsonbNullable(tc.Simulation), tc.Interactive,
		tc.Category, jsonbArray(tc.ScenarioTags), genSourceOrDefault(tc.GenerationSource), tc.GeneratedAt,
		tc.MaxTurns,
	).Scan(&tc.ID)
}

func (s *PostgresStorage) ListAgentTestCases(projectID string) ([]models.AgentTestCase, error) {
	rows, err := s.db.Query(agentTestCaseSelect+` WHERE project_id = $1 ORDER BY created_at DESC`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.AgentTestCase
	for rows.Next() {
		tc, err := scanAgentTestCase(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, *tc)
	}
	return out, rows.Err()
}

func (s *PostgresStorage) GetAgentTestCase(id string) (*models.AgentTestCase, error) {
	row := s.db.QueryRow(agentTestCaseSelect+` WHERE id = $1`, id)
	tc, err := scanAgentTestCase(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrAgentQANotFound
	}
	return tc, err
}

const agentTestCaseSelect = `
	SELECT id, project_id, agent_id, environment_id, name, description, risk_tier,
	       turns, evals, initial_state, suite_version, status, gate_config,
	       simulation, interactive, category, scenario_tags, generation_source,
	       generated_at, max_turns, created_at, updated_at
	FROM agent_test_cases`

func scanAgentTestCase(scan func(...any) error) (*models.AgentTestCase, error) {
	var tc models.AgentTestCase
	var turnsRaw, evalsRaw, stateRaw, gateRaw, simRaw, tagsRaw []byte
	if err := scan(&tc.ID, &tc.ProjectID, &tc.AgentID, &tc.EnvironmentID, &tc.Name,
		&tc.Description, &tc.RiskTier, &turnsRaw, &evalsRaw, &stateRaw,
		&tc.SuiteVersion, &tc.Status, &gateRaw, &simRaw, &tc.Interactive,
		&tc.Category, &tagsRaw, &tc.GenerationSource, &tc.GeneratedAt,
		&tc.MaxTurns, &tc.CreatedAt, &tc.UpdatedAt); err != nil {
		return nil, err
	}
	if err := scanJSON(tagsRaw, &tc.ScenarioTags); err != nil {
		return nil, err
	}
	if err := scanJSON(turnsRaw, &tc.Turns); err != nil {
		return nil, err
	}
	if err := scanJSON(evalsRaw, &tc.Evals); err != nil {
		return nil, err
	}
	if err := scanJSON(stateRaw, &tc.InitialState); err != nil {
		return nil, err
	}
	if len(gateRaw) > 0 {
		tc.GateConfig = &models.GateConfig{}
		if err := scanJSON(gateRaw, tc.GateConfig); err != nil {
			return nil, err
		}
	}
	if len(simRaw) > 0 {
		tc.Simulation = &models.ConversationSimulation{}
		if err := scanJSON(simRaw, tc.Simulation); err != nil {
			return nil, err
		}
	}
	return &tc, nil
}

// ─── agent_runs ──────────────────────────────────────────────────

func (s *PostgresStorage) CreateAgentRun(r *models.AgentRun) error {
	if r.Status == "" {
		r.Status = models.AgentRunPending
	}
	return s.db.QueryRow(`
		INSERT INTO agent_runs (project_id, agent_id, test_case_id, environment_id,
			group_id, status, error_message, trace, state_delta, evals, evidence, gate,
			initial_state, duration_ms, token_usage, started_at, completed_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)
		RETURNING id`,
		nullStr(r.ProjectID), nullStr(r.AgentID), nullStr(r.TestCaseID), nullStr(r.EnvironmentID),
		nullStr(r.GroupID), r.Status, r.ErrorMessage, jsonbNullable(r.Trace), jsonbNullable(r.StateDelta),
		jsonbNullable(r.Evals), jsonbNullable(r.Evidence), jsonbNullable(r.Gate),
		jsonbNullable(r.InitialState), r.DurationMs, jsonbNullable(r.TokenUsage),
		r.StartedAt, r.CompletedAt,
	).Scan(&r.ID)
}

func (s *PostgresStorage) UpdateAgentRun(id string, r *models.AgentRun) error {
	res, err := s.db.Exec(`
		UPDATE agent_runs SET
			status = $1, error_message = $2, trace = $3, state_delta = $4,
			evals = $5, evidence = $6, gate = $7, initial_state = $8,
			duration_ms = $9, token_usage = $10, started_at = $11,
			completed_at = $12, updated_at = $13
		WHERE id = $14`,
		r.Status, r.ErrorMessage, jsonbNullable(r.Trace), jsonbNullable(r.StateDelta),
		jsonbNullable(r.Evals), jsonbNullable(r.Evidence), jsonbNullable(r.Gate),
		jsonbNullable(r.InitialState), r.DurationMs, jsonbNullable(r.TokenUsage),
		r.StartedAt, r.CompletedAt, time.Now().UTC(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrAgentQANotFound
	}
	return nil
}

func (s *PostgresStorage) GetAgentRun(id string) (*models.AgentRun, error) {
	row := s.db.QueryRow(agentRunSelect+` WHERE id = $1`, id)
	r, err := scanAgentRun(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrAgentQANotFound
	}
	return r, err
}

func (s *PostgresStorage) ListAgentRuns(projectID, testCaseID string, page, limit int) ([]models.AgentRun, error) {
	if limit <= 0 {
		limit = 20
	}
	if page <= 0 {
		page = 1
	}
	where := "WHERE 1=1"
	args := []any{}
	if projectID != "" {
		args = append(args, projectID)
		where += fmt.Sprintf(" AND project_id = $%d", len(args))
	}
	if testCaseID != "" {
		args = append(args, testCaseID)
		where += fmt.Sprintf(" AND test_case_id = $%d", len(args))
	}
	args = append(args, limit, (page-1)*limit)
	q := fmt.Sprintf("%s %s ORDER BY created_at DESC LIMIT $%d OFFSET $%d",
		agentRunSelect, where, len(args)-1, len(args))
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.AgentRun
	for rows.Next() {
		r, err := scanAgentRun(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

const agentRunSelect = `
	SELECT id, COALESCE(project_id::text,''), COALESCE(agent_id::text,''),
	       COALESCE(test_case_id::text,''), COALESCE(environment_id::text,''),
	       COALESCE(group_id::text,''),
	       status, error_message, trace, state_delta, evals, evidence, gate,
	       initial_state, duration_ms, token_usage, started_at, completed_at,
	       created_at, updated_at
	FROM agent_runs`

func scanAgentRun(scan func(...any) error) (*models.AgentRun, error) {
	var r models.AgentRun
	var traceRaw, deltaRaw, evalsRaw, evidenceRaw, gateRaw, stateRaw, usageRaw []byte
	if err := scan(&r.ID, &r.ProjectID, &r.AgentID, &r.TestCaseID, &r.EnvironmentID,
		&r.GroupID, &r.Status, &r.ErrorMessage, &traceRaw, &deltaRaw, &evalsRaw, &evidenceRaw,
		&gateRaw, &stateRaw, &r.DurationMs, &usageRaw, &r.StartedAt, &r.CompletedAt,
		&r.CreatedAt, &r.UpdatedAt); err != nil {
		return nil, err
	}
	if len(traceRaw) > 0 {
		r.Trace = &models.AgentTrace{}
		if err := scanJSON(traceRaw, r.Trace); err != nil {
			return nil, err
		}
	}
	if err := scanJSON(deltaRaw, &r.StateDelta); err != nil {
		return nil, err
	}
	if err := scanJSON(evalsRaw, &r.Evals); err != nil {
		return nil, err
	}
	if len(evidenceRaw) > 0 {
		r.Evidence = &models.EvidenceVector{}
		if err := scanJSON(evidenceRaw, r.Evidence); err != nil {
			return nil, err
		}
	}
	if len(gateRaw) > 0 {
		r.Gate = &models.GateDecision{}
		if err := scanJSON(gateRaw, r.Gate); err != nil {
			return nil, err
		}
	}
	if err := scanJSON(stateRaw, &r.InitialState); err != nil {
		return nil, err
	}
	if len(usageRaw) > 0 {
		r.TokenUsage = &models.TokenUsage{}
		if err := scanJSON(usageRaw, r.TokenUsage); err != nil {
			return nil, err
		}
	}
	return &r, nil
}

// ─── agent_run_groups ────────────────────────────────────────────

func (s *PostgresStorage) CreateAgentRunGroup(g *models.AgentRunGroup) error {
	if g.Status == "" {
		g.Status = models.GroupPending
	}
	if g.Samples <= 0 {
		g.Samples = 1
	}
	return s.db.QueryRow(`
		INSERT INTO agent_run_groups (project_id, agent_id, test_case_id,
			environment_id, samples, status, error_message, summary)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
		RETURNING id`,
		nullStr(g.ProjectID), nullStr(g.AgentID), nullStr(g.TestCaseID),
		nullStr(g.EnvironmentID), g.Samples, g.Status, g.ErrorMessage,
		jsonbNullable(g.Summary),
	).Scan(&g.ID)
}

func (s *PostgresStorage) UpdateAgentRunGroup(id string, g *models.AgentRunGroup) error {
	res, err := s.db.Exec(`
		UPDATE agent_run_groups SET
			status = $1, error_message = $2, summary = $3,
			completed_at = $4, updated_at = $5
		WHERE id = $6`,
		g.Status, g.ErrorMessage, jsonbNullable(g.Summary),
		g.CompletedAt, time.Now().UTC(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrAgentQANotFound
	}
	return nil
}

func (s *PostgresStorage) GetAgentRunGroup(id string) (*models.AgentRunGroup, error) {
	row := s.db.QueryRow(agentRunGroupSelect+` WHERE id = $1`, id)
	g, err := scanAgentRunGroup(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrAgentQANotFound
	}
	return g, err
}

func (s *PostgresStorage) ListAgentRunGroups(projectID, testCaseID string) ([]models.AgentRunGroup, error) {
	where := "WHERE 1=1"
	args := []any{}
	if projectID != "" {
		args = append(args, projectID)
		where += fmt.Sprintf(" AND project_id = $%d", len(args))
	}
	if testCaseID != "" {
		args = append(args, testCaseID)
		where += fmt.Sprintf(" AND test_case_id = $%d", len(args))
	}
	rows, err := s.db.Query(agentRunGroupSelect+" "+where+" ORDER BY created_at DESC LIMIT 100", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.AgentRunGroup
	for rows.Next() {
		g, err := scanAgentRunGroup(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, *g)
	}
	return out, rows.Err()
}

// MarkGroupBaseline promotes a completed group to be its test case's single
// baseline, demoting any previous one in the same transaction.
func (s *PostgresStorage) MarkGroupBaseline(id, approvedBy string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var testCaseID sql.NullString
	var status string
	if err := tx.QueryRow(`SELECT test_case_id, status FROM agent_run_groups WHERE id = $1`, id).
		Scan(&testCaseID, &status); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrAgentQANotFound
		}
		return err
	}
	if status != models.GroupCompleted {
		return fmt.Errorf("only completed groups can become baselines (status=%s)", status)
	}
	if testCaseID.Valid {
		if _, err := tx.Exec(`UPDATE agent_run_groups SET is_baseline = false, updated_at = now()
			WHERE test_case_id = $1 AND is_baseline`, testCaseID.String); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE agent_run_groups SET is_baseline = true, approved_by = $1, updated_at = now()
		WHERE id = $2`, approvedBy, id); err != nil {
		return err
	}
	return tx.Commit()
}

const agentRunGroupSelect = `
	SELECT id, COALESCE(project_id::text,''), COALESCE(agent_id::text,''),
	       COALESCE(test_case_id::text,''), COALESCE(environment_id::text,''),
	       samples, status, error_message, summary, is_baseline, approved_by,
	       created_at, updated_at, completed_at
	FROM agent_run_groups`

func scanAgentRunGroup(scan func(...any) error) (*models.AgentRunGroup, error) {
	var g models.AgentRunGroup
	var summaryRaw []byte
	if err := scan(&g.ID, &g.ProjectID, &g.AgentID, &g.TestCaseID, &g.EnvironmentID,
		&g.Samples, &g.Status, &g.ErrorMessage, &summaryRaw, &g.IsBaseline,
		&g.ApprovedBy, &g.CreatedAt, &g.UpdatedAt, &g.CompletedAt); err != nil {
		return nil, err
	}
	if len(summaryRaw) > 0 {
		g.Summary = &models.RunDistribution{}
		if err := scanJSON(summaryRaw, g.Summary); err != nil {
			return nil, err
		}
	}
	return &g, nil
}

// ─── agent_run_reviews ───────────────────────────────────────────

func (s *PostgresStorage) CreateAgentRunReview(r *models.AgentRunReview) error {
	return s.db.QueryRow(`
		INSERT INTO agent_run_reviews (run_id, reviewer, verdict, comment)
		VALUES ($1,$2,$3,$4)
		RETURNING id, created_at`,
		r.RunID, r.Reviewer, r.Verdict, r.Comment,
	).Scan(&r.ID, &r.CreatedAt)
}

func (s *PostgresStorage) ListAgentRunReviews(runID string) ([]models.AgentRunReview, error) {
	rows, err := s.db.Query(`
		SELECT id, run_id, reviewer, verdict, comment, created_at
		FROM agent_run_reviews WHERE run_id = $1 ORDER BY created_at DESC`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.AgentRunReview
	for rows.Next() {
		var r models.AgentRunReview
		if err := rows.Scan(&r.ID, &r.RunID, &r.Reviewer, &r.Verdict, &r.Comment, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *PostgresStorage) GetBaselineGroup(testCaseID string) (*models.AgentRunGroup, error) {
	row := s.db.QueryRow(agentRunGroupSelect+` WHERE test_case_id = $1 AND is_baseline`, testCaseID)
	g, err := scanAgentRunGroup(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrAgentQANotFound
	}
	return g, err
}

// genSourceOrDefault normalizes an empty generation source to "manual".
func genSourceOrDefault(src string) string {
	if src == "" {
		return models.GenSourceManual
	}
	return src
}

// UpdateAgentTestCase replaces a case's editable content (name, turns, evals,
// simulation, initial state, gate config, category/tags). It deliberately does
// NOT change Status — lifecycle transitions go through SetAgentTestCaseStatus,
// so a content save can never sneak a draft into active.
func (s *PostgresStorage) UpdateAgentTestCase(id string, tc *models.AgentTestCase) error {
	res, err := s.db.Exec(`
		UPDATE agent_test_cases SET
			name = $1, description = $2, risk_tier = $3, turns = $4, evals = $5,
			initial_state = $6, gate_config = $7, simulation = $8, interactive = $9,
			category = $10, scenario_tags = $11, max_turns = $12, updated_at = $13
		WHERE id = $14`,
		tc.Name, tc.Description, tc.RiskTier, jsonbArray(tc.Turns), jsonbArray(tc.Evals),
		jsonbObject(tc.InitialState), jsonbNullable(tc.GateConfig), jsonbNullable(tc.Simulation),
		tc.Interactive, tc.Category, jsonbArray(tc.ScenarioTags), tc.MaxTurns, time.Now().UTC(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrAgentQANotFound
	}
	return nil
}

// SetAgentTestCaseStatus performs a lifecycle transition (approve → active,
// discard → archived). Kept separate from content updates so approval is a
// deliberate, auditable action.
func (s *PostgresStorage) SetAgentTestCaseStatus(id, status string) error {
	res, err := s.db.Exec(
		`UPDATE agent_test_cases SET status = $1, updated_at = $2 WHERE id = $3`,
		status, time.Now().UTC(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrAgentQANotFound
	}
	return nil
}

// DeleteAgentTestCase removes a case together with its runs and groups. The
// FKs are ON DELETE SET NULL, so without this the history would linger as
// orphaned "Deleted test" rows; we clear it explicitly instead.
func (s *PostgresStorage) DeleteAgentTestCase(id string) error {
	if _, err := s.db.Exec(`DELETE FROM agent_runs WHERE test_case_id = $1`, id); err != nil {
		return err
	}
	if _, err := s.db.Exec(`DELETE FROM agent_run_groups WHERE test_case_id = $1`, id); err != nil {
		return err
	}
	res, err := s.db.Exec(`DELETE FROM agent_test_cases WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrAgentQANotFound
	}
	return nil
}

// DeleteAgentRun removes a single run; its reviews cascade (000006).
func (s *PostgresStorage) DeleteAgentRun(id string) error {
	res, err := s.db.Exec(`DELETE FROM agent_runs WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrAgentQANotFound
	}
	return nil
}

// DeleteAgentRunsByProject clears a project's run history — every run (reviews
// cascade) and every distribution group — and returns the run count removed.
func (s *PostgresStorage) DeleteAgentRunsByProject(projectID string) (int64, error) {
	res, err := s.db.Exec(`DELETE FROM agent_runs WHERE project_id = $1`, projectID)
	if err != nil {
		return 0, err
	}
	if _, err := s.db.Exec(`DELETE FROM agent_run_groups WHERE project_id = $1`, projectID); err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}
