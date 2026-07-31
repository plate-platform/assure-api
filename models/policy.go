package models

import "time"

// Track B — Policy Hub domain. A policy document is ingested as an immutable,
// content-hashed snapshot, split into clauses, and compiled into human-approved
// rules. (Track A never used these — the policy was expressed as checks.)

// PolicySource is an authoritative policy document (file today; a Confluence /
// SharePoint connector in a later increment).
type PolicySource struct {
	ID            string    `json:"id,omitempty"`
	ProjectID     string    `json:"project_id"`
	Title         string    `json:"title"`
	Provider      string    `json:"provider,omitempty"` // file | confluence | sharepoint
	Authoritative bool      `json:"authoritative"`
	Owner         string    `json:"owner,omitempty"`
	Status        string    `json:"status,omitempty"` // active | archived
	CreatedAt     time.Time `json:"created_at,omitempty"`
}

// PolicySnapshot is an immutable capture of the source's content at a version.
// content_hash makes re-uploads idempotent and gives change detection an anchor.
type PolicySnapshot struct {
	ID            string    `json:"id,omitempty"`
	SourceID      string    `json:"source_id"`
	SourceVersion string    `json:"source_version,omitempty"`
	ContentHash   string    `json:"content_hash,omitempty"`
	Content       string    `json:"content,omitempty"`
	RetrievedAt   time.Time `json:"retrieved_at,omitempty"`
	CreatedAt     time.Time `json:"created_at,omitempty"`
	ClauseCount   int       `json:"clause_count,omitempty"` // computed on read, not stored
}

// PolicyClause is an atomic section of a snapshot the compiler reasons over and
// a rule cites. locator points back into the document (section / page).
type PolicyClause struct {
	ID         string                 `json:"id,omitempty"`
	SnapshotID string                 `json:"snapshot_id"`
	Ordinal    int                    `json:"ordinal"`
	Heading    string                 `json:"heading,omitempty"`
	Text       string                 `json:"text"`
	Locator    map[string]interface{} `json:"locator,omitempty"`
	CreatedAt  time.Time              `json:"created_at,omitempty"`
}

// PolicyCitation links a rule to the clause(s) that justify it.
type PolicyCitation struct {
	ClauseID string `json:"clause_id,omitempty"`
	Label    string `json:"label,omitempty"`
}

// PolicyRule is the human-approved executable interpretation of clauses. Its
// config carries applicability / expected outcome / required evidence. Never
// activated autonomously — a policy owner advances the status.
type PolicyRule struct {
	ID         string `json:"id,omitempty"`
	ProjectID  string `json:"project_id"`
	SourceID   string `json:"source_id"`
	SnapshotID string `json:"snapshot_id"`
	RuleKey    string `json:"rule_key,omitempty"` // e.g. AC-REFUND-001
	Name       string `json:"name,omitempty"`
	Status     string `json:"status,omitempty"`
	Severity   string `json:"severity,omitempty"`
	// AgentScope lists the agent IDs this rule governs. Empty = every agent,
	// which is what a genuine cross-cutting safety guardrail wants; a
	// domain policy (refunds) should name its agent so it can never bind to
	// an unrelated one (baggage claims).
	AgentScope      []string               `json:"agent_scope,omitempty"`
	Config          map[string]interface{} `json:"config,omitempty"`
	SourceCitations []PolicyCitation       `json:"source_citations,omitempty"`
	CreatedAt       time.Time              `json:"created_at,omitempty"`
	ApprovedBy      string                 `json:"approved_by,omitempty"`
	ApprovedAt      *time.Time             `json:"approved_at,omitempty"`
}

// PolicyCondition is one structured applicability test: does `fact` (from the
// scenario's declared facts) satisfy `op` against `value`?
//
// Operators: eq, neq, lt, lte, gt, gte, in (comma-separated), exists.
type PolicyCondition struct {
	Fact  string `json:"fact"`
	Op    string `json:"op"`
	Value string `json:"value,omitempty"`
}

// PolicyApplicability is the machine-evaluable form of a rule's precondition.
// All of `All` must hold and at least one of `Any` (when present).
type PolicyApplicability struct {
	All []PolicyCondition `json:"all,omitempty"`
	Any []PolicyCondition `json:"any,omitempty"`
}

// Applicability outcomes — mirrors the pilot plan §9.1. "Insufficient evidence"
// is deliberately distinct from "not applicable": we never guess in either
// direction when a required fact is missing.
const (
	ApplicabilityApplicable   = "applicable"
	ApplicabilityNotAppl      = "not_applicable"
	ApplicabilityInsufficient = "insufficient_evidence"
)

// Policy rule lifecycle (§8.4 of the pilot plan). A rule only gates once active.
const (
	PolicyRuleDraft              = "draft"
	PolicyRuleNeedsClarification = "needs_clarification"
	PolicyRuleReviewed           = "reviewed"
	PolicyRuleApproved           = "approved"
	PolicyRuleActive             = "active"
	PolicyRuleRetired            = "retired"
)
