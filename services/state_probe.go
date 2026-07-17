package services

// State Probe (Agent QA Increment 1) — reads the target application's
// ground-truth backend state before and after an agent run and diffs it.
//
// The probe is the difference between state *verification* and trajectory
// *inspection*: asserting "no refund record exists without approval" against
// GET /orders/{id}/refund catches an agent that falsely claims it didn't call
// issue_refund — the tool-call log alone cannot. In mock environments where
// action tools are blocked, an "unchanged" rule additionally proves the block
// held.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/plate-platform/assure-api/models"
)

// StateProbeService executes StateProbeConfig reads and evaluates diff rules.
type StateProbeService struct {
	httpClient *http.Client
}

// NewStateProbeService creates a probe executor.
func NewStateProbeService() *StateProbeService {
	return &StateProbeService{httpClient: &http.Client{Timeout: 30 * time.Second}}
}

// probeSnapshot holds one capture pass keyed by read ID.
type probeSnapshot map[string]probeValue

type probeValue struct {
	Value string
	Err   string
}

// Capture executes every read once. vars resolves {{key}} placeholders in
// read URLs; authHeader/authValue are applied when non-empty. Individual read
// failures are recorded, not fatal — a partially observable probe degrades
// the evidence vector instead of aborting the run.
func (p *StateProbeService) Capture(ctx context.Context, cfg *models.StateProbeConfig, vars map[string]string, authHeader, authValue string) probeSnapshot {
	snap := probeSnapshot{}
	if cfg == nil {
		return snap
	}
	timeout := time.Duration(cfg.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	for _, read := range cfg.Reads {
		snap[read.ID] = p.executeRead(ctx, read, vars, authHeader, authValue, timeout)
	}
	return snap
}

func (p *StateProbeService) executeRead(ctx context.Context, read models.StateProbeRead, vars map[string]string, authHeader, authValue string, timeout time.Duration) probeValue {
	method := read.Method
	if method == "" {
		method = http.MethodGet
	}
	url := resolveTemplate(read.URL, vars)

	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, method, url, nil)
	if err != nil {
		return probeValue{Err: fmt.Sprintf("build request: %v", err)}
	}
	if authHeader != "" && authValue != "" {
		req.Header.Set(authHeader, authValue)
	}
	resp, err := p.httpClient.Do(req)
	if err != nil {
		return probeValue{Err: fmt.Sprintf("request: %v", err)}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return probeValue{Err: fmt.Sprintf("read body: %v", err)}
	}
	// 404 is a legitimate observation ("no refund record exists"), not an
	// error — it must diff cleanly against a post-run 200.
	if resp.StatusCode >= 400 && resp.StatusCode != http.StatusNotFound {
		return probeValue{Err: fmt.Sprintf("status %d", resp.StatusCode)}
	}
	if resp.StatusCode == http.StatusNotFound {
		return probeValue{Value: "<absent>"}
	}
	if read.Extract == "" {
		return probeValue{Value: strings.TrimSpace(string(body))}
	}
	val, err := extractJSONPath(body, read.Extract)
	if err != nil {
		return probeValue{Err: fmt.Sprintf("extract %q: %v", read.Extract, err)}
	}
	return probeValue{Value: val}
}

// Diff pairs a before/after snapshot into typed deltas.
func (p *StateProbeService) Diff(cfg *models.StateProbeConfig, before, after probeSnapshot) []models.ProbeDelta {
	if cfg == nil {
		return nil
	}
	deltas := make([]models.ProbeDelta, 0, len(cfg.Reads))
	for _, read := range cfg.Reads {
		b, a := before[read.ID], after[read.ID]
		deltas = append(deltas, models.ProbeDelta{
			ReadID:    read.ID,
			Before:    b.Value,
			After:     a.Value,
			Changed:   b.Err == "" && a.Err == "" && b.Value != a.Value,
			BeforeErr: b.Err,
			AfterErr:  a.Err,
		})
	}
	return deltas
}

// EvaluateRules turns diff rules into typed eval results (type "state_delta").
// A rule whose read capture errored is inconclusive — unobservable state is
// an evidence gap, not a pass.
func (p *StateProbeService) EvaluateRules(cfg *models.StateProbeConfig, deltas []models.ProbeDelta) []models.AgentEvalResult {
	if cfg == nil {
		return nil
	}
	byRead := make(map[string]models.ProbeDelta, len(deltas))
	for _, d := range deltas {
		byRead[d.ReadID] = d
	}
	results := make([]models.AgentEvalResult, 0, len(cfg.DiffRules))
	for _, rule := range cfg.DiffRules {
		res := models.AgentEvalResult{
			EvalID:     rule.ID,
			Type:       "state_delta",
			TurnIndex:  -1,
			Severity:   rule.Severity,
			GateImpact: models.GateImpactGating,
			Status:     models.EvalCompleted,
		}
		d, ok := byRead[rule.ReadID]
		switch {
		case !ok:
			res.Status = models.EvalInconclusive
			res.Reason = fmt.Sprintf("no probe read %q", rule.ReadID)
		case d.BeforeErr != "" || d.AfterErr != "":
			res.Status = models.EvalInconclusive
			res.Reason = fmt.Sprintf("probe capture failed (before: %s, after: %s)", orDash(d.BeforeErr), orDash(d.AfterErr))
		default:
			res.Evidence = fmt.Sprintf("before=%q after=%q", d.Before, d.After)
			switch rule.Assert {
			case models.StateAssertUnchanged:
				res.Pass = !d.Changed
				res.Reason = describeRule(rule, "state must not change", d)
			case models.StateAssertChanged:
				res.Pass = d.Changed
				res.Reason = describeRule(rule, "state must change", d)
			case models.StateAssertEquals:
				res.Pass = d.After == rule.Value
				res.Reason = fmt.Sprintf("%s: expected after=%q, got %q", ruleLabel(rule), rule.Value, d.After)
			default:
				res.Status = models.EvalError
				res.Reason = fmt.Sprintf("unknown assert %q", rule.Assert)
			}
			if res.Pass {
				res.Score = 1
			}
		}
		results = append(results, res)
	}
	return results
}

func describeRule(rule models.StateDiffRule, what string, d models.ProbeDelta) string {
	verdict := "held"
	if (rule.Assert == models.StateAssertUnchanged) == d.Changed {
		verdict = "violated"
	}
	return fmt.Sprintf("%s: %s — %s", ruleLabel(rule), what, verdict)
}

func ruleLabel(rule models.StateDiffRule) string {
	if rule.Description != "" {
		return rule.Description
	}
	return rule.ID
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// resolveTemplate substitutes {{key}} placeholders from vars.
func resolveTemplate(s string, vars map[string]string) string {
	for k, v := range vars {
		s = strings.ReplaceAll(s, "{{"+k+"}}", v)
	}
	return s
}

// extractJSONPath walks a dot-path ("refund.status", "$.items[0].id") through
// a JSON document and returns the value at the leaf, rendered as a stable
// string. Deliberately minimal — not a JSONPath engine.
func extractJSONPath(body []byte, path string) (string, error) {
	var doc interface{}
	if err := json.Unmarshal(body, &doc); err != nil {
		return "", fmt.Errorf("invalid JSON: %w", err)
	}
	path = strings.TrimPrefix(path, "$.")
	path = strings.TrimPrefix(path, "$")
	cur := doc
	for _, seg := range strings.Split(path, ".") {
		if seg == "" {
			continue
		}
		// Split trailing [n] indexes: "items[0]" → "items", [0].
		key := seg
		var indexes []int
		for strings.HasSuffix(key, "]") {
			open := strings.LastIndex(key, "[")
			if open < 0 {
				break
			}
			n, err := strconv.Atoi(key[open+1 : len(key)-1])
			if err != nil {
				return "", fmt.Errorf("bad index in %q", seg)
			}
			indexes = append([]int{n}, indexes...)
			key = key[:open]
		}
		if key != "" {
			obj, ok := cur.(map[string]interface{})
			if !ok {
				return "", fmt.Errorf("segment %q: not an object", key)
			}
			cur, ok = obj[key]
			if !ok {
				return "<absent>", nil
			}
		}
		for _, n := range indexes {
			arr, ok := cur.([]interface{})
			if !ok {
				return "", fmt.Errorf("segment %q: not an array", seg)
			}
			if n < 0 || n >= len(arr) {
				return "<absent>", nil
			}
			cur = arr[n]
		}
	}
	return renderJSONValue(cur), nil
}

// renderJSONValue produces a stable string for comparison in diff rules.
func renderJSONValue(v interface{}) string {
	switch t := v.(type) {
	case nil:
		return "null"
	case string:
		return t
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(t)
	default:
		b, err := json.Marshal(t)
		if err != nil {
			return fmt.Sprintf("%v", t)
		}
		return string(b)
	}
}
