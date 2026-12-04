package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

// TestTheCaptureRecordsTheAskBlocksStatesAndTheRequirementsTextSizes holds the writes capture to
// what writes.json gains (dispatch://INFRA-7290/artifact/facts-contract-md §6), against a stub of
// production: a text target's asks, one for each entry of its text read's asks member in document
// order, each its state (none for a block no ask indexes), the length of its selection and whether
// it has an answer's words and an answerer; and each coverage requirement's text_bytes, the byte
// length of its text (bytes, not runes), 0 for an empty one. None of production's words, logins,
// keys or ids enters the file. Its negative control is a text read production refuses, which
// fails the capture naming the document's placeholder and never its id.
func TestTheCaptureRecordsTheAskBlocksStatesAndTheRequirementsTextSizes(t *testing.T) {
	t.Parallel()
	const (
		document = "0f0e0d0c-0b0a-4909-8807-060504030201"
		refused  = "a7f00000-1111-4222-8333-444455556666"
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/artifacts/" + document + "/versions/4", "/api/v1/artifacts/" + refused + "/versions/2":
			fmt.Fprint(w, `{"markdown":"Some words of production.\n"}`)
		case "/api/v1/artifacts/" + document + "/text":
			fmt.Fprint(w, `{"markdown":"Some words of production.\n","unsettled":false,"version":4,"asks":[
				{"block_id":"ship","state":"answered","answered_by":"someone","answered_at":"2026-11-02T10:00:00Z","selected":["Ship","Hold"],"answer":"Ship it on Monday."},
				{"block_id":"wait","state":"answered","answered_by":"someone","answered_at":"2026-11-02T10:00:00Z","selected":[]},
				{"block_id":"drop","state":"resolved"},
				{"block_id":"later","state":"open"},
				{"block_id":"unopened"}]}`)
		case "/api/v1/artifacts/" + refused + "/text":
			http.Error(w, `{"code":"INTERNAL"}`, http.StatusInternalServerError)
		case "/api/v1/issues/ZZTOP-418/coverage":
			fmt.Fprint(w, `{"has_plan":true,"requirements":[
				{"block_id":"login","text":"The login holds a session.","checks":2,"plan_tasks":1},
				{"block_id":"empty","text":"","checks":0,"plan_tasks":0},
				{"block_id":"accents","text":"Café ünïcode","checks":1,"plan_tasks":0}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := &captureRun{base: srv.URL, token: "token", client: srv.Client(), pace: time.NewTicker(time.Millisecond),
		ph: &placeholders{Issues: map[string]string{"ZZTOP-418": "PRJA-1"}}, skipped: map[string]int{}}
	defer c.pace.Stop()
	ctx := context.Background()

	captured, err := c.captureDocument(ctx, document, "doc-1", "issue", "PRJA-1", 4)
	if err != nil {
		t.Fatal(err)
	}
	wantAsks := []writesAsk{
		{State: "answered", Selected: 2, Answer: true, AnsweredBy: true},
		{State: "answered", Selected: 0, Answer: false, AnsweredBy: true},
		{State: "resolved"},
		{State: "open"},
		{},
	}
	if !reflect.DeepEqual(captured.Asks, wantAsks) {
		t.Errorf("the capture records the asks %+v, want %+v", captured.Asks, wantAsks)
	}
	writes := writesFile{Documents: []writesDocument{captured}}
	if err := c.captureCoverage(ctx, []string{"ZZTOP-418"}, &writes); err != nil {
		t.Fatal(err)
	}
	// "Café ünïcode" is 12 runes in 15 bytes.
	wantRequirements := []writesRequirement{{Checks: 2, PlanTasks: 1, TextBytes: 26}, {}, {Checks: 1, TextBytes: 15}}
	if len(writes.Coverage) != 1 || !reflect.DeepEqual(writes.Coverage[0].Requirements, wantRequirements) {
		t.Fatalf("the capture records the coverage %+v, want the requirements %+v", writes.Coverage, wantRequirements)
	}
	raw, err := json.Marshal(writes)
	if err != nil {
		t.Fatal(err)
	}
	for _, held := range []string{
		`"asks":[{"state":"answered","selected":2,"answer":true,"answered_by":true},`,
		`{"state":"","selected":0,"answer":false,"answered_by":false}]`,
		`{"checks":2,"plan_tasks":1,"text_bytes":26}`,
	} {
		if !strings.Contains(string(raw), held) {
			t.Errorf("writes.json holds no %s:\n%s", held, raw)
		}
	}
	for _, production := range []string{"someone", "Ship", "Monday", "login", "session", "Café", "ZZTOP", document, "ship", "unopened"} {
		if strings.Contains(string(raw), production) {
			t.Errorf("writes.json holds production's %q:\n%s", production, raw)
		}
	}

	_, err = c.captureDocument(ctx, refused, "doc-9", "issue", "PRJA-1", 2)
	if err == nil || !strings.Contains(err.Error(), "doc-9") || strings.Contains(err.Error(), refused) {
		t.Fatalf("the capture of a text read production refuses = %v, want a failure naming doc-9 and not its id", err)
	}
	t.Logf("negative control, a text read production refuses: %v", err)
}
