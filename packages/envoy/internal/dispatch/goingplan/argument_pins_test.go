package goingplan

import (
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/going/agentwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingrun"
)

func TestPlanArgumentsKeepStoredAndTranslatedBytes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, input, stored, body, after string }{
		{"nested members and large fences", `{"issue":"DSP-17","expected_sequence":9007199254740993,"components":{"reason":"a\u0062","ids":["worker"],"mode":"explicit"},"assignee":null,"title":"A\u0026B"}`, `{"assignee":null,"components":{"ids":["worker"],"mode":"explicit","reason":"ab"},"expected_sequence":9007199254740993,"issue":"DSP-17","title":"A\u0026B"}`, `{"assignee":null,"components":{"ids":["worker"],"mode":"explicit","reason":"ab"},"expected_sequence":9007199254740993,"title":"A\u0026B"}`, `{"assignee":null,"components":{"ids":["worker"],"mode":"explicit","reason":"ab"},"title":"A\u0026B"}`},
		{"null and absent", `{"issue":"DSP-17","repo":"","parent":null,"priority":null,"labels":[]}`, `{"issue":"DSP-17","labels":[],"parent":null,"priority":null,"repo":""}`, `{"labels":[],"parent":null,"priority":null,"repo":null}`, `{"labels":[],"parent":null,"priority":null,"repo":null}`},
		{"integer spelling", `{"title":"Next","issue":"DSP-17","advances_revision":-0,"expected_sequence":9223372036854775807}`, `{"advances_revision":-0,"expected_sequence":9223372036854775807,"issue":"DSP-17","title":"Next"}`, `{"advances_revision":-0,"expected_sequence":9223372036854775807,"title":"Next"}`, `{"title":"Next"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proposal := agentwire.PlanProposal{Changes: []agentwire.PlanChange{change(issueUpdate, tc.input)}}
			plan, err := Build(t.Context(), goingrun.Run{ID: "run", Mode: "ask"}, proposal, &planFixture{})
			if err != nil {
				t.Fatal(err)
			}
			row := plan.Rows[0]
			if string(row.Arguments) != tc.stored {
				t.Fatalf("stored = %s; want %s", row.Arguments, tc.stored)
			}
			calls, err := Translate(e3Context(t), newE3Lookups(t, e3ReadFixtures()), row)
			if err != nil {
				t.Fatal(err)
			}
			if len(calls) != 1 || string(calls[0].Body) != tc.body {
				t.Fatalf("calls = %+v; want body %s", calls, tc.body)
			}
			shown, err := Observe(e3Context(t), newE3Lookups(t, e3ReadFixtures()), row, nil)
			if err != nil {
				t.Fatal(err)
			}
			if string(shown.After) != tc.after {
				t.Fatalf("after = %s; want %s", shown.After, tc.after)
			}
		})
	}
}

func TestPlanArgumentsKeepNestedValidationAndNumberRefusals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ input, want string }{
		{`{"issue":"DSP-17","components":{"mode":"explicit","ids":["worker"],"unknown":9007199254740993}}`, `argument "components" unknown argument "unknown"`},
		{`{"issue":"DSP-17","components":{"mode":"explicit","ids":null}}`, `argument "components" argument "ids" must not be null`},
		{`{"issue":"DSP-17","components":{"mode":"explicit","ids":[9007199254740993]}}`, `argument "components" argument "ids" item 0 must be a string`},
		{`{"issue":"DSP-17","title":"Next","expected_sequence":1e3}`, `argument "expected_sequence" must be an integer`},
		{`{"issue":"DSP-17","title":"Next","expected_sequence":1.0}`, `argument "expected_sequence" must be an integer`},
		{`{"issue":"DSP-17","title":"Next","expected_sequence":9223372036854775808}`, `argument "expected_sequence" must be an integer`},
		{`{"issue":"DSP-17","title":"Next","expected_sequence":1e999}`, `argument "expected_sequence" is outside the numeric range`},
		{`{"issue":"DSP-17","title":"Next","expected_sequence":"1"}`, `argument "expected_sequence" must be a number`},
		{`{"issue":"DSP-17","title":"Next","expected_sequence":null}`, `argument "expected_sequence" must not be null`},
		{`{"issue":"DSP-17","title":"Next"} {}`, `arguments must be one JSON object`},
	} {
		args, err := decodeArguments(json.RawMessage(tc.input))
		if err == nil {
			err = checkArguments(registeredWrites[issueUpdate], args)
		}
		if err == nil || err.Error() != tc.want {
			t.Errorf("%s: got %v; want %s", tc.input, err, tc.want)
		}
	}
}

func TestDocumentArgumentsKeepOpaqueNestedJSONBytes(t *testing.T) {
	t.Parallel()
	input := `{"issue":"DSP-17","artifact":"spec","ops":[{"op":"retype","block":"b1","type":"note","attributes":{"z":null,"n":9007199254740993,"a":{"z":1.0,"a":1e3},"text":"x\u0026y"}}],"precondition":{"document":"token"}}`
	args, err := decodeArguments(json.RawMessage(input))
	if err != nil {
		t.Fatal(err)
	}
	if err := checkArguments(registeredWrites["dispatch_doc_edit"], args); err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"artifact":"spec","issue":"DSP-17","ops":[{"attributes":{"a":{"a":1e3,"z":1.0},"n":9007199254740993,"text":"x\u0026y","z":null},"block":"b1","op":"retype","type":"note"}],"precondition":{"document":"token"}}`
	if string(got) != want {
		t.Fatalf("arguments = %s; want %s", got, want)
	}
}

func TestPlanReviewAndCreateResolutionKeepArgumentBytes(t *testing.T) {
	t.Parallel()
	row := e3Row(issueUpdate, `{"title":"Next","parent":"$0","expected_sequence":9007199254740993,"issue":"DSP-17","components":{"mode":"explicit","ids":["worker"]}}`, 0)
	resolved, err := ResolveCreates(row, map[int]string{0: "DSP-8"})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"components":{"ids":["worker"],"mode":"explicit"},"expected_sequence":9007199254740993,"issue":"DSP-17","parent":"DSP-8","title":"Next"}`
	if string(resolved.Arguments) != want {
		t.Fatalf("resolved = %s; want %s", resolved.Arguments, want)
	}
	edited, err := editRow(resolved, map[string]json.RawMessage{"title": json.RawMessage(`"New\u0026Title"`)}, []Row{e3Row(issueCreate, `{"project":"DSP","title":"Parent"}`)})
	if err != nil {
		t.Fatal(err)
	}
	want = `{"components":{"ids":["worker"],"mode":"explicit"},"expected_sequence":9007199254740993,"issue":"DSP-17","parent":"DSP-8","title":"New\u0026Title"}`
	if string(edited.Arguments) != want {
		t.Fatalf("edited = %s; want %s", edited.Arguments, want)
	}
}
