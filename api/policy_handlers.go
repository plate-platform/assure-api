package api

// Policy Hub handlers (Track B, Increment 1) — ingest an authoritative policy
// document as an immutable, content-hashed snapshot, split it into clauses, and
// hold human-approved rules. The Policy Compiler (Increment 2) and change-impact
// analysis (Increment 3) build on these. All endpoints 503 when the store isn't
// Postgres (same seam as Agent QA).

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/plate-platform/assure-api/drivers"
	"github.com/plate-platform/assure-api/models"
)

// policyStore returns the Policy Hub storage or a 503 when unavailable.
func (s *Server) policyStore() (drivers.PolicyStorage, error) {
	if s.services == nil || s.services.DB == nil {
		return nil, huma.Error503ServiceUnavailable("policy hub requires the Postgres storage backend")
	}
	ps, ok := s.services.DB.(drivers.PolicyStorage)
	if !ok {
		return nil, huma.Error503ServiceUnavailable("policy hub requires the Postgres storage backend")
	}
	return ps, nil
}

func mapPolicyErr(err error) error {
	if errors.Is(err, drivers.ErrPolicyNotFound) {
		return huma.Error404NotFound("not found")
	}
	return err
}

// ─── sources ─────────────────────────────────────────────────────────

type CreatePolicySourceInput struct{ Body models.PolicySource }
type PolicySourceOutput struct{ Body models.PolicySource }

func (s *Server) CreatePolicySource(ctx context.Context, input *CreatePolicySourceInput) (*PolicySourceOutput, error) {
	ps, err := s.policyStore()
	if err != nil {
		return nil, err
	}
	src := input.Body
	if strings.TrimSpace(src.ProjectID) == "" || strings.TrimSpace(src.Title) == "" {
		return nil, huma.Error422UnprocessableEntity("project_id and title are required")
	}
	if err := ps.CreatePolicySource(&src); err != nil {
		return nil, mapPolicyErr(err)
	}
	return &PolicySourceOutput{Body: src}, nil
}

type ListPolicySourcesInput struct {
	ProjectID string `query:"project_id" required:"true" doc:"Project to list policy sources for"`
}
type ListPolicySourcesOutput struct{ Body []models.PolicySource }

func (s *Server) ListPolicySources(ctx context.Context, input *ListPolicySourcesInput) (*ListPolicySourcesOutput, error) {
	ps, err := s.policyStore()
	if err != nil {
		return nil, err
	}
	sources, err := ps.ListPolicySources(input.ProjectID)
	if err != nil {
		return nil, mapPolicyErr(err)
	}
	return &ListPolicySourcesOutput{Body: sources}, nil
}

// ─── snapshots (upload → immutable, content-hashed, clause-split) ─────

type UploadSnapshotInput struct {
	ID   string `path:"id" doc:"Policy source id"`
	Body struct {
		Content       string `json:"content" doc:"Raw policy document text"`
		SourceVersion string `json:"source_version,omitempty" doc:"Optional upstream version label"`
	}
}
type PolicySnapshotOutput struct{ Body models.PolicySnapshot }

func (s *Server) UploadPolicySnapshot(ctx context.Context, input *UploadSnapshotInput) (*PolicySnapshotOutput, error) {
	ps, err := s.policyStore()
	if err != nil {
		return nil, err
	}
	src, err := ps.GetPolicySource(input.ID) // tenancy: the source must exist
	if err != nil {
		return nil, mapPolicyErr(err)
	}
	sn, err := ingestPolicySnapshot(ps, src, input.Body.Content, input.Body.SourceVersion)
	if err != nil {
		return nil, err
	}
	return &PolicySnapshotOutput{Body: *sn}, nil
}

// ingestPolicySnapshot content-hashes, immutably stores (idempotent by hash),
// and clause-splits a document. Shared by file upload and the connector sync.
func ingestPolicySnapshot(ps drivers.PolicyStorage, src *models.PolicySource, content, version string) (*models.PolicySnapshot, error) {
	if strings.TrimSpace(content) == "" {
		return nil, huma.Error422UnprocessableEntity("content is required")
	}
	sum := sha256.Sum256([]byte(content))
	hash := "sha256:" + hex.EncodeToString(sum[:])

	if existing, ferr := ps.FindSnapshotByHash(src.ID, hash); ferr == nil {
		clauses, _ := ps.ListPolicyClauses(existing.ID)
		existing.ClauseCount = len(clauses)
		existing.Content = ""
		return existing, nil // unchanged — same content is stored once
	}

	sn := models.PolicySnapshot{SourceID: src.ID, SourceVersion: version, ContentHash: hash, Content: content}
	if err := ps.CreatePolicySnapshot(&sn); err != nil {
		return nil, mapPolicyErr(err)
	}
	clauses := splitClauses(sn.ID, content)
	if len(clauses) > 0 {
		if err := ps.CreatePolicyClauses(clauses); err != nil {
			return nil, mapPolicyErr(err)
		}
	}
	sn.ClauseCount = len(clauses)
	sn.Content = ""
	return &sn, nil
}

// ─── connector sync (Increment 4) ─────────────────────────────────────

type SyncSourceInput struct {
	ID   string `path:"id" doc:"Policy source id"`
	Body struct {
		URL           string `json:"url" doc:"Location to pull the policy text from (a Confluence/SharePoint/HTTP page)"`
		SourceVersion string `json:"source_version,omitempty"`
	}
}
type SyncSourceOutput struct {
	Body struct {
		Snapshot models.PolicySnapshot `json:"snapshot"`
		Changed  bool                  `json:"changed"` // false when the pulled content matches the latest snapshot
	}
}

var htmlTagRe = regexp.MustCompile(`(?s)<[^>]*>`)

// SyncPolicySource pulls the policy text from a URL and ingests it as a snapshot.
// A generic HTTP connector MVP — an enterprise Confluence/SharePoint connector
// adds their auth + page API on top of this same ingest path.
func (s *Server) SyncPolicySource(ctx context.Context, input *SyncSourceInput) (*SyncSourceOutput, error) {
	ps, err := s.policyStore()
	if err != nil {
		return nil, err
	}
	src, err := ps.GetPolicySource(input.ID)
	if err != nil {
		return nil, mapPolicyErr(err)
	}
	if !strings.HasPrefix(input.Body.URL, "http://") && !strings.HasPrefix(input.Body.URL, "https://") {
		return nil, huma.Error422UnprocessableEntity("url must be http(s)")
	}

	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, input.Body.URL, nil)
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, huma.Error502BadGateway("connector fetch failed: " + err.Error())
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, huma.Error502BadGateway("connector fetch returned " + resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20)) // cap 1MB
	if err != nil {
		return nil, huma.Error502BadGateway("connector read failed: " + err.Error())
	}
	content := string(body)
	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "html") {
		content = strings.TrimSpace(htmlTagRe.ReplaceAllString(content, "")) // crude HTML→text for the MVP
	}

	// Detect no-op: a hash miss (err != nil) means this content is new → changed.
	sum := sha256.Sum256([]byte(content))
	hash := "sha256:" + hex.EncodeToString(sum[:])
	_, findErr := ps.FindSnapshotByHash(src.ID, hash)
	changed := findErr != nil

	sn, err := ingestPolicySnapshot(ps, src, content, input.Body.SourceVersion)
	if err != nil {
		return nil, err
	}
	out := &SyncSourceOutput{}
	out.Body.Snapshot = *sn
	out.Body.Changed = changed
	return out, nil
}

type ListSnapshotsInput struct {
	ID string `path:"id" doc:"Policy source id"`
}
type ListSnapshotsOutput struct{ Body []models.PolicySnapshot }

func (s *Server) ListPolicySnapshots(ctx context.Context, input *ListSnapshotsInput) (*ListSnapshotsOutput, error) {
	ps, err := s.policyStore()
	if err != nil {
		return nil, err
	}
	snaps, err := ps.ListPolicySnapshots(input.ID)
	if err != nil {
		return nil, mapPolicyErr(err)
	}
	return &ListSnapshotsOutput{Body: snaps}, nil
}

type ListClausesInput struct {
	ID string `path:"id" doc:"Policy snapshot id"`
}
type ListClausesOutput struct{ Body []models.PolicyClause }

func (s *Server) ListPolicyClauses(ctx context.Context, input *ListClausesInput) (*ListClausesOutput, error) {
	ps, err := s.policyStore()
	if err != nil {
		return nil, err
	}
	clauses, err := ps.ListPolicyClauses(input.ID)
	if err != nil {
		return nil, mapPolicyErr(err)
	}
	return &ListClausesOutput{Body: clauses}, nil
}

// ─── rules ───────────────────────────────────────────────────────────

type CreatePolicyRuleInput struct{ Body models.PolicyRule }
type PolicyRuleOutput struct{ Body models.PolicyRule }

func (s *Server) CreatePolicyRule(ctx context.Context, input *CreatePolicyRuleInput) (*PolicyRuleOutput, error) {
	ps, err := s.policyStore()
	if err != nil {
		return nil, err
	}
	r := input.Body
	if strings.TrimSpace(r.ProjectID) == "" || strings.TrimSpace(r.SourceID) == "" || strings.TrimSpace(r.SnapshotID) == "" {
		return nil, huma.Error422UnprocessableEntity("project_id, source_id and snapshot_id are required")
	}
	r.Status = models.PolicyRuleDraft // FORCED — rules are never client-activated
	r.ApprovedBy = ""
	r.ApprovedAt = nil
	if err := ps.CreatePolicyRule(&r); err != nil {
		return nil, mapPolicyErr(err)
	}
	return &PolicyRuleOutput{Body: r}, nil
}

type ListPolicyRulesInput struct {
	ProjectID string `query:"project_id" required:"true" doc:"Project to list rules for"`
}
type ListPolicyRulesOutput struct{ Body []models.PolicyRule }

func (s *Server) ListPolicyRules(ctx context.Context, input *ListPolicyRulesInput) (*ListPolicyRulesOutput, error) {
	ps, err := s.policyStore()
	if err != nil {
		return nil, err
	}
	rules, err := ps.ListPolicyRules(input.ProjectID)
	if err != nil {
		return nil, mapPolicyErr(err)
	}
	return &ListPolicyRulesOutput{Body: rules}, nil
}

type UpdatePolicyRuleInput struct {
	ID   string `path:"id" doc:"Policy rule id"`
	Body models.PolicyRule
}

// UpdatePolicyRule lets a reviewer correct a compiled rule (e.g. a check that
// names a tool the agent doesn't have). Editing what a rule enforces
// invalidates its approval — the rule returns to draft for re-review.
func (s *Server) UpdatePolicyRule(ctx context.Context, input *UpdatePolicyRuleInput) (*PolicyRuleOutput, error) {
	ps, err := s.policyStore()
	if err != nil {
		return nil, err
	}
	if _, err := ps.GetPolicyRule(input.ID); err != nil {
		return nil, mapPolicyErr(err)
	}
	r := input.Body
	if err := ps.UpdatePolicyRule(input.ID, &r); err != nil {
		return nil, mapPolicyErr(err)
	}
	updated, err := ps.GetPolicyRule(input.ID)
	if err != nil {
		return nil, mapPolicyErr(err)
	}
	return &PolicyRuleOutput{Body: *updated}, nil
}

var policyRuleStatuses = map[string]bool{
	models.PolicyRuleDraft: true, models.PolicyRuleNeedsClarification: true,
	models.PolicyRuleReviewed: true, models.PolicyRuleApproved: true,
	models.PolicyRuleActive: true, models.PolicyRuleRetired: true,
}

type SetRuleStatusInput struct {
	ID   string `path:"id" doc:"Policy rule id"`
	Body struct {
		Status string `json:"status" doc:"draft|needs_clarification|reviewed|approved|active|retired"`
		Actor  string `json:"actor,omitempty" doc:"Who is advancing the rule (approver)"`
	}
}

func (s *Server) SetPolicyRuleStatus(ctx context.Context, input *SetRuleStatusInput) (*PolicyRuleOutput, error) {
	ps, err := s.policyStore()
	if err != nil {
		return nil, err
	}
	if !policyRuleStatuses[input.Body.Status] {
		return nil, huma.Error422UnprocessableEntity("invalid status")
	}
	if err := ps.SetPolicyRuleStatus(input.ID, input.Body.Status, input.Body.Actor); err != nil {
		return nil, mapPolicyErr(err)
	}
	r, err := ps.GetPolicyRule(input.ID)
	if err != nil {
		return nil, mapPolicyErr(err)
	}
	return &PolicyRuleOutput{Body: *r}, nil
}

// ─── compiler (Increment 2) ──────────────────────────────────────────

type CompileSnapshotInput struct {
	ID   string `path:"id" doc:"Policy snapshot id to compile into draft rules"`
	Body struct {
		AgentIDs []string `json:"agent_ids,omitempty" doc:"Agents this policy governs. Empty = all agents (cross-cutting guardrails only)."`
		Replace  bool     `json:"replace,omitempty" doc:"Retire this snapshot's existing DRAFT rules before compiling. Approved/active rules are always kept."`
	}
}
type CompileSnapshotOutput struct {
	Body struct {
		Rules        []models.PolicyRule `json:"rules"`
		Conflicts    []string            `json:"conflicts,omitempty"`
		Notes        string              `json:"notes,omitempty"`
		BlockedCount int                 `json:"blocked_count"`
		Superseded   int                 `json:"superseded"`
		KeptApproved int                 `json:"kept_approved"`
	}
}

// CompilePolicySnapshot runs the AI compiler over a snapshot's clauses and
// persists the proposals as DRAFT (or needs_clarification) rules — never active.
func (s *Server) CompilePolicySnapshot(ctx context.Context, input *CompileSnapshotInput) (*CompileSnapshotOutput, error) {
	ps, err := s.policyStore()
	if err != nil {
		return nil, err
	}
	if s.services.AI == nil || !s.services.AI.AssistantAvailable() {
		return nil, huma.Error503ServiceUnavailable("policy compiler requires an Anthropic model")
	}
	snap, err := ps.GetPolicySnapshot(input.ID)
	if err != nil {
		return nil, mapPolicyErr(err)
	}
	src, err := ps.GetPolicySource(snap.SourceID)
	if err != nil {
		return nil, mapPolicyErr(err)
	}
	clauses, err := ps.ListPolicyClauses(snap.ID)
	if err != nil {
		return nil, mapPolicyErr(err)
	}

	// Compiling is not idempotent — each run drafts a fresh set. Without a
	// guard, repeated clicks silently stack duplicate rules. Refuse unless the
	// caller says what to do with the existing ones.
	existingRules, _ := ps.ListPolicyRules(src.ProjectID)
	var supersedable []models.PolicyRule
	keptApproved := 0
	for _, r := range existingRules {
		if r.SnapshotID != snap.ID || r.Status == models.PolicyRuleRetired {
			continue
		}
		// Never silently stop enforcing: an approved/active rule survives a
		// recompile and is reported, so the operator retires it deliberately.
		if r.Status == models.PolicyRuleApproved || r.Status == models.PolicyRuleActive {
			keptApproved++
			continue
		}
		supersedable = append(supersedable, r)
	}
	if (len(supersedable) > 0 || keptApproved > 0) && !input.Body.Replace {
		return nil, huma.Error409Conflict(fmt.Sprintf(
			"this snapshot already has %d compiled rule(s) (%d draft, %d approved/active). "+
				"Recompiling drafts a fresh set — pass replace=true to retire the drafts first "+
				"(approved/active rules are always kept).",
			len(supersedable)+keptApproved, len(supersedable), keptApproved))
	}
	superseded := 0
	if input.Body.Replace {
		for _, r := range supersedable {
			if err := ps.SetPolicyRuleStatus(r.ID, models.PolicyRuleRetired, "recompile"); err == nil {
				superseded++
			}
		}
	}

	// The agents' declared tools — a compiled tool check may only use these
	// names, otherwise the compiler invents plausible ones that no agent has.
	var knownTools []string
	if qa, qerr := s.agentQA(); qerr == nil {
		if agents, aerr := qa.svc.Store().ListQAAgents(src.ProjectID); aerr == nil {
			seen := map[string]bool{}
			for _, a := range agents {
				for _, t := range a.Tools {
					if t != "" && !seen[t] {
						seen[t] = true
						knownTools = append(knownTools, t)
					}
				}
			}
		}
	}

	result, err := s.services.AI.CompilePolicyRules(ctx, snap, clauses, knownTools)
	if err != nil {
		return nil, huma.Error502BadGateway("policy compiler failed: " + err.Error())
	}

	// section → clause id, so a rule's cited clause resolves to a real clause row.
	secToClause := map[string]string{}
	for _, c := range clauses {
		if c.Locator != nil {
			if sec, ok := c.Locator["section"].(string); ok && sec != "" {
				secToClause[sec] = c.ID
			}
		}
	}

	out := &CompileSnapshotOutput{}
	out.Body.Superseded = superseded
	out.Body.KeptApproved = keptApproved
	out.Body.Conflicts = result.Conflicts
	out.Body.Notes = result.Notes
	for _, pr := range result.Rules {
		severity := pr.Severity
		if severity != "info" && severity != "minor" && severity != "major" && severity != "critical" {
			severity = "major"
		}
		status := models.PolicyRuleDraft
		if pr.Blocked || pr.Ambiguous {
			status = models.PolicyRuleNeedsClarification
			out.Body.BlockedCount++
		}
		config := map[string]interface{}{
			"applicability":      pr.Applicability,
			"expected_decision":  pr.ExpectedDecision,
			"required_actions":   pr.RequiredActions,
			"prohibited_actions": pr.ProhibitedActions,
			"required_evidence":  pr.RequiredEvidence,
			"checks":             pr.Checks,
			"clause":             pr.Clause,
		}
		// Machine-evaluable precondition — lets enforcement stand the rule down
		// on scenarios it doesn't govern instead of failing them.
		if pr.ApplicabilityRules != nil {
			config["applicability_rules"] = pr.ApplicabilityRules
		}
		if len(pr.RequiredFacts) > 0 {
			config["required_facts"] = pr.RequiredFacts
		}
		if pr.BlockReason != "" {
			config["block_reason"] = pr.BlockReason
		}
		var citations []models.PolicyCitation
		if id := secToClause[pr.Clause]; id != "" {
			citations = append(citations, models.PolicyCitation{ClauseID: id, Label: "§" + pr.Clause})
		}
		rule := models.PolicyRule{
			ProjectID: src.ProjectID, SourceID: src.ID, SnapshotID: snap.ID,
			RuleKey: pr.RuleKey, Name: pr.Name, Status: status, Severity: severity,
			AgentScope: input.Body.AgentIDs,
			Config:     config, SourceCitations: citations,
		}
		if err := ps.CreatePolicyRule(&rule); err != nil {
			return nil, mapPolicyErr(err)
		}
		out.Body.Rules = append(out.Body.Rules, rule)
	}
	return out, nil
}

// ─── change-impact analysis (Increment 3) ────────────────────────────

// ClauseChange is one clause's delta between two snapshots.
type ClauseChange struct {
	Section  string `json:"section"`
	Heading  string `json:"heading,omitempty"`
	Change   string `json:"change"` // added | removed | modified | unchanged
	Material bool   `json:"material"`
}

// AffectedTest is a test case impacted by a changed clause (via its scenario_tags).
type AffectedTest struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Tags      []string `json:"tags,omitempty"`
	ViaClause string   `json:"via_clause,omitempty"`
}

type PolicyImpactInput struct {
	ID   string `path:"id" doc:"Policy source id"`
	Body struct {
		FromSnapshotID string `json:"from_snapshot_id" doc:"Baseline snapshot"`
		ToSnapshotID   string `json:"to_snapshot_id" doc:"New snapshot"`
	}
}
type PolicyImpactOutput struct {
	Body struct {
		ClauseChanges []ClauseChange      `json:"clause_changes"`
		AffectedRules []models.PolicyRule `json:"affected_rules"`
		AffectedTests []AffectedTest      `json:"affected_tests"`
		Summary       struct {
			MaterialChanges  int `json:"material_changes"`
			EditorialChanges int `json:"editorial_changes"`
			AffectedRules    int `json:"affected_rules"`
			AffectedTests    int `json:"affected_tests"`
		} `json:"summary"`
	}
}

// PolicyImpact diffs two snapshots and walks changed clauses → affected rules →
// affected tests. This is the automated version of the Track A hand-wired demo:
// change a clause, get exactly what to retest.
func (s *Server) PolicyImpact(ctx context.Context, input *PolicyImpactInput) (*PolicyImpactOutput, error) {
	ps, err := s.policyStore()
	if err != nil {
		return nil, err
	}
	src, err := ps.GetPolicySource(input.ID)
	if err != nil {
		return nil, mapPolicyErr(err)
	}
	fromClauses, err := ps.ListPolicyClauses(input.Body.FromSnapshotID)
	if err != nil {
		return nil, mapPolicyErr(err)
	}
	toClauses, err := ps.ListPolicyClauses(input.Body.ToSnapshotID)
	if err != nil {
		return nil, mapPolicyErr(err)
	}

	changes, changedSecs := diffClauses(sectionMap(fromClauses), sectionMap(toClauses))

	out := &PolicyImpactOutput{}
	out.Body.ClauseChanges = changes
	for _, c := range changes {
		if c.Change == "unchanged" {
			continue
		}
		if c.Material {
			out.Body.Summary.MaterialChanges++
		} else {
			out.Body.Summary.EditorialChanges++
		}
	}

	// Affected rules: those whose enforced clause section changed materially.
	affectedRuleKeys := map[string]bool{}
	if rules, rerr := ps.ListPolicyRules(src.ProjectID); rerr == nil {
		for _, r := range rules {
			sec, _ := r.Config["clause"].(string)
			if sec != "" && changedSecs[sec] {
				out.Body.AffectedRules = append(out.Body.AffectedRules, r)
				if r.RuleKey != "" {
					affectedRuleKeys[r.RuleKey] = true
				}
			}
		}
	}
	out.Body.Summary.AffectedRules = len(out.Body.AffectedRules)

	// Affected tests: test cases whose scenario_tags reference a changed clause
	// (or an affected rule). Best-effort — needs the Agent QA store.
	if qa, qerr := s.agentQA(); qerr == nil {
		if cases, cerr := qa.svc.Store().ListAgentTestCases(src.ProjectID); cerr == nil {
			for _, tc := range cases {
				via := ""
				for _, sec := range sectionsFromTags(tc.ScenarioTags) {
					if changedSecs[sec] {
						via = sec
						break
					}
				}
				if via == "" {
					for _, key := range ruleKeysFromTags(tc.ScenarioTags) {
						if affectedRuleKeys[key] {
							via = "rule:" + key
							break
						}
					}
				}
				if via != "" {
					out.Body.AffectedTests = append(out.Body.AffectedTests, AffectedTest{
						ID: tc.ID, Name: tc.Name, Tags: tc.ScenarioTags, ViaClause: via,
					})
				}
			}
		}
	}
	out.Body.Summary.AffectedTests = len(out.Body.AffectedTests)
	return out, nil
}

func sectionMap(clauses []models.PolicyClause) map[string]models.PolicyClause {
	m := map[string]models.PolicyClause{}
	for _, c := range clauses {
		if c.Locator != nil {
			if sec, ok := c.Locator["section"].(string); ok && sec != "" {
				m[sec] = c
			}
		}
	}
	return m
}

var wsRe = regexp.MustCompile(`\s+`)
var punctRe = regexp.MustCompile(`[^\w\s]`)

// normalizeClause collapses whitespace/case/punctuation so a modification that
// only touches formatting reads as editorial, not material.
func normalizeClause(s string) string {
	s = strings.ToLower(s)
	s = punctRe.ReplaceAllString(s, "")
	s = wsRe.ReplaceAllString(s, " ")
	return strings.TrimSpace(s)
}

func diffClauses(from, to map[string]models.PolicyClause) ([]ClauseChange, map[string]bool) {
	changed := map[string]bool{}
	secs := map[string]bool{}
	for k := range from {
		secs[k] = true
	}
	for k := range to {
		secs[k] = true
	}
	ordered := make([]string, 0, len(secs))
	for k := range secs {
		ordered = append(ordered, k)
	}
	sort.Strings(ordered)

	var out []ClauseChange
	for _, sec := range ordered {
		f, okF := from[sec]
		t, okT := to[sec]
		switch {
		case okF && !okT:
			out = append(out, ClauseChange{Section: sec, Heading: f.Heading, Change: "removed", Material: true})
			changed[sec] = true
		case !okF && okT:
			out = append(out, ClauseChange{Section: sec, Heading: t.Heading, Change: "added", Material: true})
			changed[sec] = true
		default:
			if f.Text == t.Text {
				out = append(out, ClauseChange{Section: sec, Heading: t.Heading, Change: "unchanged", Material: false})
			} else if normalizeClause(f.Text) == normalizeClause(t.Text) {
				out = append(out, ClauseChange{Section: sec, Heading: t.Heading, Change: "modified", Material: false}) // editorial
			} else {
				out = append(out, ClauseChange{Section: sec, Heading: t.Heading, Change: "modified", Material: true})
				changed[sec] = true
			}
		}
	}
	return out, changed
}

var tagSectionRe = regexp.MustCompile(`\d+(?:\.\d+)*`)

// sectionsFromTags pulls the numeric section out of any `clause:` scenario tag,
// tolerating both `clause:4.2` and Track A's `clause:clause-4.2`.
func sectionsFromTags(tags []string) []string {
	var out []string
	for _, t := range tags {
		if strings.HasPrefix(t, "clause:") {
			if sec := tagSectionRe.FindString(t); sec != "" {
				out = append(out, sec)
			}
		}
	}
	return out
}

func ruleKeysFromTags(tags []string) []string {
	var out []string
	for _, t := range tags {
		if strings.HasPrefix(t, "rule:") {
			out = append(out, strings.TrimPrefix(t, "rule:"))
		}
	}
	return out
}

// ─── clause splitter ─────────────────────────────────────────────────

// A heading line: markdown (#..), a § marker, "Section/Clause/Article N", or a
// leading "4.2 " numbered heading. Increment 2's compiler does the real clause
// understanding; this just gives it addressable, locator-tagged units.
var headingRe = regexp.MustCompile(`^\s*(#{1,6}\s+|§\s*|(?i:section|clause|article)\s+\d|\d+(?:\.\d+)+\s+)`)
var sectionNumRe = regexp.MustCompile(`\d+(?:\.\d+)*`)

func splitClauses(snapshotID, content string) []models.PolicyClause {
	var clauses []models.PolicyClause
	var cur *models.PolicyClause
	ord := 0
	flush := func() {
		if cur != nil && (strings.TrimSpace(cur.Text) != "" || cur.Heading != "") {
			cur.Text = strings.TrimSpace(cur.Text)
			clauses = append(clauses, *cur)
		}
	}
	for _, ln := range strings.Split(content, "\n") {
		if headingRe.MatchString(ln) {
			flush()
			ord++
			heading := strings.TrimSpace(strings.TrimLeft(ln, "# \t"))
			loc := map[string]interface{}{}
			if sec := sectionNumRe.FindString(ln); sec != "" {
				loc["section"] = sec
			}
			cur = &models.PolicyClause{SnapshotID: snapshotID, Ordinal: ord, Heading: heading, Locator: loc}
			continue
		}
		if cur == nil {
			ord++
			cur = &models.PolicyClause{SnapshotID: snapshotID, Ordinal: ord, Locator: map[string]interface{}{}}
		}
		cur.Text += ln + "\n"
	}
	flush()
	// No headings at all → the whole document is one clause.
	if len(clauses) == 0 && strings.TrimSpace(content) != "" {
		clauses = append(clauses, models.PolicyClause{
			SnapshotID: snapshotID, Ordinal: 1, Text: strings.TrimSpace(content), Locator: map[string]interface{}{},
		})
	}
	return clauses
}
