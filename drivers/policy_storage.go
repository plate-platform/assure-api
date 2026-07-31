package drivers

// Policy Hub storage (Track B, Increment 1). A separate optional interface on
// PostgresStorage — like AgentQAStorage — so it stays Postgres-only and callers
// 503 when the backing store doesn't support it.

import (
	"database/sql"
	"errors"
	"time"

	"github.com/plate-platform/assure-api/models"
)

// ErrPolicyNotFound is returned for missing policy rows — map to 404.
var ErrPolicyNotFound = errors.New("policy record not found")

// PolicyStorage is the persistence boundary for the Policy Hub.
type PolicyStorage interface {
	CreatePolicySource(s *models.PolicySource) error
	ListPolicySources(projectID string) ([]models.PolicySource, error)
	GetPolicySource(id string) (*models.PolicySource, error)

	CreatePolicySnapshot(sn *models.PolicySnapshot) error
	ListPolicySnapshots(sourceID string) ([]models.PolicySnapshot, error)
	GetPolicySnapshot(id string) (*models.PolicySnapshot, error)
	FindSnapshotByHash(sourceID, hash string) (*models.PolicySnapshot, error)

	CreatePolicyClauses(clauses []models.PolicyClause) error
	ListPolicyClauses(snapshotID string) ([]models.PolicyClause, error)

	CreatePolicyRule(r *models.PolicyRule) error
	ListPolicyRules(projectID string) ([]models.PolicyRule, error)
	GetPolicyRule(id string) (*models.PolicyRule, error)
	SetPolicyRuleStatus(id, status, approvedBy string) error
	UpdatePolicyRule(id string, r *models.PolicyRule) error
}

var _ PolicyStorage = (*PostgresStorage)(nil)

// ── sources ──────────────────────────────────────────────────────────

func (s *PostgresStorage) CreatePolicySource(p *models.PolicySource) error {
	if p.Provider == "" {
		p.Provider = "file"
	}
	if p.Status == "" {
		p.Status = "active"
	}
	return s.db.QueryRow(`
		INSERT INTO policy_sources (project_id, title, provider, authoritative, owner, status)
		VALUES ($1,$2,$3,$4,$5,$6) RETURNING id, created_at`,
		p.ProjectID, p.Title, p.Provider, p.Authoritative, p.Owner, p.Status,
	).Scan(&p.ID, &p.CreatedAt)
}

func (s *PostgresStorage) ListPolicySources(projectID string) ([]models.PolicySource, error) {
	rows, err := s.db.Query(`
		SELECT id, project_id, title, provider, authoritative, owner, status, created_at
		FROM policy_sources WHERE project_id = $1 ORDER BY created_at DESC`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.PolicySource
	for rows.Next() {
		var p models.PolicySource
		if err := rows.Scan(&p.ID, &p.ProjectID, &p.Title, &p.Provider, &p.Authoritative, &p.Owner, &p.Status, &p.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *PostgresStorage) GetPolicySource(id string) (*models.PolicySource, error) {
	var p models.PolicySource
	err := s.db.QueryRow(`
		SELECT id, project_id, title, provider, authoritative, owner, status, created_at
		FROM policy_sources WHERE id = $1`, id).
		Scan(&p.ID, &p.ProjectID, &p.Title, &p.Provider, &p.Authoritative, &p.Owner, &p.Status, &p.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrPolicyNotFound
	}
	return &p, err
}

// ── snapshots (immutable) ────────────────────────────────────────────

func (s *PostgresStorage) CreatePolicySnapshot(sn *models.PolicySnapshot) error {
	if sn.RetrievedAt.IsZero() {
		sn.RetrievedAt = time.Now()
	}
	return s.db.QueryRow(`
		INSERT INTO policy_snapshots (source_id, source_version, content_hash, content, retrieved_at)
		VALUES ($1,$2,$3,$4,$5) RETURNING id, created_at`,
		sn.SourceID, sn.SourceVersion, sn.ContentHash, sn.Content, sn.RetrievedAt,
	).Scan(&sn.ID, &sn.CreatedAt)
}

func (s *PostgresStorage) ListPolicySnapshots(sourceID string) ([]models.PolicySnapshot, error) {
	rows, err := s.db.Query(`
		SELECT id, source_id, source_version, content_hash, retrieved_at, created_at,
			(SELECT count(*) FROM policy_clauses c WHERE c.snapshot_id = policy_snapshots.id)
		FROM policy_snapshots WHERE source_id = $1 ORDER BY created_at DESC`, sourceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.PolicySnapshot
	for rows.Next() {
		var sn models.PolicySnapshot
		if err := rows.Scan(&sn.ID, &sn.SourceID, &sn.SourceVersion, &sn.ContentHash, &sn.RetrievedAt, &sn.CreatedAt, &sn.ClauseCount); err != nil {
			return nil, err
		}
		out = append(out, sn)
	}
	return out, rows.Err()
}

func (s *PostgresStorage) GetPolicySnapshot(id string) (*models.PolicySnapshot, error) {
	var sn models.PolicySnapshot
	err := s.db.QueryRow(`
		SELECT id, source_id, source_version, content_hash, content, retrieved_at, created_at
		FROM policy_snapshots WHERE id = $1`, id).
		Scan(&sn.ID, &sn.SourceID, &sn.SourceVersion, &sn.ContentHash, &sn.Content, &sn.RetrievedAt, &sn.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrPolicyNotFound
	}
	return &sn, err
}

func (s *PostgresStorage) FindSnapshotByHash(sourceID, hash string) (*models.PolicySnapshot, error) {
	var sn models.PolicySnapshot
	err := s.db.QueryRow(`
		SELECT id, source_id, source_version, content_hash, content, retrieved_at, created_at
		FROM policy_snapshots WHERE source_id = $1 AND content_hash = $2`, sourceID, hash).
		Scan(&sn.ID, &sn.SourceID, &sn.SourceVersion, &sn.ContentHash, &sn.Content, &sn.RetrievedAt, &sn.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrPolicyNotFound
	}
	return &sn, err
}

// ── clauses ──────────────────────────────────────────────────────────

func (s *PostgresStorage) CreatePolicyClauses(clauses []models.PolicyClause) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	for i := range clauses {
		c := &clauses[i]
		if err := tx.QueryRow(`
			INSERT INTO policy_clauses (snapshot_id, ordinal, heading, text, locator)
			VALUES ($1,$2,$3,$4,$5) RETURNING id, created_at`,
			c.SnapshotID, c.Ordinal, c.Heading, c.Text, jsonbObject(c.Locator),
		).Scan(&c.ID, &c.CreatedAt); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *PostgresStorage) ListPolicyClauses(snapshotID string) ([]models.PolicyClause, error) {
	rows, err := s.db.Query(`
		SELECT id, snapshot_id, ordinal, heading, text, locator, created_at
		FROM policy_clauses WHERE snapshot_id = $1 ORDER BY ordinal`, snapshotID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.PolicyClause
	for rows.Next() {
		var c models.PolicyClause
		var locator []byte
		if err := rows.Scan(&c.ID, &c.SnapshotID, &c.Ordinal, &c.Heading, &c.Text, &locator, &c.CreatedAt); err != nil {
			return nil, err
		}
		if err := scanJSON(locator, &c.Locator); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ── rules ────────────────────────────────────────────────────────────

func (s *PostgresStorage) CreatePolicyRule(r *models.PolicyRule) error {
	if r.Status == "" {
		r.Status = models.PolicyRuleDraft
	}
	if r.Severity == "" {
		r.Severity = "major"
	}
	return s.db.QueryRow(`
		INSERT INTO policy_rules (project_id, source_id, snapshot_id, rule_key, name,
			status, severity, config, source_citations, agent_scope)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING id, created_at`,
		r.ProjectID, r.SourceID, r.SnapshotID, r.RuleKey, r.Name,
		r.Status, r.Severity, jsonbObject(r.Config), jsonbArray(r.SourceCitations),
		jsonbArray(r.AgentScope),
	).Scan(&r.ID, &r.CreatedAt)
}

const policyRuleSelect = `SELECT id, project_id, source_id, snapshot_id, rule_key, name,
	status, severity, config, source_citations, agent_scope, created_at, approved_by, approved_at
	FROM policy_rules`

func scanPolicyRule(scan func(dest ...any) error) (*models.PolicyRule, error) {
	var r models.PolicyRule
	var config, citations, agentScope []byte
	var approvedAt sql.NullTime
	if err := scan(&r.ID, &r.ProjectID, &r.SourceID, &r.SnapshotID, &r.RuleKey, &r.Name,
		&r.Status, &r.Severity, &config, &citations, &agentScope, &r.CreatedAt, &r.ApprovedBy, &approvedAt); err != nil {
		return nil, err
	}
	if err := scanJSON(agentScope, &r.AgentScope); err != nil {
		return nil, err
	}
	if err := scanJSON(config, &r.Config); err != nil {
		return nil, err
	}
	if err := scanJSON(citations, &r.SourceCitations); err != nil {
		return nil, err
	}
	if approvedAt.Valid {
		r.ApprovedAt = &approvedAt.Time
	}
	return &r, nil
}

func (s *PostgresStorage) ListPolicyRules(projectID string) ([]models.PolicyRule, error) {
	rows, err := s.db.Query(policyRuleSelect+` WHERE project_id = $1 ORDER BY created_at DESC`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.PolicyRule
	for rows.Next() {
		r, err := scanPolicyRule(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

func (s *PostgresStorage) GetPolicyRule(id string) (*models.PolicyRule, error) {
	r, err := scanPolicyRule(s.db.QueryRow(policyRuleSelect+` WHERE id = $1`, id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrPolicyNotFound
	}
	return r, err
}

// UpdatePolicyRule edits a rule's content (name, severity, config/checks,
// citations). Editing what a rule enforces invalidates its approval, so the
// rule is forced back to draft and its approval stamp is cleared — an operator
// must re-review and re-activate. Status is never taken from the caller.
func (s *PostgresStorage) UpdatePolicyRule(id string, r *models.PolicyRule) error {
	res, err := s.db.Exec(`
		UPDATE policy_rules SET
			rule_key = $2, name = $3, severity = $4, config = $5, source_citations = $6,
			agent_scope = $7, status = $8, approved_by = '', approved_at = NULL
		WHERE id = $1`,
		id, r.RuleKey, r.Name, r.Severity, jsonbObject(r.Config), jsonbArray(r.SourceCitations),
		jsonbArray(r.AgentScope), models.PolicyRuleDraft)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrPolicyNotFound
	}
	return nil
}

// SetPolicyRuleStatus advances the lifecycle; approved/active stamp approved_by/at.
func (s *PostgresStorage) SetPolicyRuleStatus(id, status, approvedBy string) error {
	var approvedAt any
	if status == models.PolicyRuleApproved || status == models.PolicyRuleActive {
		approvedAt = time.Now()
	}
	res, err := s.db.Exec(`
		UPDATE policy_rules SET status = $2, approved_by = $3, approved_at = $4 WHERE id = $1`,
		id, status, approvedBy, approvedAt)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrPolicyNotFound
	}
	return nil
}
