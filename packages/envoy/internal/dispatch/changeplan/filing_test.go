//go:build testhooks

package changeplan

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
)

func filedOrAsked(t *testing.T, outcome Outcome) string {
	t.Helper()
	if outcome.Proposal == nil {
		return outcome.Question
	}
	if len(outcome.Proposal.Changes) != 1 || outcome.Proposal.Changes[0].Tool != agentwire.ToolDispatch || len(outcome.Proposal.Changes[0].Needs) != 0 {
		t.Fatalf("outcome = %+v, want one call", outcome)
	}
	var call struct {
		Method, Path string
		Body         json.RawMessage
	}
	if err := json.Unmarshal(outcome.Proposal.Changes[0].Arguments, &call); err != nil {
		t.Fatal(err)
	}
	if call.Method != http.MethodPost || call.Path != "/api/v2/issues" {
		t.Fatalf("the call is %s %s, want POST /api/v2/issues", call.Method, call.Path)
	}
	return string(call.Body)
}

func filedSpec(t *testing.T, outcome Outcome) string {
	t.Helper()
	var body struct{ Spec string }
	if err := json.Unmarshal([]byte(filedOrAsked(t, outcome)), &body); err != nil {
		t.Fatal(err)
	}
	return body.Spec
}

func TestAFiledIssueGoesUnderThePagesIssueWhenTheWordsNameNoOtherParent(t *testing.T) {
	t.Parallel()
	const written = `{"title":"Write down the rota","spec":""}`
	const asked = "Which issue should hold the new issue: DEMO-16, DEMO-24 or none?"
	for name, tc := range map[string]struct {
		words   string
		choices map[string]string
		unsure  map[string]bool
		leans   map[string]bool
		want    string
	}{
		"an unsure none keeps the page's issue": {"the rota is nowhere written down",
			map[string]string{"parent:$0": none}, map[string]bool{"parent:$0": true}, nil,
			`{"parent":"DEMO-24","project":"DEMO","title":"Write down the rota"}`},
		"a clear none files it on its own": {"the rota is nowhere written down, as its own issue",
			map[string]string{"parent:$0": none}, nil, map[string]bool{"parent:$0": true},
			`{"project":"DEMO","title":"Write down the rota"}`},
		"an unsure answer to words that name another issue asks": {"the rota is nowhere written down, under DEMO-16",
			map[string]string{"parent:$0": "DEMO-16"}, map[string]bool{"parent:$0": true}, nil, asked},
		"an unsure none to words that name another issue asks": {"the rota is nowhere written down, under DEMO-16",
			map[string]string{"parent:$0": none}, map[string]bool{"parent:$0": true}, nil, asked},
		"a clear other issue holds it": {"the rota is nowhere written down, under DEMO-16",
			map[string]string{"parent:$0": "DEMO-16"}, nil, map[string]bool{"parent:$0": true},
			`{"parent":"DEMO-16","project":"DEMO","title":"Write down the rota"}`},
		"an unsure priority is left unset": {"P1: the rota is nowhere written down",
			map[string]string{"priority:$0": "1"}, map[string]bool{"priority:$0": true}, nil,
			`{"project":"DEMO","title":"Write down the rota"}`},
		"a clear priority is set": {"P1: the rota is nowhere written down",
			map[string]string{"priority:$0": "1"}, nil, map[string]bool{"priority:$0": true},
			`{"priority":1,"project":"DEMO","title":"Write down the rota"}`},
	} {
		source := scripted{issues: board(demo("DEMO-24", nil), demo("DEMO-16", nil)), titles: written,
			choices: tc.choices, unsure: tc.unsure, leans: tc.leans}
		outcome, err := File(t.Context(), source, Request{Words: tc.words, Page: going.Page{Issue: "DEMO-24", Project: "DEMO"}})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := filedOrAsked(t, outcome); got != tc.want {
			t.Errorf("%s: filed or asked %s, want %s", name, got, tc.want)
		}
	}
}

func TestFilingAsksForTheProjectUnlessTheAnswerIsClear(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		unsure, leans map[string]bool
		want          string
	}{
		"an unsure project": {map[string]bool{"project:$0": true}, nil, "Which project should hold the new issue: DEMO or OPS?"},
		"a clear project":   {nil, map[string]bool{"project:$0": true}, `{"project":"OPS","title":"Write down the rota"}`},
	} {
		source := scripted{titles: `{"title":"Write down the rota","spec":""}`,
			choices: map[string]string{"project:$0": "OPS"}, unsure: tc.unsure, leans: tc.leans}
		outcome, err := File(t.Context(), source, Request{Words: "the rota for DEMO or OPS is nowhere written down"})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := filedOrAsked(t, outcome); got != tc.want {
			t.Errorf("%s: filed or asked %s, want %s", name, got, tc.want)
		}
	}
}

func TestWordsThatAreATitleAreFiledAsTheirOwnTitle(t *testing.T) {
	t.Parallel()
	long := "the history tab loads slowly " + strings.Repeat("whenever a project holds a great many runs and many people look at it ", 2)
	for name, tc := range map[string]struct {
		words, written string
		asks           bool
		want           string
	}{
		"a title the writer cut":                  {"Alert: disk use over 90 percent on the backup host", "Disk use over 90 percent on the backup host", false, "Alert: disk use over 90 percent on the backup host"},
		"a title the writer reordered":            {"Export: keep the column order", "Keep the column order: export", false, "Export: keep the column order"},
		"a title the writer copied":               {"Board: card counts in the column headers", "Board: card counts in the column headers", false, "Board: card counts in the column headers"},
		"a request to file":                       {"file a bug: the export button does nothing in safari", "Export button does nothing in Safari", true, "Export button does nothing in Safari"},
		"a sentence the writer said in new words": {"the sextant rota is nowhere written down", "Write down the sextant rota", false, "Write down the sextant rota"},
		"words longer than a title":               {long, "History tab loads slowly for projects with many runs", false, "History tab loads slowly for projects with many runs"},
	} {
		source := scripted{titles: string(encoded(map[string]string{"title": tc.written, "spec": ""})), yes: map[string]bool{fileAsks: tc.asks}}
		outcome, err := File(t.Context(), source, Request{Words: tc.words, Page: going.Page{Project: "DEMO"}})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var body struct{ Title string }
		if err := json.Unmarshal([]byte(filedOrAsked(t, outcome)), &body); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if body.Title != tc.want {
			t.Errorf("%s: filed the title %q, want %q", name, body.Title, tc.want)
		}
	}
}

func TestAWrittenFactThatNeitherTheWordsNorTheRecordsGiveIsNeverFiled(t *testing.T) {
	t.Parallel()
	const (
		words     = "the night watch on DEMO-24 needs 3 more people by Friday, ask ana@example.com"
		paragraph = "The watch changes at 06:00 on the pier."
		ref       = "dispatch://DEMO-24/spec#b-0199e2a0-1111-7000-8000-000000000001"
		title     = "Find 3 more people for the night watch"
		spec      = "The night watch on DEMO-24 needs 3 more people by Friday. Ask ana@example.com.\n\n" +
			"From DEMO-24 (\"Watch rota\"), assigned to Rowan Pike:\n\n> The watch changes at 06:00 on the pier."
		question = "What should the title of the new issue be?"
		leftOut  = "Left out: the spec, which says what neither your words nor the records I read say"
		unsaid   = "Left out: the title I wrote, which says what neither your words nor the records I read say"
	)
	owner := "Rowan Pike"
	page := demo("DEMO-24", func(issue *Issue) { issue.Title, issue.Assignee = "Watch rota", &owner })
	for name, tc := range map[string]struct {
		title, spec string
		asks, keeps bool
		judged      string
	}{
		"what the words and the records say":         {title, spec, false, true, ""},
		"an issue key in the title":                  {"Fix DEMO-999 by 2099-01-01", spec, true, false, ""},
		"a date in the title":                        {"Find 3 more people by Monday", spec, true, false, ""},
		"a person the judgment finds in the title":   {"Mallory needs 3 more people", spec, true, false, "unsaid:title"},
		"a cause the words do not give in the title": {"Fix the night watch after a failed database migration", spec, true, false, ""},
		"an issue key in the spec":                   {title, strings.Replace(spec, "From DEMO-24", "From DEMO-99", 1), false, false, ""},
		"a number in the spec":                       {title, strings.Replace(spec, "needs 3 more", "needs 4 more", 1), false, false, ""},
		"a spelled number in the spec":               {title, spec + "\n\nIt has lacked people for seven weeks.", false, false, ""},
		"a day in the spec":                          {title, strings.Replace(spec, "by Friday", "by Saturday", 1), false, false, ""},
		"a month in the spec":                        {title, spec + "\n\nIt started in March.", false, false, ""},
		"a person inside a sentence of the spec":     {title, strings.Replace(spec, "Ask ana@example.com", "Ask Mallory", 1), false, false, ""},
		"a cause the words do not give in the spec":  {title, spec + "\n\nThe watch was cut by a failed database migration.", false, false, ""},
		"a claim the judgment finds in the spec":     {title, spec + "\n\nAna raised it.", false, false, "unsaid:spec"},
		"an address in the spec":                     {title, strings.Replace(spec, "ana@example.com", "bob@example.com", 1), false, false, ""},
		"a handle in the spec":                       {title, spec + "\n\nCc @mallory.", false, false, ""},
	} {
		var notes []string
		source := scripted{issues: board(page), notes: &notes, yes: map[string]bool{tc.judged: tc.judged != ""},
			titles: string(encoded(map[string]string{"title": tc.title, "spec": tc.spec}))}
		outcome, err := File(t.Context(), source, Request{Words: words, Page: going.Page{Issue: "DEMO-24", Project: "DEMO"},
			Selection: paragraph, Blocks: []string{ref}})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		switch {
		case tc.asks:
			if outcome.Proposal != nil || outcome.Question != question || !slices.Contains(notes, unsaid) {
				t.Errorf("%s: outcome = %+v, notes %q; want the question %q after %q", name, outcome, notes, question, unsaid)
			}
			continue
		case outcome.Proposal == nil:
			t.Errorf("%s: asked %q, want the issue filed", name, outcome.Question)
			continue
		}
		if got := filedOrAsked(t, outcome); !strings.Contains(got, `"title":"`+tc.title+`"`) {
			t.Errorf("%s: create = %s, want the title %q", name, got, tc.title)
		}
		filed := filedSpec(t, outcome)
		if tc.keeps && (filed != tc.spec || slices.Contains(notes, leftOut)) {
			t.Errorf("%s: spec = %q, notes %q; want the written spec kept in the create", name, filed, notes)
		}
		if !tc.keeps && (filed != "" || !slices.Contains(notes, leftOut)) {
			t.Errorf("%s: spec = %q, notes %q; want the spec left out with %q", name, filed, notes, leftOut)
		}
	}
	var notes []string
	source := scripted{issues: board(page), notes: &notes, titles: `{"title":"","spec":""}`}
	outcome, err := File(t.Context(), source, Request{Words: words, Page: going.Page{Issue: "DEMO-24", Project: "DEMO"}})
	if err != nil {
		t.Fatal(err)
	}
	if want := "Wrote no title for the new issue"; outcome.Question != question || !slices.Contains(notes, want) {
		t.Errorf("an empty title: outcome = %+v, notes %q; want the question %q after %q", outcome, notes, question, want)
	}
}

func TestAWordTheInputsDoNotGiveIsFoundAndARestatementIsNot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		said, written string
		want          []string
	}{
		{"file an issue about the rota", "The rota was deleted by a failed database migration.", []string{"deleted", "failed", "database", "migration"}},
		{"the nightly export should say how many rows it wrote", "The nightly export reports how many rows it wrote.", nil},
		{"the sextant rota is nowhere written down", "The sextant rota is not written down anywhere.", nil},
		{"the vault audit has no owner", "Nobody owns the vault audit.", nil},
		{"the login loops on a slow network", "Login loops when the network is slow, as requested.", nil},
	} {
		if got := unsupported(tc.written, tc.said); !slices.Equal(got, tc.want) {
			t.Errorf("unsupported(%q, %q) = %q, want %q", tc.written, tc.said, got, tc.want)
		}
	}
}

func TestAFiledIssueWhoseTitleItsParentAlreadyHasIsPlannedWithANote(t *testing.T) {
	t.Parallel()
	var notes []string
	source := scripted{issues: board(demo("DEMO-24", nil)), notes: &notes, titles: `{"title":"Write down the rota","spec":""}`,
		under:   map[string][]Issue{"DEMO-24": {{Key: "DEMO-30", Project: "DEMO", Title: "Write down the rota"}}},
		choices: map[string]string{"parent:$0": "DEMO-24"}, leans: map[string]bool{"parent:$0": true}}
	outcome, err := File(t.Context(), source, Request{Words: "Write down the rota", Page: going.Page{Issue: "DEMO-24", Project: "DEMO"}})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := filedOrAsked(t, outcome), `{"parent":"DEMO-24","project":"DEMO","title":"Write down the rota"}`; got != want {
		t.Errorf("filed or asked %s, want %s", got, want)
	}
	if note := "Found DEMO-30 under DEMO-24 with the same title"; !slices.Contains(notes, note) {
		t.Errorf("the notes are %q; want %q", notes, note)
	}
}
