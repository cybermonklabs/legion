package changeplan

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

const (
	answerAsk = "PUT /api/v2/asks/{id}/state state=answered"
	readAsk   = "GET /api/v2/asks/{id}"
	askID     = "6f1f6f1e-0000-4000-8000-000000000a02"
	askPath   = "/api/v2/asks/" + askID
	askOpen   = `{"id":"` + askID + `","question":"Is the column order saved for each person?","edited_at":null,"answer":null,` +
		`"options":[{"label":"For each person"},{"label":"The same for everyone"}]}`
)

func askCatalogue(t *testing.T, copied goingapi.Copied) goingapi.Catalogue {
	t.Helper()
	catalogue, err := goingapi.New([]goingapi.Operation{
		{Name: readAsk, Method: "GET", Pattern: "/api/v2/asks/{id}", Group: "asks", Description: "Read one ask."},
		{Name: answerAsk, Method: "PUT", Pattern: "/api/v2/asks/{id}/state", Group: "asks", Description: "Answer an ask.", Own: goingapi.OwnAnswer, Row: "Answer",
			Picks: map[string]any{"state": "answered"}, Words: map[string]string{"text": "answer"}, Copied: copied,
			Body: json.RawMessage(`{"type":"object","required":["state","expected_edited_at"],"properties":{"state":{"type":"string"},` +
				`"selected":{"type":["array","null"],"items":{"type":"string"}},"text":{"type":["string","null"]},"expected_edited_at":{},"expected_answer_at":{},` +
				`"actor":{"type":["object","null"]}}}`)},
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return catalogue
}

func askCopied() goingapi.Copied {
	return goingapi.Copied{Read: readAsk, Members: map[string]string{"expected_edited_at": "edited_at", "expected_answer_at": "answer.at"},
		Options: "selected", Labels: "options.label", Rest: "text"}
}

func TestAnAnswerToAnAskTakesItsRevisionFromTheAskAndItsOptionFromTheWords(t *testing.T) {
	t.Parallel()
	edited := `{"id":"` + askID + `","question":"Is the column order saved for each person?","edited_at":"2026-11-19T10:00:00Z",` +
		`"answer":{"at":"2026-11-20T09:00:00Z","selected":["The same for everyone"]},"options":[{"label":"For each person"},{"label":"The same for everyone"}]}`
	free := `{"id":"` + askID + `","question":"Which night suits the restore drill?","edited_at":null,"answer":null,"options":[]}`
	for _, tc := range []struct {
		name   string
		record string
		option string
		rest   bool
		prose  string
		want   string
		wrote  int
	}{
		{"an option alone", askOpen, "option:1", false, `{"text":"for each person"}`,
			`PUT asks/` + askID + `/state {"expected_answer_at":null,"expected_edited_at":null,"selected":["For each person"],"state":"answered"}`, 0},
		{"an option and words of the answer's own", askOpen, "option:2", true, `{"text":"but only on weekdays"}`,
			`PUT asks/` + askID + `/state {"expected_answer_at":null,"expected_edited_at":null,"selected":["The same for everyone"],"state":"answered","text":"but only on weekdays"}`, 1},
		{"a change of an answer to an edited ask", edited, "option:1", false, "",
			`PUT asks/` + askID + `/state {"expected_answer_at":"2026-11-20T09:00:00Z","expected_edited_at":"2026-11-19T10:00:00Z","selected":["For each person"],"state":"answered"}`, 0},
		{"an ask with no options", free, "", false, `{"text":"Thursday night"}`,
			`PUT asks/` + askID + `/state {"expected_answer_at":null,"expected_edited_at":null,"state":"answered","text":"Thursday night"}`, 1},
		{"no option and no words of an answer", askOpen, none, false, `{}`, "", 1},
		{"an option named by its place", askOpen, "option:2", false, `{"text":"the second one"}`,
			`PUT asks/` + askID + `/state {"expected_answer_at":null,"expected_edited_at":null,"selected":["The same for everyone"],"state":"answered"}`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := hearing(scripted{
				choices: map[string]string{"route": answerAsk, "path:id": askID, copiedOption: tc.option},
				yes:     map[string]bool{copiedRest: tc.rest},
				reads:   map[string]string{askPath: tc.record},
				notes:   &[]string{},
			}, tc.prose)
			outcome, err := PlanChosen(t.Context(), source, Request{Words: "answer the ask " + askID + ": for each person", Project: "DEMO"}, askCatalogue(t, askCopied()))
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			if outcome.Proposal != nil {
				for _, change := range outcome.Proposal.Changes {
					got = append(got, shownCall(t, change))
				}
			}
			switch {
			case tc.want == "" && (outcome.Proposal != nil || outcome.Question == ""):
				t.Fatalf("plan = %s, want a question to the person, as the words give no answer", got)
			case tc.want != "" && !slices.Equal(got, []string{tc.want}):
				t.Fatalf("plan = %s %q, want %s", got, outcome.Question, tc.want)
			}
			if len(*source.wrote) != tc.wrote {
				t.Errorf("the writer wrote %d times, want %d: the answer's words are written only when the words give more than an option", len(*source.wrote), tc.wrote)
			}
			for _, asked := range *source.asked {
				for id := range asked {
					if strings.HasSuffix(id, "selected") || strings.HasSuffix(id, "expected_edited_at") || strings.HasSuffix(id, "expected_answer_at") {
						t.Errorf("the decisions asked %s, which the write copies from the ask", id)
					}
				}
			}
			if !slices.Contains(*source.notes, "Read "+askPath) {
				t.Errorf("notes = %q, want the read of the ask", *source.notes)
			}
			placed := false
			for _, asked := range *source.asked {
				if question, held := asked[copiedOption]; held {
					placed = strings.Contains(string(question.Criteria), "Option 2 of 2: “The same for everyone”.") &&
						strings.Contains(question.Instructions, `"the second one"`) && strings.Contains(question.Instructions, `"yes"`)
				}
			}
			if placed != (tc.record != free) {
				t.Errorf("the choice of an option names each option's place and the loose words that choose it: %v, want %v", placed, tc.record != free)
			}
		})
	}
}

func TestACopiedReadIsOneTheCatalogueHoldsOfARecordTheWritesPathNames(t *testing.T) {
	t.Parallel()
	for name, copied := range map[string]goingapi.Copied{
		"no such read":             {Read: "GET /api/v2/asks/{id}/thread", Members: map[string]string{"expected_edited_at": "edited_at"}},
		"options with no labels":   {Read: readAsk, Options: "selected"},
		"members with no read":     {Members: map[string]string{"expected_edited_at": "edited_at"}},
		"a read of another record": {Read: "GET /api/v2/issues/{key}", Members: map[string]string{"expected_edited_at": "edited_at"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := goingapi.New([]goingapi.Operation{
				{Name: readAsk, Method: "GET", Pattern: "/api/v2/asks/{id}", Group: "asks"},
				{Name: "GET /api/v2/issues/{key}", Method: "GET", Pattern: "/api/v2/issues/{key}", Group: "issues"},
				{Name: answerAsk, Method: "PUT", Pattern: "/api/v2/asks/{id}/state", Group: "asks", Copied: copied},
			}, nil, nil)
			if err == nil {
				t.Fatalf("the catalogue took %+v", copied)
			}
		})
	}
}
