package services

import "testing"

func dlgNode(id string, inDialog interface{}) map[string]interface{} {
	n := map[string]interface{}{"id": id}
	if inDialog != nil {
		n["inDialog"] = inDialog
	}
	return n
}

func TestSplitInDialogNodes(t *testing.T) {
	nodes := []map[string]interface{}{
		dlgNode("1", nil),
		dlgNode("2", true),
		dlgNode("3", false),
		dlgNode("4", true),
		dlgNode("5", "true"), // wrong type — must not count as in-dialog
	}
	inDlg, rest := splitInDialogNodes(nodes)
	if len(inDlg) != 2 || inDlg[0]["id"] != "2" || inDlg[1]["id"] != "4" {
		t.Fatalf("inDlg: want ids [2 4], got %v", inDlg)
	}
	if len(rest) != 3 || rest[0]["id"] != "1" || rest[1]["id"] != "3" || rest[2]["id"] != "5" {
		t.Fatalf("rest: want ids [1 3 5], got %v", rest)
	}
}

func TestSplitInDialogNodesEmpty(t *testing.T) {
	inDlg, rest := splitInDialogNodes(nil)
	if len(inDlg) != 0 || len(rest) != 0 {
		t.Fatalf("nil input: want empty splits, got %v / %v", inDlg, rest)
	}
}

// Verifier response schemas must carry the exact fields their parsers read —
// the Gemini structured-output path returns ONLY schema fields, so a missing
// property silently zeroes the parsed value (the bug that vetoed every goal
// completion via the 0.7 confidence gate).
func TestVerifierGeminiSchemas(t *testing.T) {
	goal := goalVerificationGeminiResponseSchema()
	gp := goal["properties"].(map[string]interface{})
	for _, f := range []string{"completed", "confidence", "evidence", "reason"} {
		if _, ok := gp[f]; !ok {
			t.Errorf("goal verification schema missing %q", f)
		}
	}
	step := stepVerificationGeminiResponseSchema()
	sp := step["properties"].(map[string]interface{})
	for _, f := range []string{"success", "reason", "failure_type"} {
		if _, ok := sp[f]; !ok {
			t.Errorf("step verification schema missing %q", f)
		}
	}
}
