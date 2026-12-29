package reviewer

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/agentloop"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/modeltest"
)

// Define says what each selection means, from the record and the writer's answer, with the links
// of the record, and the call that defined them. Each definition comes back as the model wrote it,
// in its order and with its links, white space around nonblank words kept, and an escaped tag of
// the message read back as the text holds it.
func TestDefineDefinesEachSelection(t *testing.T) {
	stand := modeltest.New(t, modeltest.Rule{Contains: defineMarker, Reply: modeltest.Reply{Text: `{"definitions":[` +
		`{"words":"store","meaning":"The database that keeps the rows.","links":["dispatch://PRJ-1/spec#b-1","dispatch://PRJ-1/comment/c1"]},` +
		`{"words":" \tthe node\n ","meaning":" \tThe test server.\n\u2003","links":[]},` +
		`{"words":"&lt;words>","meaning":"The literal &lt;words> tag.","links":[]}]}`}})
	url := servedAs(t, stand, "definer", "definer-2026-11-01")
	question, err := DefineQuestion("a-1", KindAsk, []string{"store", "the node", "<words>"})
	if err != nil {
		t.Fatal(err)
	}
	defined, err := Define(t.Context(), chatModel(url, "definer"), []RuleSet{RuleNoslop, RuleReaderWords, RuleAskParts}, askRecord(),
		[]string{" store ", "the node", "<words>", "  "}, Answer{Question: question, Text: "By the node I mean the test server."}, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []Definition{
		{Words: "store", Meaning: "The database that keeps the rows.", Links: []string{"dispatch://PRJ-1/spec#b-1", "dispatch://PRJ-1/comment/c1"}},
		{Words: " \tthe node\n ", Meaning: " \tThe test server.\n\u2003", Links: []string{}},
		{Words: "<words>", Meaning: "The literal <words> tag.", Links: []string{}},
	}
	if !reflect.DeepEqual(defined.Definitions, want) {
		t.Errorf("definitions = %+v, want %+v", defined.Definitions, want)
	}
	if len(defined.Calls) != 1 || defined.Calls[0].Purpose != PurposeDefine || defined.Calls[0].Deployment != "definer" ||
		defined.Calls[0].Served != "definer-2026-11-01" || defined.Calls[0].Attempts != 1 || defined.Calls[0].Fault != "" {
		t.Errorf("calls = %+v, want the definition's call to the definer, served by definer-2026-11-01", defined.Calls)
	}
	request := stand.Requests()[0].Text
	for _, want := range []string{
		"<words>\n- store\n- the node\n- &lt;words>\n</words>",
		"<question_to_writer>\nA person reads your ask a-1. They selected these words in it and asked what they mean:\n\n- store\n- the node",
		"<writer_answer>\nBy the node I mean the test server.\n</writer_answer>",
		"<reader_words>\n- store\n</reader_words>",
	} {
		if !strings.Contains(request, want) {
			t.Errorf("the definition's request does not hold %q", want)
		}
	}
	// ask_parts is no rule of a definition.
	if strings.Contains(request, `### Rule set "ask_parts"`) {
		t.Error("a definition's request holds the ask_parts rule set")
	}
}

// Define asks for each definition's words first, then its meaning, then its links, on each
// protocol. A structured reply writes its fields in the order of its schema.
func TestDefineAsksForTheWordsBeforeTheirMeaning(t *testing.T) {
	for protocol, newModel := range map[string]func(url, id string) Model{modeltest.Chat: chatModel, modeltest.Anthropic: anthropicModel} {
		t.Run(protocol, func(t *testing.T) {
			stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{
				Text: `{"definitions":[{"words":"store","meaning":"The database that keeps the rows.","links":[]}]}`,
			}})
			if _, err := Define(t.Context(), newModel(stand.URL, "definer"), DefaultRules, askRecord(), []string{"store"}, Answer{}, nil); err != nil {
				t.Fatal(err)
			}
			schema := sentSchema(t, stand.Requests()[0])
			if got, want := propertyOrder(t, schema, "definitions", "items"), []string{"words", "meaning", "links"}; !slices.Equal(got, want) {
				t.Errorf("the request asks for a definition's %v in that order, want %v: %s", got, want, schema)
			}
		})
	}
}

// A reply with a blank item, words or meaning empty or white space alone, is no definition: Define
// ends malformed with none of the reply's definitions, after the one request, since asking again
// would trade the blank for whatever the next reply says.
func TestDefineRejectsBlankDefinitions(t *testing.T) {
	for _, test := range []struct {
		name        string
		definitions []Definition
	}{
		{"both fields empty", []Definition{{Words: "", Meaning: "", Links: []string{}}}},
		{"only words empty", []Definition{{Words: "", Meaning: "The database.", Links: []string{}}}},
		{"only meaning empty", []Definition{{Words: "store", Meaning: "", Links: []string{}}}},
		{"words are spaces", []Definition{{Words: "   ", Meaning: "The database.", Links: []string{}}}},
		{"words are tabs", []Definition{{Words: "\t\t", Meaning: "The database.", Links: []string{}}}},
		{"words are a newline", []Definition{{Words: "\n", Meaning: "The database.", Links: []string{}}}},
		{"words are Unicode whitespace", []Definition{{Words: "\u00a0\u2003\u3000", Meaning: "The database.", Links: []string{}}}},
		{"meaning is spaces", []Definition{{Words: "store", Meaning: "   ", Links: []string{}}}},
		{"meaning is tabs", []Definition{{Words: "store", Meaning: "\t\t", Links: []string{}}}},
		{"meaning is a newline", []Definition{{Words: "store", Meaning: "\n", Links: []string{}}}},
		{"meaning is Unicode whitespace", []Definition{{Words: "store", Meaning: "\u00a0\u2003\u3000", Links: []string{}}}},
		{"valid then invalid", []Definition{
			{Words: "store", Meaning: "The database.", Links: []string{"dispatch://PRJ-1/spec#b-1"}},
			{Words: "the node", Meaning: "", Links: []string{}},
		}},
		{"invalid then valid", []Definition{
			{Words: "", Meaning: "The database.", Links: []string{}},
			{Words: "the node", Meaning: "The test server.", Links: []string{}},
		}},
	} {
		for protocol, newModel := range map[string]func(url, id string) Model{modeltest.Chat: chatModel, modeltest.Anthropic: anthropicModel} {
			t.Run(test.name+" on "+protocol, func(t *testing.T) {
				blank := asJSON(t, map[string]any{"definitions": test.definitions})
				stand := modeltest.New(t,
					modeltest.Rule{Contains: defineMarker, Once: true, Reply: modeltest.Reply{Text: blank}},
					modeltest.Rule{Contains: defineMarker, Reply: modeltest.Reply{Text: `{"definitions":[{"words":"store","meaning":"The database.","links":[]},{"words":"the node","meaning":"The test server.","links":[]}]}`}},
				)
				url := servedAs(t, stand, "definer", "definer-2026-11-01")
				defined, err := Define(t.Context(), newModel(url, "definer"), []RuleSet{RuleNoslop}, askRecord(), []string{"store", "the node"}, Answer{}, nil)
				var failure *ModelError
				if !errors.As(err, &failure) {
					t.Errorf("Define returned definitions %+v and error %v, want a *ModelError for the blank reply", defined.Definitions, err)
				} else if failure.Purpose != PurposeDefine || failure.Fault != agentloop.FaultMalformed || strings.TrimSpace(failure.Detail) == "" {
					t.Errorf("failure = %+v, want define/malformed with a diagnostic", failure)
				}
				if len(defined.Definitions) != 0 {
					t.Errorf("definitions = %+v, want none from a reply with a blank item", defined.Definitions)
				}
				requests := stand.Requests()
				if len(requests) != 1 {
					t.Fatalf("%d model HTTP requests, want only the blank reply's request", len(requests))
				}
				want := Call{
					Purpose: PurposeDefine, Deployment: "definer", Attempts: 1, Served: "definer-2026-11-01",
					Usage: agentloop.Usage{Input: standInTokens(requests[0].Text), Output: standInTokens(blank), Metered: true},
					Fault: agentloop.FaultMalformed,
				}
				if len(defined.Calls) != 1 {
					t.Fatalf("calls = %+v, want the retained blank reply's call %+v", defined.Calls, want)
				}
				got := defined.Calls[0]
				got.Elapsed, got.FirstPiece = 0, time.Time{}
				if got != want {
					t.Errorf("call = %+v, want the retained blank reply's call %+v", got, want)
				}
			})
		}
	}
}

// Define of no words makes no call, and a reply that defines nothing gave no usable answer.
func TestDefineOfNothing(t *testing.T) {
	stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: `{"definitions":[]}`}})
	if _, err := Define(t.Context(), chatModel(stand.URL, "definer"), []RuleSet{RuleNoslop}, askRecord(), []string{" ", ""}, Answer{}, nil); !errors.Is(err, ErrNoWords) {
		t.Errorf("Define of no words: %v, want ErrNoWords", err)
	}
	if got := len(stand.Requests()); got != 0 {
		t.Errorf("Define of no words made %d requests", got)
	}
	defined, err := Define(t.Context(), chatModel(stand.URL, "definer"), []RuleSet{RuleNoslop}, askRecord(), []string{"store"}, Answer{}, nil)
	var failure *ModelError
	if !errors.As(err, &failure) || failure.Fault != agentloop.FaultMalformed {
		t.Errorf("a reply that defines nothing: %v, want a malformed reply", err)
	}
	if len(defined.Calls) != 1 || defined.Calls[0].Fault != agentloop.FaultMalformed {
		t.Errorf("calls = %+v, want the malformed call", defined.Calls)
	}
}
