package goingplan

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/going/agentwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingrun"
)

func TestPlanArgumentReferencesKeepRenumberedAndResolvedBytes(t *testing.T) {
	t.Parallel()
	fixture := &planFixture{steps: []StatusStep{{Issue: "DSP-1", Status: "in_progress"}, {Issue: "DSP-3", ParentBefore: "DSP-1", Status: "in_progress"}}}
	proposal := agentwire.PlanProposal{Changes: []agentwire.PlanChange{
		change(issueUpdate, `{"issue":"DSP-1","status":"in_progress","include_children":true}`),
		change(issueCreate, `{"project":"DSP","title":"Parent"}`),
		change(issueCreate, `{"project":"DSP","title":"Child","parent":"$01","blocked_by":["DSP-17","$01"]}`, 1),
	}}
	plan, err := Build(t.Context(), goingrun.Run{ID: "run", Mode: "ask"}, proposal, fixture)
	if err != nil {
		t.Fatal(err)
	}
	row := plan.Rows[3]
	want := `{"blocked_by":["DSP-17","$2"],"parent":"$2","project":"DSP","title":"Child"}`
	if string(row.Arguments) != want {
		t.Fatalf("renumbered = %s; want %s", row.Arguments, want)
	}
	resolved, err := ResolveCreates(row, map[int]string{2: "DSP-8"})
	if err != nil {
		t.Fatal(err)
	}
	want = `{"blocked_by":["DSP-17","DSP-8"],"parent":"DSP-8","project":"DSP","title":"Child"}`
	if string(resolved.Arguments) != want {
		t.Fatalf("resolved = %s; want %s", resolved.Arguments, want)
	}
	row.Arguments = json.RawMessage(`{"needs":["DSP-17","$2"],"parent":"$2","project":"DSP","title":"Child"}`)
	if resolved, err = ResolveCreates(row, map[int]string{2: "DSP-8"}); err != nil || string(resolved.Arguments) != want {
		t.Fatalf("resolved from a row kept with needs = %s, %v; want %s", resolved.Arguments, err, want)
	}
	edited, err := editRow(e3Row("dispatch_issue_blocker_add", `{"issue":"DSP-17","needs":["DSP-8"]}`), map[string]json.RawMessage{"needs": json.RawMessage(`["DSP-7"]`)}, nil)
	if want := `{"blocked_by":["DSP-7"],"issue":"DSP-17"}`; err != nil || string(edited.Arguments) != want {
		t.Fatalf("edited from a row kept with needs = %s, %v; want %s", edited.Arguments, err, want)
	}
	both := map[string]json.RawMessage{"needs": json.RawMessage(`["DSP-2"]`), "blocked_by": json.RawMessage(`["DSP-3"]`)}
	if _, err := editRow(e3Row("dispatch_issue_blocker_add", `{"issue":"DSP-17","blocked_by":["DSP-8"]}`), both, nil); err == nil || err.Error() != `"blocked_by" and "needs" name one field of this row` {
		t.Fatalf("an edit that names the blockers by both words: %v", err)
	}
	if _, err := editRow(e3Row(issueUpdate, `{"issue":"DSP-17","labels":["kept"]}`), map[string]json.RawMessage{"labels": json.RawMessage(`[["$0"]]`)}, nil); err == nil || err.Error() != `"labels" cannot set a new symbolic dependency in a review` {
		t.Fatalf("nested symbolic edit: %v", err)
	}
}

func TestProposedArgumentValuesKeepDeltaBytes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ tool, input, body, after string }{
		{issueUpdate, `{"issue":"DSP-17","labels_add":["kept","urgent","urgent"],"advances":["delivery"],"external_links":["https://example.test/new"],"before":"DSP-8"}`, `{"advances":["delivery"],"advances_revision":81,"expected_sequence":73,"external_links":[{"url":"https://example.test/held","kind":"pull_request"},{"url":"https://example.test/new"}],"labels_add":["kept","urgent","urgent"],"rank":{"before":"DSP-8"}}`, `{"advances":{"ids":["delivery"]},"external_links":[{"url":"https://example.test/held","kind":"pull_request"},{"url":"https://example.test/new"}],"labels":["kept","urgent"],"rank":{"before":"DSP-8"}}`},
		{"dispatch_issue_blocker_add", `{"issue":"DSP-17","blocked_by":["DSP-8","DSP-7"]}`, `{"needs_add":["DSP-8","DSP-7"]}`, `{"blocked_by":["DSP-5","DSP-8","DSP-7"]}`},
		{"dispatch_issue_blocker_remove", `{"issue":"DSP-17","blocked_by":["DSP-7"]}`, `{"needs_remove":["DSP-7"]}`, `{"blocked_by":["DSP-5"]}`},
		{"dispatch_claim", `{"issue":"DSP-17","release":false}`, `{}`, `{"kind":"user","id":"owner@example.test"}`},
	} {
		row := e3Row(tc.tool, tc.input)
		calls, err := Translate(e3Context(t), newE3Lookups(t, e3ReadFixtures()), row)
		if err != nil {
			t.Fatal(err)
		}
		if len(calls) != 1 || string(calls[0].Body) != tc.body {
			t.Fatalf("%s: calls = %+v; want %s", tc.input, calls, tc.body)
		}
		shown, err := Observe(e3Context(t), newE3Lookups(t, e3ReadFixtures()), row, nil)
		if err != nil {
			t.Fatal(err)
		}
		if string(shown.After) != tc.after {
			t.Fatalf("%s: after = %s; want %s", tc.input, shown.After, tc.after)
		}
	}
}

func TestArgumentDecoderKeepsSyntaxAndDepthRefusals(t *testing.T) {
	t.Parallel()
	for _, input := range []string{`null`, `[]`, `{`, `{"a":[1,]}`, `{"a":}`, `{} true`, `{"a":` + strings.Repeat("[", 11000) + "0" + strings.Repeat("]", 11000) + "}"} {
		if _, err := decodeArguments(json.RawMessage(input)); err == nil || err.Error() != "arguments must be one JSON object" {
			t.Errorf("input length %d: %v", len(input), err)
		}
	}
}
