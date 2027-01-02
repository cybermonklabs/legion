package hostedci

import (
	"encoding/json"
	"errors"
	"testing"
)

var exampleScope = Scope{Repository: "example-org/example-repo", Workflow: ".github/workflows/envoy.yaml", Branch: "main", Event: "workflow_dispatch"}

func exampleReceipt(censusID string, requestIDs ...string) map[string]any {
	listing := func(runs ...any) map[string]any {
		if runs == nil {
			runs = []any{}
		}
		return map[string]any{"count": len(runs), "runs": runs}
	}
	active := map[string]any{"id": 30000005, "run_attempt": 1, "status": "in_progress", "path": ".github/workflows/envoy.yaml"}
	ids := make([]any, len(requestIDs))
	for i, id := range requestIDs {
		ids[i] = id
	}
	return map[string]any{
		"version":       1,
		"census_id":     censusID,
		"request_ids":   ids,
		"scope":         map[string]any{"repository": exampleScope.Repository, "workflow": exampleScope.Workflow, "branch": "main", "event": "workflow_dispatch"},
		"started_at":    "2026-12-30T10:00:00Z",
		"finished_at":   "2026-12-30T10:00:03Z",
		"history_start": "2026-12-30T04:00:00Z",
		"listings": map[string]any{
			"history": listing(active), "requested": listing(), "pending": listing(), "queued": listing(),
			"waiting": listing(), "in_progress": listing(active),
		},
		"attempt_reads": []any{map[string]any{"lane": "history", "attempts": map[string]any{"30000005": 1}, "active": []any{"30000005"}, "completed": map[string]any{}}},
	}
}

func receiptBytes(t *testing.T, receipt map[string]any) []byte {
	t.Helper()
	raw, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestValidateReceiptAdmitsTheContractsReceipt(t *testing.T) {
	t.Parallel()
	census := Census{ID: "census-1", Scope: exampleScope}
	if err := ValidateReceipt(receiptBytes(t, exampleReceipt("census-1", "request-b", "request-a")), census, []string{"request-a", "request-b"}); err != nil {
		t.Fatalf("ValidateReceipt = %v", err)
	}
}

func TestValidateReceiptRefusesEachBrokenReceipt(t *testing.T) {
	t.Parallel()
	census := Census{ID: "census-1", Scope: exampleScope}
	members := []string{"request-a", "request-b"}
	broken := func(change func(r map[string]any)) []byte {
		receipt := exampleReceipt("census-1", "request-a", "request-b")
		change(receipt)
		return receiptBytes(t, receipt)
	}
	listings := func(r map[string]any) map[string]any { return r["listings"].(map[string]any) }
	for name, body := range map[string][]byte{
		"not JSON":                      []byte("{"),
		"an array":                      []byte("[]"),
		"version 2":                     broken(func(r map[string]any) { r["version"] = 2 }),
		"version as text":               broken(func(r map[string]any) { r["version"] = "1" }),
		"version 1.5":                   broken(func(r map[string]any) { r["version"] = 1.5 }),
		"no version":                    broken(func(r map[string]any) { delete(r, "version") }),
		"another census":                broken(func(r map[string]any) { r["census_id"] = "census-2" }),
		"a request left out":            broken(func(r map[string]any) { r["request_ids"] = []any{"request-a"} }),
		"a request added":               broken(func(r map[string]any) { r["request_ids"] = []any{"request-a", "request-b", "request-c"} }),
		"a request named twice":         broken(func(r map[string]any) { r["request_ids"] = []any{"request-a", "request-b", "request-b"} }),
		"another repository":            broken(func(r map[string]any) { r["scope"].(map[string]any)["repository"] = "example-org/other-repo" }),
		"another workflow":              broken(func(r map[string]any) { r["scope"].(map[string]any)["workflow"] = ".github/workflows/runbook.yaml" }),
		"another branch":                broken(func(r map[string]any) { r["scope"].(map[string]any)["branch"] = "release" }),
		"another event":                 broken(func(r map[string]any) { r["scope"].(map[string]any)["event"] = "push" }),
		"no scope":                      broken(func(r map[string]any) { delete(r, "scope") }),
		"a start after the finish":      broken(func(r map[string]any) { r["started_at"] = "2026-12-30T10:00:04Z" }),
		"a start that is no time":       broken(func(r map[string]any) { r["started_at"] = "yesterday" }),
		"no finish":                     broken(func(r map[string]any) { delete(r, "finished_at") }),
		"no history start":              broken(func(r map[string]any) { delete(r, "history_start") }),
		"a missing listing":             broken(func(r map[string]any) { delete(listings(r), "waiting") }),
		"an extra listing":              broken(func(r map[string]any) { listings(r)["completed"] = map[string]any{"count": 0, "runs": []any{}} }),
		"a count that is not the rows":  broken(func(r map[string]any) { listings(r)["history"].(map[string]any)["count"] = 2 }),
		"a listing with no runs":        broken(func(r map[string]any) { delete(listings(r)["queued"].(map[string]any), "runs") }),
		"a listing whose runs are null": broken(func(r map[string]any) { listings(r)["queued"].(map[string]any)["runs"] = nil }),
		"a listing with no count":       broken(func(r map[string]any) { delete(listings(r)["queued"].(map[string]any), "count") }),
		"attempt reads as an object":    broken(func(r map[string]any) { r["attempt_reads"] = map[string]any{} }),
		"no attempt reads":              broken(func(r map[string]any) { delete(r, "attempt_reads") }),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := ValidateReceipt(body, census, members)
			var refusal *ReceiptError
			if !errors.As(err, &refusal) {
				t.Fatalf("ValidateReceipt = %v, want a *ReceiptError", err)
			}
		})
	}
}

func TestCanonicalReceiptIsTheSameForTheSameDataInAnyLayout(t *testing.T) {
	t.Parallel()
	first, firstSum, err := CanonicalReceipt([]byte(`{"b": 1, "a": [1, 2.50, {"y": true, "x": null}], "big": 12345678901234567890}`))
	if err != nil {
		t.Fatal(err)
	}
	second, secondSum, err := CanonicalReceipt([]byte(`{"big":12345678901234567890,"a":[1,2.50,{"x":null,"y":true}],"b":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if string(first) != string(second) || firstSum != secondSum {
		t.Fatalf("CanonicalReceipt gives %s (%s) and %s (%s), want one form", first, firstSum, second, secondSum)
	}
	_, otherSum, err := CanonicalReceipt([]byte(`{"big":12345678901234567891,"a":[1,2.50,{"x":null,"y":true}],"b":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if otherSum == firstSum {
		t.Fatal("CanonicalReceipt gives two receipts that differ in one digit the same sum")
	}
}
