//go:build testhooks

package changeplan

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going"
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
	later := `{"id":"` + askID + `","question":"May the nightly backup start at 03:00?","edited_at":null,"answer":null,` +
		`"options":[{"label":"Yes, start at 03:00"},{"label":"No, keep 02:00"}]}`
	for _, tc := range []struct {
		name   string
		record string
		option string
		rest   bool
		says   string
		prose  string
		want   string
		wrote  int
	}{
		{"an option alone", askOpen, "option:1", false, "", `{"text":"for each person"}`,
			`PUT asks/` + askID + `/state {"expected_answer_at":null,"expected_edited_at":null,"selected":["For each person"],"state":"answered"}`, 0},
		{"an option and words of the answer's own", askOpen, "option:2", true, copiedWhole + "2", `{"text":"but only on weekdays"}`,
			`PUT asks/` + askID + `/state {"expected_answer_at":null,"expected_edited_at":null,"selected":["The same for everyone"],"state":"answered","text":"but only on weekdays"}`, 1},
		{"a change of an answer to an edited ask", edited, "option:1", false, "", "",
			`PUT asks/` + askID + `/state {"expected_answer_at":"2026-11-20T09:00:00Z","expected_edited_at":"2026-11-19T10:00:00Z","selected":["For each person"],"state":"answered"}`, 0},
		{"an ask with no options", free, "", false, "", `{"text":"Thursday night"}`,
			`PUT asks/` + askID + `/state {"expected_answer_at":null,"expected_edited_at":null,"state":"answered","text":"Thursday night"}`, 1},
		{"no option and no words of an answer", askOpen, none, false, "", `{}`, "", 1},
		{"an option named by its place", askOpen, "option:2", false, "", `{"text":"the second one"}`,
			`PUT asks/` + askID + `/state {"expected_answer_at":null,"expected_edited_at":null,"selected":["The same for everyone"],"state":"answered"}`, 0},
		{"a yes alone", later, "option:1", false, "", `{"text":"yes"}`,
			`PUT asks/` + askID + `/state {"expected_answer_at":null,"expected_edited_at":null,"selected":["Yes, start at 03:00"],"state":"answered"}`, 0},
		{"a yes that says the rest of its option and adds a limit", later, "option:1", true, copiedWhole + "1", `{"text":"but only on weekdays"}`,
			`PUT asks/` + askID + `/state {"expected_answer_at":null,"expected_edited_at":null,"selected":["Yes, start at 03:00"],"state":"answered","text":"but only on weekdays"}`, 1},
		{"a yes whose own words take the place of the rest of its option", later, "option:1", true, "", `{"text":"Yes, but only on weekdays; keep 02:00 on weekends."}`,
			`PUT asks/` + askID + `/state {"expected_answer_at":null,"expected_edited_at":null,"state":"answered","text":"Yes, but only on weekdays; keep 02:00 on weekends."}`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := hearing(scripted{
				choices: map[string]string{"route": answerAsk, "path:id": askID, copiedOption: tc.option},
				yes:     map[string]bool{copiedRest: tc.rest, tc.says: tc.says != ""},
				reads:   map[string]string{askPath: tc.record},
				notes:   &[]string{},
			}, tc.prose)
			outcome, err := PlanChosen(t.Context(), source, Request{Words: "answer the ask " + askID + ": for each person", Page: going.Page{Project: "DEMO"}}, askCatalogue(t, askCopied()))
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
			if !slices.Contains(*source.notes, "Read one ask") {
				t.Errorf("notes = %q, want the read of the ask", *source.notes)
			}
			placed := false
			for _, asked := range *source.asked {
				if question, held := asked[copiedOption]; held {
					second := "The same for everyone"
					if tc.record == later {
						second = "No, keep 02:00"
					}
					placed = strings.Contains(string(question.Criteria), "Option 2 of 2: “"+second+"”.") &&
						strings.Contains(question.Instructions, `"the second one"`) && strings.Contains(question.Instructions, `"yes"`)
				}
			}
			if placed != (tc.record != free) {
				t.Errorf("the choice of an option names each option's place and the loose words that choose it: %v, want %v", placed, tc.record != free)
			}
			if tc.record == later {
				whole := ""
				for _, asked := range *source.asked {
					if question, held := asked[copiedWhole+"1"]; held {
						whole = question.Instructions
					}
				}
				if !strings.Contains(whole, "its first word “Yes”: does it also say “start at 03:00”?") {
					t.Errorf("the question whether the words say all of option 1 reads %q, want its first word and its rest named", whole)
				}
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

func TestAnUpdateThatChangesNoMemberAsksWhatShouldChange(t *testing.T) {
	t.Parallel()
	const commentID = "6f1f6f1e-0000-4000-8000-0000000c0001"
	catalogue, err := goingapi.New([]goingapi.Operation{
		{Name: readAsk, Method: "GET", Pattern: "/api/v2/asks/{id}", Group: "asks", Description: "Read one ask."},
		{Name: "PATCH /api/v2/asks/{id}", Method: "PATCH", Pattern: "/api/v2/asks/{id}", Group: "asks", Description: "Edit the question or the options of an ask.", Row: "Change",
			Body: json.RawMessage(`{"type":"object","properties":{"question":{"type":"string","minLength":1},"options":{"type":["array","null"],"items":{"type":"string"}}}}`)},
		{Name: "GET /api/v2/comments/{id}", Method: "GET", Pattern: "/api/v2/comments/{id}", Group: "comments", Description: "Read one comment."},
		{Name: "PATCH /api/v2/comments/{id}", Method: "PATCH", Pattern: "/api/v2/comments/{id}", Group: "comments", Description: "Edit the words of a comment.", Row: "Edit",
			Body: json.RawMessage(`{"type":"object","properties":{"body":{"type":"string","minLength":1}}}`)},
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		route   string
		id      string
		member  string
		prose   string
		touched bool
		want    string
	}{
		{"an ask edit that names no member", "PATCH /api/v2/asks/{id}", askID, "question", `{"question":"Is the column order kept for each person?"}`, false, ""},
		{"an ask edit with its question", "PATCH /api/v2/asks/{id}", askID, "question", `{"question":"Is the column order kept for each person?"}`, true,
			`PATCH asks/` + askID + ` {"question":"Is the column order kept for each person?"}`},
		{"a comment edit that names no member", "PATCH /api/v2/comments/{id}", commentID, "body", `{"body":"The freeze ends on Nov 23."}`, false, ""},
		{"a comment edit with its words", "PATCH /api/v2/comments/{id}", commentID, "body", `{"body":"The freeze ends on Nov 23."}`, true,
			`PATCH comments/` + commentID + ` {"body":"The freeze ends on Nov 23."}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := hearing(scripted{
				choices: map[string]string{"route": tc.route, "path:id": tc.id},
				yes:     map[string]bool{"touch:" + tc.member: tc.touched},
				notes:   &[]string{},
			}, tc.prose)
			outcome, err := PlanChosen(t.Context(), source, Request{Words: "change " + tc.id, Page: going.Page{Project: "DEMO"}}, catalogue)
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
			case tc.want == "" && (outcome.Proposal != nil || !strings.HasPrefix(outcome.Question, "I found nothing to change in ")):
				t.Fatalf("plan = %s %q, want the question what should change, as no member changes", got, outcome.Question)
			case tc.want != "" && !slices.Equal(got, []string{tc.want}):
				t.Fatalf("plan = %s %q, want %s", got, outcome.Question, tc.want)
			}
		})
	}
}

func TestAReplyOnAnAskTakesTheIssuesOnlyAskOrItsOnlyOpenOneAndElseAsksWhichAsk(t *testing.T) {
	t.Parallel()
	const reply = "POST /api/v2/issues/{key}/comments"
	const said = "Production waits until the freeze ends on Nov 23."
	catalogue, err := goingapi.New([]goingapi.Operation{
		{Name: reply, Method: "POST", Pattern: "/api/v2/issues/{key}/comments", Group: "issues", Description: "Comment on an issue.", Row: "Comment on",
			Records: map[string]string{"ask_id": issueAsksList},
			Body:    json.RawMessage(`{"type":"object","required":["body"],"properties":{"body":{"type":"string","minLength":1},"ask_id":{"type":["string","null"]}}}`)},
		{Name: issueAsksList, Method: "GET", Pattern: "/api/v2/issues/{key}/asks", Group: "issues", Description: "List an issue's asks.",
			Of: "/api/v2/asks/{id}", Noun: "ask", Label: "question",
			Answer: json.RawMessage(`{"type":"object","properties":{"items":{"type":"array","items":{"type":"object","required":["id","question","state"],` +
				`"properties":{"id":{"type":"string"},"question":{"type":"string"},"state":{"type":"string"}}}}}}`)},
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	cert := `{"id":"a05","question":"May I rotate the production certificates tonight?","state":"open"}`
	answered := `{"id":"a04","question":"Are requirements numbered from 1?","state":"answered"}`
	other := `{"id":"a06","question":"Is a cut table a fail?","state":"open"}`
	threaded := `POST OPS-9/comments {"ask_id":"a05","body":"` + said + `"}`
	const named = "reply on the cert ask that production waits until the freeze ends on Nov 23"
	const bare = "reply on the ask that production waits until the freeze ends on Nov 23"
	const colon = "reply on the ask: production waits until the freeze ends on Nov 23"
	for _, tc := range []struct {
		name, words string
		asks        string
		chosen      string
		fits        float64
		want        string
	}{
		{"the issue's only ask, which the words describe", named, `{"items":[` + cert + `]}`, none, 0.85, threaded},
		{"the issue's only open ask, which the words describe", named, `{"items":[` + answered + `,` + cert + `]}`, none, 0.85, threaded},
		{"the issue's only ask, which the words name nothing of, with no fits question", bare, `{"items":[` + cert + `]}`, none, 0.05, threaded},
		{"the issue's only ask, the reply to it behind a colon, with no fits question", colon, `{"items":[` + cert + `]}`, none, 0.05, threaded},
		{"two open asks the words do not tell apart", named, `{"items":[` + other + `,` + cert + `]}`, none, 0.85, ""},
		{"the issue's only ask, which does not fit what the words say", named, `{"items":[` + cert + `]}`, none, 0.05, ""},
		{"the issue's only open ask, which does not fit what the words say", named, `{"items":[` + answered + `,` + cert + `]}`, none, 0.05, ""},
		{"the issue's only ask, which the ask question chooses but which the words clearly do not fit", named, `{"items":[` + cert + `]}`, "a05", 0.05, ""},
		{"the issue's only ask, which the ask question chooses and the words do not clearly deny", named, `{"items":[` + cert + `]}`, "a05", 0.45, threaded},
		{"the issue's only ask, which the words do not clearly fit and the ask question does not choose", named, `{"items":[` + cert + `]}`, none, 0.45, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			notes := &[]string{}
			source := hearing(scripted{
				issues:  map[string]Issue{"OPS-9": {Key: "OPS-9", Project: "OPS", Title: "Rotate the certificates"}},
				choices: map[string]string{"route": reply, "path:key": "OPS-9", "value:ask_id": tc.chosen},
				scores:  map[string]float64{"fits:value:ask_id": tc.fits},
				yes:     map[string]bool{"touch:ask_id": true},
				reads:   map[string]string{"/api/v2/issues/OPS-9/asks": tc.asks},
				notes:   notes,
			}, `{"body":"`+said+`"}`)
			request := Request{Words: tc.words, Page: going.Page{Project: "OPS", Issue: "OPS-9", Path: "/issues/OPS-9"}}
			outcome, err := PlanChosen(t.Context(), source, request, catalogue)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			if outcome.Proposal != nil {
				for _, change := range outcome.Proposal.Changes {
					got = append(got, shownCall(t, change))
				}
			}
			if !slices.Contains(*notes, "Read the asks of OPS-9") {
				t.Errorf("notes = %q, want the read of the asks in the words a question's read shows", *notes)
			}
			switch {
			case tc.want == "" && (len(got) != 0 || !strings.Contains(outcome.Question, "ask")):
				t.Fatalf("plan = %s %q, want the question which ask, and no comment on the issue beside its asks", got, outcome.Question)
			case tc.want != "" && !slices.Equal(got, []string{tc.want}):
				t.Fatalf("plan = %s %q, want %s", got, outcome.Question, tc.want)
			}
			for _, batch := range *source.asked {
				if _, asked := batch["fits:value:ask_id"]; asked && (tc.words == bare || tc.words == colon) {
					t.Errorf("asked %q, want no fits question where the words name nothing of the ask", batch["fits:value:ask_id"].Instructions)
				}
			}
		})
	}
}

func TestAWriteThatItsRouteWouldRefuseOrThatWouldStateNothingIsAskedAbout(t *testing.T) {
	t.Parallel()
	const accept, commits = "PUT /api/v2/issues/{key}/steps/{id}", "PUT /api/v2/issues/{key}/commit-set"
	words := map[string]string{"repo": "repository", "pull_request": "pull request", "ended_at": "end", "end_commit": "accepted commit", "result": "result"}
	catalogue, err := goingapi.New([]goingapi.Operation{
		{Name: readIssue, Method: "GET", Pattern: "/api/v2/issues/{key}", Group: "issues", Description: "Read an issue."},
		{Name: accept, Method: "PUT", Pattern: "/api/v2/issues/{key}/steps/{id}", Group: "issues", Description: "Record an acceptance.", Row: "Record", Words: words,
			Picks: map[string]any{"role": "acceptance"}, New: "id", Fills: []string{"result"}, Now: map[string]string{"ended_at": "result"}, Together: [][]string{{"repo", "pull_request"}},
			Body: json.RawMessage(`{"type":"object","properties":{"role":{"type":"string"},"result":{"type":["string","null"],"enum":["passed","failed",null]},` +
				`"ended_at":{"type":["string","null"],"format":"date-time"},"repo":{"type":["string","null"]},"pull_request":{"type":["integer","null"]}}}`)},
		{Name: commits, Method: "PUT", Pattern: "/api/v2/issues/{key}/commit-set", Group: "issues", Description: "Record commits.", Row: "Record", Words: words,
			Picks: map[string]any{"role": "acceptance"}, Once: true,
			Body: json.RawMessage(`{"type":"object","properties":{"role":{"type":"string"},"end_commit":{"type":["string","null"]}}}`)},
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, route, prose string
		touched            []string
		unsure             bool
		body, asks         string
	}{
		{"a result", accept, `{}`, nil, false, `{"ended_at":"2027-01-02T08:00:00Z","result":"passed","role":"acceptance"}`, ""},
		{"a result the words do not settle", accept, `{}`, nil, true, "", "Which result should it have: failed or passed?"},
		{"a result with another end", accept, `{}`, []string{"ended_at"}, false, "", "I can only record the moment you ask as its end"},
		{"a pull request with no repository", accept, `{}`, []string{"pull_request"}, false, "", "I have its pull request and not its repository"},
		{"a pull request with its repository", accept, `{"repo":"ferry/timetable"}`, []string{"pull_request", "repo"}, false,
			`{"ended_at":"2027-01-02T08:00:00Z","pull_request":70,"repo":"ferry/timetable","result":"passed","role":"acceptance"}`, ""},
		{"commits with no commit", commits, `{}`, nil, false, "", "I found nothing to change in "},
		{"commits with one", commits, `{"end_commit":"9f2e1c0a"}`, []string{"end_commit"}, false, `{"end_commit":"9f2e1c0a","role":"acceptance"}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := hearing(scripted{
				issues:  map[string]Issue{"DEMO-1": {Key: "DEMO-1", Project: "DEMO", Title: "Login"}},
				choices: map[string]string{"route": tc.route, "path:key": "DEMO-1", "value:result": "passed", "value:pull_request": "70"},
				yes:     map[string]bool{}, notes: &[]string{}, unsure: map[string]bool{"value:result": tc.unsure},
			}, tc.prose)
			for _, member := range tc.touched {
				source.yes["touch:"+member] = true
			}
			outcome, err := PlanChosen(t.Context(), source, Request{Words: "I accept pull request 70 on DEMO-1", Page: going.Page{Issue: "DEMO-1", Project: "DEMO"},
				Now: time.Date(2027, time.January, 2, 8, 0, 0, 0, time.UTC)}, catalogue)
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
			case tc.asks != "" && (len(got) != 0 || !strings.HasPrefix(outcome.Question, tc.asks)):
				t.Fatalf("plan = %s %q, want no change and the question %q", got, outcome.Question, tc.asks)
			case tc.asks == "" && (len(got) != 1 || !strings.HasSuffix(got[0], " "+tc.body)):
				t.Fatalf("plan = %s %q, want one change with the body %s", got, outcome.Question, tc.body)
			}
		})
	}
}
