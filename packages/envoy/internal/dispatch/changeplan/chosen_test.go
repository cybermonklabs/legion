//go:build testhooks

package changeplan

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

const (
	postComment  = "POST /api/v2/issues/{key}/comments"
	reviewIssue  = "POST /api/v2/issues/{key}/reviews"
	listIssues   = "GET /api/v2/issues"
	listComments = "GET /api/v2/issues/{key}/comments"
	listAsks     = "GET /api/v2/asks"
	commentSaid  = "It shipped on Monday."
	commentRow   = `POST DEMO-1/comments {"body":"` + commentSaid + `"}`
)

func chosenCatalogue(t *testing.T) goingapi.Catalogue {
	t.Helper()
	catalogue, err := goingapi.New([]goingapi.Operation{
		{Name: createIssue, Method: "POST", Pattern: "/api/v2/issues", Group: "issues", Description: "Create an issue.", Kept: goingapi.KeptMade},
		{Name: changeIssue, Method: "PATCH", Pattern: "/api/v2/issues/{key}", Group: "issues", Description: "Change an issue.", Kept: goingapi.KeptFields},
		{Name: listIssues, Method: "GET", Pattern: "/api/v2/issues", Group: "issues", Description: "List issues.", Query: []goingapi.Parameter{{Name: "limit"}}},
		{Name: readIssue, Method: "GET", Pattern: "/api/v2/issues/{key}", Group: "issues", Description: "Read an issue."},
		{Name: listComments, Method: "GET", Pattern: "/api/v2/issues/{key}/comments", Group: "issues", Description: "List an issue's comments.",
			Answer: json.RawMessage(`{"type":"object","properties":{"items":{"type":"array","items":{"$ref":"#/components/schemas/Comment"}}}}`)},
		{Name: listAsks, Method: "GET", Pattern: "/api/v2/asks", Group: "asks", Description: "List asks, filtered.", Records: map[string]string{"issue": listIssues},
			Query: []goingapi.Parameter{
				{Name: "state", Schema: json.RawMessage(`{"type":"string","enum":["open","answered"]}`)},
				{Name: "kind", Schema: json.RawMessage(`{"type":"array","items":{"type":"string","enum":["question","decision"]}}`)},
				{Name: "mine", Schema: json.RawMessage(`{"type":"boolean"}`)},
				{Name: "limit", Schema: json.RawMessage(`{"type":"integer","minimum":1,"maximum":250}`)},
				{Name: "author", Schema: json.RawMessage(`{"type":"string","format":"email"}`)},
				{Name: "issue", Schema: json.RawMessage(`{"type":"string"}`)},
				{Name: "q", Description: "Words the ask holds.", Schema: json.RawMessage(`{"type":"string"}`)},
				{Name: "since", Schema: json.RawMessage(`{"type":"string","format":"date-time"}`)},
			}},
		{Name: postComment, Method: "POST", Pattern: "/api/v2/issues/{key}/comments", Group: "issues", Records: map[string]string{"reply_to": listComments},
			Row: "Comment on", Words: map[string]string{"body": "comment", "reply_to": "in reply to"},
			Description: "Comment on an issue, a quote of one of its documents, or an ask.", Body: json.RawMessage(`{"$ref":"#/components/schemas/CommentInput"}`)},
		{Name: reviewIssue, Method: "POST", Pattern: "/api/v2/issues/{key}/reviews", Group: "issues", Description: "Review an issue's change.", People: []string{"second"}, Row: "Review",
			Body: json.RawMessage(`{"type":"object","required":["verdict"],"properties":{"verdict":{"enum":["approve","reject"],"type":"string"},"urgent":{"type":"boolean"},
			"reviewer":{"type":"string","format":"email"},"second":{"type":"string"},"code":{"type":"string","pattern":"^[A-Z]+$"},"note":{"type":"string"}}}`)},
	}, nil, map[string]json.RawMessage{
		"CommentInput": json.RawMessage(`{"type":"object","properties":{"body":{"type":"string"},"reply_to":{"type":["null","string"]},
			"visibility":{"anyOf":[{"$ref":"#/components/schemas/Visibility"},{"type":"null"}]}}}`),
		"Comment":    json.RawMessage(`{"type":"object","required":["id","kind","body"],"properties":{"id":{"type":"string"},"kind":{"type":"string","enum":["comment"]},"body":{"type":"string"}}}`),
		"Visibility": json.RawMessage(`{"enum":["project","author"],"type":"string"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	return catalogue
}

type heard struct {
	scripted
	asked *[]map[string]agentloop.Question
	prose string
	wrote *[]string
}

func (h heard) Decide(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	*h.asked = append(*h.asked, questions)
	return h.scripted.Decide(ctx, state, questions)
}

func (h heard) Write(ctx context.Context, system, input string) (string, error) {
	if system != fillRules {
		return h.scripted.Write(ctx, system, input)
	}
	*h.wrote = append(*h.wrote, input)
	return h.prose, nil
}

func hearing(source scripted, prose string) heard {
	return heard{scripted: source, asked: &[]map[string]agentloop.Question{}, prose: prose, wrote: &[]string{}}
}

func plannedChosen(t *testing.T, source Source, request Request) (Outcome, []string) {
	t.Helper()
	outcome, err := PlanChosen(t.Context(), source, request, chosenCatalogue(t))
	switch {
	case err != nil:
		return outcome, []string{"error: " + err.Error()}
	case outcome.Proposal == nil:
		return outcome, []string{outcome.Question}
	}
	var changes []string
	for _, change := range outcome.Proposal.Changes {
		changes = append(changes, shownCall(t, change))
	}
	return outcome, changes
}

func commenting(yes ...string) scripted {
	said := map[string]bool{"touch:body": true}
	for _, id := range yes {
		said[id] = true
	}
	return scripted{
		issues:  map[string]Issue{"DEMO-1": {Key: "DEMO-1", Project: "DEMO", Title: "Login"}},
		yes:     said,
		choices: map[string]string{"route": postComment, "path:key": "DEMO-1"},
		notes:   &[]string{},
	}
}

func TestACommentOnThePageIssueIsPlannedAsItsRouteWithTheWordsTheWriterWrote(t *testing.T) {
	t.Parallel()
	source := hearing(commenting(), `{"body":"`+commentSaid+`","visibility":"author","reply_to":"`+strings.Repeat("0", 8)+`"}`)
	outcome, got := plannedChosen(t, source, Request{Words: "comment that it shipped on Monday", Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}})
	if want := []string{commentRow}; !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
	if outcome.Proposal.Summary != "Comment on DEMO-1" {
		t.Errorf("summary = %q, want the row's words and the issue", outcome.Proposal.Summary)
	}
	if len(*source.asked) != 3 {
		t.Fatalf("%d decisions; want the write, the further changes, then the comment's values", len(*source.asked))
	}
	key := (*source.asked)[2]["path:key"]
	if got := offered(t, key); !same(got, "DEMO-1", none) || !strings.Contains(key.Instructions, "Comment on an issue") {
		t.Errorf("the issue choice offers %v and says %q; want the page's issue and none, for the comment", got, key.Instructions)
	}
	if len(*source.wrote) != 1 {
		t.Fatalf("the writer was asked %d times; want once, for the comment's words", len(*source.wrote))
	}
	var input struct {
		Members map[string]string `json:"members"`
		Values  map[string]any    `json:"values"`
	}
	if err := json.Unmarshal([]byte((*source.wrote)[0]), &input); err != nil {
		t.Fatal(err)
	}
	if members := slices.Sorted(maps.Keys(input.Members)); !slices.Equal(members, []string{"body"}) || input.Values["key"] != "DEMO-1" {
		t.Errorf("the writer was asked for %v with %v; want the body alone, of a comment on DEMO-1", members, input.Values)
	}
	if !slices.Contains(*source.notes, "Wrote the comment") {
		t.Errorf("notes = %q; want one that says the writer wrote the comment", *source.notes)
	}
}

func TestAnEnumMemberIsChosenAmongTheValuesItsSchemaAllows(t *testing.T) {
	t.Parallel()
	source := hearing(commenting("touch:visibility"), `{"body":"`+commentSaid+`"}`)
	source.choices["value:visibility"] = "author"
	_, got := plannedChosen(t, source, Request{Words: "comment that it shipped on Monday, for my eyes only", Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}})
	if want := []string{`POST DEMO-1/comments {"body":"` + commentSaid + `","visibility":"author"}`}; !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
	if got := offered(t, (*source.asked)[2]["value:visibility"]); !same(got, "author", "project") {
		t.Errorf("the visibility choice offers %v; want the values its schema allows", got)
	}
	for name, tc := range map[string]struct {
		unsure bool
		want   string
	}{
		"a sure verdict":   {false, `POST DEMO-1/reviews {"urgent":true,"verdict":"reject"}`},
		"an unsure answer": {true, "Which verdict should it have: approve or reject?"},
	} {
		source := hearing(commenting("touch:urgent", "value:urgent"), "")
		source.choices["route"], source.choices["value:verdict"] = reviewIssue, "reject"
		source.unsure = map[string]bool{"value:verdict": tc.unsure}
		if _, got := plannedChosen(t, source, Request{Words: "reject this, urgently", Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}}); !slices.Equal(got, []string{tc.want}) {
			t.Errorf("%s: plan = %s, want %s", name, got, tc.want)
		}
	}
}

func TestAWriteWhoseIssueTheWordsDoNotSettleAsksForIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		words string
		reads map[string]string
		want  string
	}{
		"no issue anywhere":           {"comment that it shipped on Monday", nil, "Which issue do you mean?"},
		"a key the person cannot see": {"comment on DEMO-9 that it shipped on Monday", nil, Unfound("DEMO-9")},
		"an issue the person may read": {"comment on the login issue that it shipped on Monday",
			map[string]string{"/api/v2/issues": `{"items":[{"key":"DEMO-1","title":"Login"},{"key":"DEMO-2","title":"Logo"}]}`}, commentRow},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			source := hearing(commenting(), `{"body":"`+commentSaid+`"}`)
			source.issues, source.reads = nil, tc.reads
			if _, got := plannedChosen(t, source, Request{Words: tc.words, Page: going.Page{Project: "DEMO"}}); !slices.Equal(got, []string{tc.want}) {
				t.Fatalf("plan = %s, want %s", got, tc.want)
			}
			if tc.reads == nil {
				return
			}
			if got := offered(t, (*source.asked)[3]["path:key"]); !same(got, "DEMO-1", "DEMO-2", none) {
				t.Errorf("the issue choice offers %v; want the issues the person may read, and none", got)
			}
		})
	}
}

func TestAnIssueChangeAndACommentArePlannedTogetherInTheOrderChosen(t *testing.T) {
	t.Parallel()
	change := hearing(commenting("op:status", "beyond"), `{"body":"`+commentSaid+`"}`)
	change.choices["route"], change.choices["change:2"], change.choices["status:DEMO-1"] = changeIssue, postComment, "done"
	outcome, got := plannedChosen(t, change, Request{Words: "close this and comment that it shipped on Monday", Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}})
	if want := []string{`PATCH DEMO-1 {"status":"done"}`, commentRow}; !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
	if want := "Change DEMO-1 and comment on DEMO-1"; outcome.Proposal.Summary != want {
		t.Errorf("summary = %q, want %q", outcome.Proposal.Summary, want)
	}
	if slices.ContainsFunc(*change.notes, func(note string) bool { return strings.HasPrefix(note, "Left out: what the request asks") }) {
		t.Errorf("notes = %q; want none that leaves out the comment the plan holds", *change.notes)
	}

	made := hearing(commenting("op:create", "op:block", "described", "others", "wait:DEMO-1:$0"), `{"body":"`+commentSaid+`"}`)
	made.titles, made.choices["change:2"] = `{"issues":[{"title":"Change the schema"}]}`, createIssue
	outcome, got = plannedChosen(t, made, Request{Words: "comment on DEMO-1 that it waits for the schema, and file a schema change that blocks DEMO-1", Page: going.Page{Project: "DEMO"}})
	want := []string{commentRow, `POST issues {"project":"DEMO","title":"Change the schema"}`, `PATCH DEMO-1 {"needs_add":["$1"]}`}
	if !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
	if needs := outcome.Proposal.Changes[2].Needs; !slices.Equal(needs, []int{1}) {
		t.Errorf("the block needs changes %v, want the new issue's, 1", needs)
	}
}

func TestAThirdWriteIsChosenWhenTheWordsAskForOne(t *testing.T) {
	t.Parallel()
	source := hearing(commenting("op:assignee", "this"), `{"body":"`+commentSaid+`"}`)
	source.people = []Person{{Name: "Ana", Email: "ana@example.com"}}
	source.choices["route"], source.choices["value:verdict"], source.choices["assignee:DEMO-1"] = reviewIssue, "approve", "ana@example.com"
	source.choices["change:2"], source.choices["change:3"] = postComment, changeIssue
	_, got := plannedChosen(t, source, Request{Words: "approve this, comment that it shipped on Monday, and assign it to Ana", Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}})
	want := []string{`POST DEMO-1/reviews {"verdict":"approve"}`, commentRow, `PATCH DEMO-1 {"assignee":"ana@example.com"}`}
	if !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s: a row for each of the three writes the words ask for", got, want)
	}
	if ids := slices.Sorted(maps.Keys((*source.asked)[1])); !slices.Equal(ids, []string{"change:2", "change:3", "change:4", furtherID}) {
		t.Fatalf("the second call asks %v; want each change after the first, up to the fourth, and whether the request asks for more", ids)
	}
	third := optionsOf(t, (*source.asked)[1]["change:3"])
	if !strings.HasPrefix(third[reviewIssue], "The write chosen for change 1. ") || strings.HasPrefix(third[postComment], "The write chosen") ||
		strings.HasPrefix(third[changeIssue], "The write chosen") {
		t.Errorf("the third change's choice offers %v; want every write, the first change's named by it", third)
	}
}

func TestAWriteThatCannotBeFilledLeavesOnlyItsOwnRowOut(t *testing.T) {
	t.Parallel()
	source := hearing(commenting(), `{"body":"`+commentSaid+`"}`)
	source.choices["change:2"], source.choices["value:verdict"] = reviewIssue, "reject"
	source.unsure = map[string]bool{"value:verdict": true}
	outcome, got := plannedChosen(t, source, Request{Words: "comment that it shipped on Monday and review it", Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}})
	if want := []string{commentRow}; !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s: the comment's row, without the review it cannot fill", got, want)
	}
	if outcome.Question != "" {
		t.Errorf("the plan also asks %q", outcome.Question)
	}
	want := "Left out: review an issue, as I still need to know: Which verdict should it have: approve or reject?"
	if !slices.Contains(*source.notes, want) {
		t.Errorf("notes = %q, want %q", *source.notes, want)
	}
}

func TestANearEvenFurtherChangeIsAskedBesideTheRowsThePlanHas(t *testing.T) {
	t.Parallel()
	page := going.Page{Issue: "DEMO-1", Project: "DEMO"}
	for _, tc := range []struct {
		name  string
		first string
		odds  map[string]float64
		third map[string]float64
		rows  []string
		asked string
	}{
		{"near even", postComment, map[string]float64{none: 0.45, changeIssue: 0.30, reviewIssue: 0.10}, nil, []string{commentRow},
			"Should I also change an issue or review an issue, or is that all?"},
		{"near even after an issue change", changeIssue, map[string]float64{none: 0.5, postComment: 0.4}, nil, []string{`PATCH DEMO-1 {"status":"done"}`},
			"Should I also comment on an issue, or is that all?"},
		{"nothing more by more than the margin", postComment, map[string]float64{none: 0.6, changeIssue: 0.4}, nil, []string{commentRow}, ""},
		{"a further change by the planner's margin", postComment, map[string]float64{none: 0.2, changeIssue: 0.8}, nil, []string{commentRow, `PATCH DEMO-1 {"status":"done"}`}, ""},
		{"near even before a change that the margin picks", postComment, map[string]float64{none: 0.5, reviewIssue: 0.4}, map[string]float64{none: 0.2, changeIssue: 0.8},
			[]string{commentRow, `PATCH DEMO-1 {"status":"done"}`}, "Should I also review an issue, or is that all?"},
		{"a pick beside an earlier write's share", postComment, map[string]float64{none: 0.3, postComment: 0.3, changeIssue: 0.35}, nil,
			[]string{commentRow, `PATCH DEMO-1 {"status":"done"}`}, ""},
		{"as likely as nothing more", postComment, map[string]float64{none: 0.5, changeIssue: 0.5}, nil, []string{commentRow},
			"Should I also change an issue, or is that all?"},
		{"1.38 times as likely as nothing more", postComment, map[string]float64{none: 0.42, changeIssue: 0.58}, nil, []string{commentRow},
			"Should I also change an issue, or is that all?"},
		{"1.47 times as likely as nothing more", postComment, map[string]float64{none: 0.405, changeIssue: 0.595}, nil, []string{commentRow},
			"Should I also change an issue, or is that all?"},
		{"1.56 times as likely as nothing more", postComment, map[string]float64{none: 0.39, changeIssue: 0.61}, nil,
			[]string{commentRow, `PATCH DEMO-1 {"status":"done"}`}, ""},
		{"three times as likely as nothing more beside a write the plan has", postComment, map[string]float64{none: 0.1, postComment: 0.6, changeIssue: 0.3}, nil,
			[]string{commentRow}, "Should I also change an issue, or is that all?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := hearing(commenting("op:status"), `{"body":"`+commentSaid+`"}`)
			source.choices["route"], source.choices["status:DEMO-1"] = tc.first, "done"
			source.odds = map[string]map[string]float64{"change:2": tc.odds}
			if tc.third != nil {
				source.odds["change:3"] = tc.third
			}
			outcome, got := plannedChosen(t, source, Request{Words: "comment that it shipped on Monday", Page: page})
			if !slices.Equal(got, tc.rows) {
				t.Fatalf("plan = %s, want %s: the rows the plan has stay, whatever it asks beside them", got, tc.rows)
			}
			var noted []string
			for _, note := range *source.notes {
				if question, further := strings.CutPrefix(note, "Left out: a further change, as I still need to know: "); further {
					noted = append(noted, question)
				}
			}
			if want := slices.DeleteFunc([]string{tc.asked}, func(said string) bool { return said == "" }); !slices.Equal(noted, want) || outcome.Question != "" {
				t.Errorf("asked %q beside the plan and %q as its question; want %q beside it: a further change and nothing more near even is asked, not guessed", noted, outcome.Question, want)
			}
		})
	}
}

func TestEveryShareOfAFurtherChangeLikelierThanNothingMoreIsARowOrAQuestion(t *testing.T) {
	t.Parallel()
	for _, earlier := range []float64{0, 0.5} {
		for step := 0; step <= 100; step++ {
			change := float64(step) / 100
			nothing := 1 - change
			odds := map[string]float64{none: nothing * (1 - earlier), changeIssue: change * (1 - earlier)}
			if earlier != 0 {
				odds[postComment] = earlier
			}
			source := hearing(commenting("op:status"), `{"body":"`+commentSaid+`"}`)
			source.choices["route"], source.choices["status:DEMO-1"] = postComment, "done"
			source.odds = map[string]map[string]float64{"change:2": odds}
			outcome, got := plannedChosen(t, source, Request{Words: "comment that it shipped on Monday", Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}})
			row := len(got) == 2
			asked := outcome.Question != "" || slices.ContainsFunc(*source.notes, func(note string) bool { return strings.HasPrefix(note, "Left out: a further change") })
			want := "a row or a question"
			switch {
			case change <= nothing && nothing >= nearEven*change:
				want = "neither"
			case change <= nothing:
				want = "a question"
			}
			if row && asked || want == "neither" && (row || asked) || want == "a question" && (row || !asked) || !row && !asked && want != "neither" {
				t.Errorf("a further change at %.2f, nothing more at %.2f and %.2f for a write the plan has: row %v, asked %v; want %s", change, nothing, earlier, row, asked, want)
			}
		}
	}
}

func TestEachChosenWriteEndsAsARowAQuestionOrALineThatNamesIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		first    string
		second   string
		yes      []string
		rows     []string
		question string
		left     []string
	}{
		{"a write whose fill the words do not settle", postComment, reviewIssue, nil, []string{commentRow}, "",
			[]string{"Left out: review an issue, as I still need to know: Which verdict should it have: approve or reject?"}},
		{"an issue change in which the words change nothing", postComment, changeIssue, nil, []string{commentRow}, "",
			[]string{"Left out: the change of an issue, as I found nothing in the request to change"}},
		{"an issue change with a clear field and an unclear label", postComment, changeIssue, []string{"op:priority", "op:label_add"},
			[]string{commentRow, `PATCH DEMO-1 {"priority":2}`}, "", []string{"Left out: a label, as I still need to know: Which label should I add to DEMO-1?"}},
		{"two writes left out and no row", changeIssue, reviewIssue, []string{"op:label_add"}, nil, "Which label should I add to DEMO-1?",
			[]string{"Left out: review an issue, as I still need to know: Which verdict should it have: approve or reject?"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := hearing(commenting(tc.yes...), `{"body":"`+commentSaid+`"}`)
			source.choices["route"], source.choices["change:2"], source.choices["priority:DEMO-1"] = tc.first, tc.second, "2"
			source.unsure = map[string]bool{"value:verdict": true}
			outcome, got := plannedChosen(t, source, Request{Words: "comment that it shipped on Monday and review it", Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}})
			if outcome.Proposal == nil {
				got = nil
			}
			left := slices.DeleteFunc(slices.Clone(*source.notes), func(note string) bool { return !strings.HasPrefix(note, "Left out:") })
			if !slices.Equal(got, tc.rows) || outcome.Question != tc.question || !slices.Equal(left, tc.left) {
				t.Errorf("rows %s, question %q, lines %q; want %s, %q, %q: each write the chooser picks ends as a row, as the plan's question or as a line that names it",
					got, outcome.Question, left, tc.rows, tc.question, tc.left)
			}
		})
	}
}

func TestWordsThatChooseNoWriteOrOnlyIssueChangesArePlannedAsBefore(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		route string
		yes   map[string]bool
		words string
	}{
		"no write":                {none, map[string]bool{"op:status": true, "beyond": true}, "close DEMO-1 and comment that it shipped"},
		"an issue change":         {changeIssue, map[string]bool{"op:status": true, "beyond": true}, "close DEMO-1 and comment that it shipped"},
		"an issue change in vain": {changeIssue, nil, "make DEMO-1 better"},
		"no write and no change":  {none, nil, "the login issue"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			source := scripted{
				issues:  map[string]Issue{"DEMO-1": {Key: "DEMO-1", Project: "DEMO"}},
				yes:     tc.yes,
				choices: map[string]string{"route": tc.route, "status:DEMO-1": "done"},
				notes:   &[]string{},
			}
			request := Request{Words: tc.words, Page: going.Page{Project: "DEMO"}}
			before := planned(t, source, request)
			noted := slices.Clone(*source.notes)
			*source.notes = nil
			if _, got := plannedChosen(t, source, request); !slices.Equal(got, before) || !slices.Equal(*source.notes, noted) {
				t.Fatalf("plan = %s with notes %q, want %s with %q, as the issue planner plans it alone", got, *source.notes, before, noted)
			}
		})
	}
}

func TestAMembersKindComesFromItsRouteAndSchemaAndNotItsName(t *testing.T) {
	t.Parallel()
	source := hearing(commenting("touch:reply_to"), `{"body":"`+commentSaid+`","reply_to":"c-9"}`)
	source.reads = map[string]string{"/api/v2/issues/DEMO-1/comments": `{"items":[{"id":"c-1","kind":"comment","body":"Is the login done?"},{"id":"c-2","kind":"comment","body":"Ship it"}]}`}
	source.choices["value:reply_to"] = "c-1"
	_, got := plannedChosen(t, source, Request{Words: "answer the question about the login: it shipped on Monday", Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}})
	if want := []string{`POST DEMO-1/comments {"body":"` + commentSaid + `","reply_to":"c-1"}`}; !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
	var reply agentloop.Question
	for _, questions := range *source.asked {
		if question, held := questions["value:reply_to"]; held {
			reply = question
		}
	}
	var shown map[string]string
	if err := json.Unmarshal(reply.Criteria, &shown); err != nil {
		t.Fatal(err)
	}
	if got := offered(t, reply); !same(got, "c-1", "c-2", none) || !strings.Contains(shown["c-1"], "Is the login done?") || !strings.Contains(reply.Instructions, "comment") {
		t.Errorf("the reply choice offers %v (%q) and says %q; want the issue's comments by id, each shown by its body", got, shown["c-1"], reply.Instructions)
	}

	people := []Person{{Name: "Ana", Email: "ana@example.com"}, {Name: "Bo", Email: "bo@example.com"}}
	review := hearing(commenting("touch:reviewer", "touch:second", "touch:code", "touch:note"), `{"note":"Looks right.","code":"ABC","reviewer":"bo@example.com"}`)
	review.choices["route"], review.choices["value:verdict"] = reviewIssue, "approve"
	review.choices["value:reviewer"], review.choices["value:second"] = "ana@example.com", "bo@example.com"
	review.people = people
	_, got = plannedChosen(t, review, Request{Words: "approve this, Ana reviewing with Bo, and note that it looks right", Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}})
	if want := []string{`POST DEMO-1/reviews {"note":"Looks right.","reviewer":"ana@example.com","second":"bo@example.com","verdict":"approve"}`}; !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
	var input struct {
		Members map[string]string `json:"members"`
	}
	if err := json.Unmarshal([]byte((*review.wrote)[0]), &input); err != nil {
		t.Fatal(err)
	}
	if members := slices.Sorted(maps.Keys(input.Members)); !slices.Equal(members, []string{"note"}) {
		t.Errorf("the writer was asked for %v; want the free string alone, not the people or the patterned code", members)
	}
}

func TestAListsQueryIsFilledFromTheSchemaOfEachKeyTheWordsTouch(t *testing.T) {
	t.Parallel()
	source := hearing(scripted{
		yes: map[string]bool{"touch:query:state": true, "touch:query:mine": true, "value:query:mine": true, "touch:query:limit": true,
			"touch:query:author": true, "touch:query:issue": true, "touch:query:q": true},
		choices: map[string]string{"value:query:state": "open", "value:query:limit": "5", "value:query:author": "ana@example.com", "value:query:issue": "DEMO-2"},
		reads:   map[string]string{"/api/v2/issues": `{"items":[{"key":"DEMO-1","title":"Login"},{"key":"DEMO-2","title":"Logo"}]}`},
		people:  []Person{{Name: "Ana", Email: "ana@example.com"}},
		notes:   &[]string{},
	}, `{"query:q":"login","q":"wrong"}`)
	catalogue := chosenCatalogue(t)
	operation, _ := catalogue.Named(listAsks)
	changes, _, err := fillOperations(t.Context(), source, catalogue, operation, Request{Words: "my 5 open asks Ana answered on the logo issue that mention login", Page: going.Page{Project: "DEMO"}})
	if err != nil {
		t.Fatal(err)
	}
	call, err := goingapi.ParseCall(changes[0].Arguments)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]goingapi.QueryValues{"state": {"open"}, "mine": {"true"}, "limit": {"5"}, "author": {"ana@example.com"}, "issue": {"DEMO-2"}, "q": {"login"}}
	if call.Method != "GET" || call.Path != "/api/v2/asks" || !maps.EqualFunc(call.Query, want, slices.Equal) || call.Body != nil {
		t.Fatalf("call = %s %s %v %v, want GET /api/v2/asks %v and no body: each key the words give, and none of the rest", call.Method, call.Path, call.Query, call.Body, want)
	}
	if got := offered(t, (*source.asked)[1]["value:query:issue"]); !same(got, "DEMO-1", "DEMO-2", none) {
		t.Errorf("the issue choice offers %v; want the issues of the read its route names, and none", got)
	}
	var input struct {
		Members map[string]string `json:"members"`
	}
	if err := json.Unmarshal([]byte((*source.wrote)[0]), &input); err != nil {
		t.Fatal(err)
	}
	if members := slices.Sorted(maps.Keys(input.Members)); !slices.Equal(members, []string{"query:q"}) || !strings.Contains(input.Members["query:q"], "Words the ask holds.") {
		t.Errorf("the writer was asked for %v; want the free query key q alone, with its description", input.Members)
	}
}

func TestEveryRowOfAChosenWriteIsPlanned(t *testing.T) {
	t.Parallel()
	source := hearing(documented(specEntry), "")
	source.choices["edit:do:1"], source.choices["edit:do:3"], source.choices["edit:where"] = "change", "change", none
	source.scores = map[string]float64{"edit:several": 1}
	source.titles = `{"blocks":{"2":"The board shows its columns.","4":"Quick to read."},"summary":"Rewords two sentences."}`
	want := []string{
		`POST DEMO-7/comments {"anchor":{"artifact":"a-spec","quote":"The board shows columns."},"body":"Rewords two sentences.","suggestion":{"replace_with":"The board shows its columns."}}`,
		`POST DEMO-7/comments {"anchor":{"artifact":"a-spec","quote":"Fast to read."},"body":"Rewords two sentences.","suggestion":{"replace_with":"Quick to read."}}`,
	}
	if _, got := plannedListed(t, source, Request{Words: "suggest rewording both sentences of the spec of DEMO-7", Page: going.Page{Issue: "DEMO-7", Project: "DEMO"}}); !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want a row for each place of the suggestion: %s", got, want)
	}
}

func TestAStateTheRouteChoseIsKeptWhenTheIssueChangeStandsInForItsWrite(t *testing.T) {
	t.Parallel()
	const issueTodo = "PUT /api/v2/issues/{key}/state state=todo"
	catalogue, err := goingapi.New([]goingapi.Operation{
		{Name: changeIssue, Method: "PATCH", Pattern: "/api/v2/issues/{key}", Group: "issues", Description: "Change an issue.", Kept: goingapi.KeptFields, Row: "Change", Example: "set DEMO-1 to P1",
			Body: json.RawMessage(`{"type":"object","properties":{"status":{"type":["null","string"],"enum":["todo","in_progress","done",null]},"labels_add":{"type":"array","items":{"type":"string"}}}}`)},
		{Name: issueTodo, Method: "PUT", Pattern: "/api/v2/issues/{key}/state", Group: "issues", Description: "Move an issue to a state.",
			Picks: map[string]any{"state": "todo"}, Row: "Set the state of", Example: "put this and its sub-issues back in todo", Same: changeIssue,
			Beyond: []string{"include_children"}, Words: map[string]string{"include_children": "with its sub-issues"}},
		{Name: readIssue, Method: "GET", Pattern: "/api/v2/issues/{key}", Group: "issues", Description: "Read an issue."},
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		odds map[string]map[string]float64
		want []string
	}{
		"the route chose the state":        {map[string]map[string]float64{"change:2": {issueTodo: 1}}, []string{`PATCH DEMO-1 {"status":"todo"}`, `PATCH DEMO-1 {"labels_add":["legion"]}`}},
		"every later change answered none": {nil, []string{`PATCH DEMO-1 {"labels_add":["legion"]}`}},
		"the state came after a change that answered none": {map[string]map[string]float64{
			"change:2": {none: 0.50, changeIssue: 0.27, issueTodo: 0.21},
			"change:3": {issueTodo: 0.67, changeIssue: 0.20, none: 0.13},
			"change:4": {none: 0.48, issueTodo: 0.32, changeIssue: 0.18},
		}, []string{`PATCH DEMO-1 {"status":"todo"}`, `PATCH DEMO-1 {"labels_add":["legion"]}`}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			source := scripted{issues: board(demo("DEMO-1", func(i *Issue) { i.Labels = []string{"backup"} })), labels: []string{"backup", "legion"},
				yes:     map[string]bool{"op:label_add": true},
				choices: map[string]string{"route": changeIssue, "add:DEMO-1": "legion"}, odds: tc.odds}
			outcome, err := PlanChosen(t.Context(), source, Request{Words: "hand this to legion: label legion, P1, todo", Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}}, catalogue)
			var got []string
			switch {
			case err != nil:
				got = []string{"error: " + err.Error()}
			case outcome.Proposal == nil:
				got = []string{outcome.Question}
			default:
				for _, change := range outcome.Proposal.Changes {
					got = append(got, shownCall(t, change))
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("plan = %s, want %s", got, tc.want)
			}
		})
	}
}

const stateTodo = "PUT /api/v2/issues/{key}/state state=todo"

func heldCatalogue(t *testing.T) goingapi.Catalogue {
	t.Helper()
	catalogue, err := goingapi.New([]goingapi.Operation{
		{Name: changeIssue, Method: "PATCH", Pattern: "/api/v2/issues/{key}", Group: "issues", Description: "Change an issue.", Kept: goingapi.KeptFields, Row: "Change",
			Body: json.RawMessage(`{"type":"object","properties":{"status":{"type":["null","string"],"enum":["todo","in_progress","done",null]},"labels_add":{"type":"array","items":{"type":"string"}}}}`)},
		{Name: stateTodo, Method: "PUT", Pattern: "/api/v2/issues/{key}/state", Group: "issues", Description: "Move an issue to a state.", Picks: map[string]any{"state": "todo"},
			Row: "Set the state of", Same: changeIssue, Beyond: []string{"include_children"}, Words: map[string]string{"include_children": "with its sub-issues"}},
		{Name: reviewIssue, Method: "POST", Pattern: "/api/v2/issues/{key}/reviews", Group: "issues", Description: "Review an issue's change.", Row: "Review"},
		{Name: readIssue, Method: "GET", Pattern: "/api/v2/issues/{key}", Group: "issues", Description: "Read an issue."},
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return catalogue
}

func TestAFurtherChangeThePlanAlreadyHoldsIsNotAskedAndOneItLacksIs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, words, status string
		yes                 map[string]bool
		choices             map[string]string
		offered             string
		rows                []string
		asked               string
	}{
		{"the same field of the same issue a second time", "reopen this as todo and make it P0", "done", map[string]bool{"op:status": true}, map[string]string{"status:DEMO-1": "todo"},
			stateTodo, []string{`PATCH DEMO-1 {"status":"todo"}`}, ""},
		{"another field of the same issue", "label it legion and set it to todo", "in_progress", map[string]bool{"op:label_add": true}, map[string]string{"add:DEMO-1": "legion"},
			stateTodo, []string{`PATCH DEMO-1 {"labels_add":["legion"]}`}, "Should I also set the state of an issue, or is that all?"},
		{"a write of another kind", "reopen this as todo and approve it", "done", map[string]bool{"op:status": true}, map[string]string{"status:DEMO-1": "todo"},
			reviewIssue, []string{`PATCH DEMO-1 {"status":"todo"}`}, "Should I also review an issue, or is that all?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			choices := map[string]string{"route": changeIssue}
			maps.Copy(choices, tc.choices)
			source := scripted{issues: board(demo("DEMO-1", func(i *Issue) { i.Status, i.Labels = tc.status, []string{"backup"} })), labels: []string{"backup", "legion"},
				yes: tc.yes, choices: choices, odds: map[string]map[string]float64{"change:2": {none: 0.5, tc.offered: 0.45}}, notes: &[]string{}}
			outcome, err := PlanChosen(t.Context(), source, Request{Words: tc.words, Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}}, heldCatalogue(t))
			var rows []string
			if err == nil && outcome.Proposal != nil {
				for _, change := range outcome.Proposal.Changes {
					rows = append(rows, shownCall(t, change))
				}
			}
			var asked []string
			for _, note := range *source.notes {
				if question, further := strings.CutPrefix(note, "Left out: a further change, as I still need to know: "); further {
					asked = append(asked, question)
				}
			}
			want := slices.DeleteFunc([]string{tc.asked}, func(said string) bool { return said == "" })
			if err != nil || !slices.Equal(rows, tc.rows) || !slices.Equal(asked, want) {
				t.Errorf("%q: rows %s, asked %q, %v; want rows %s and asked %q: a further change is asked unless the plan's rows already hold it", tc.words, rows, asked, err, tc.rows, want)
			}
		})
	}
}

func TestAWriteIsHeldOnlyWhenARowOfEveryIssueTheRequestNamesHoldsWhatItSets(t *testing.T) {
	t.Parallel()
	catalogue := heldCatalogue(t)
	patch := func(key, body string) agentwire.PlanChange {
		return agentwire.PlanChange{Tool: agentwire.ToolDispatch, Arguments: json.RawMessage(`{"method":"PATCH","path":"/api/v2/issues/` + key + `","body":` + body + `}`)}
	}
	for _, tc := range []struct {
		name, words, write string
		rows               []agentwire.PlanChange
		held               bool
	}{
		{"the same field of the same issue a second time", "reopen this as todo and make it P0", stateTodo, []agentwire.PlanChange{patch("DEMO-1", `{"status":"todo","priority":0}`)}, true},
		{"the same write on another issue", "close DEMO-1 and set DEMO-2 to todo", stateTodo, []agentwire.PlanChange{patch("DEMO-1", `{"status":"done"}`)}, false},
		{"the same value on one issue of two", "set DEMO-1 and DEMO-2 to todo", stateTodo, []agentwire.PlanChange{patch("DEMO-1", `{"status":"todo"}`)}, false},
		{"the same value on each issue named", "set DEMO-1 and DEMO-2 to todo", stateTodo, []agentwire.PlanChange{patch("DEMO-1", `{"status":"todo"}`), patch("DEMO-2", `{"status":"todo"}`)}, true},
		{"another field of the same issue", "assign it to Ann and set it to todo", stateTodo, []agentwire.PlanChange{patch("DEMO-1", `{"assignee":"ann@example.com"}`)}, false},
		{"a write that sets no field of the change", "reopen this as todo and approve it", reviewIssue, []agentwire.PlanChange{patch("DEMO-1", `{"status":"todo"}`)}, false},
	} {
		if held := heldBy(catalogue, Request{Words: tc.words, Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}}, tc.rows)(tc.write); held != tc.held {
			t.Errorf("%s: after %q the plan holds %s: %v, want %v", tc.name, tc.words, tc.write, held, tc.held)
		}
	}
}

func TestALineThatAPartOfTheRequestIsLeftOutStandsBesideTheRows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		further float64
		noted   []string
	}{
		{"a write the request may still ask for", 0.4, []string{"Left out: a part of your request. Say so if you want it too."}},
		{"a clear no", 0.1, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := hearing(commenting("op:status"), `{"body":"`+commentSaid+`"}`)
			source.odds = map[string]map[string]float64{
				"change:2": {none: 0.73, changeIssue: 0.08, reviewIssue: 0.07},
				"further":  {"yes": tc.further, "no": 1 - tc.further},
			}
			outcome, got := plannedChosen(t, source, Request{Words: "comment that it shipped on Monday and ask the reviewer to check it", Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}})
			var noted []string
			for _, note := range *source.notes {
				if strings.HasPrefix(note, "Left out: a part") {
					noted = append(noted, note)
				}
			}
			if !slices.Equal(got, []string{commentRow}) || outcome.Question != "" || !slices.Equal(noted, tc.noted) {
				t.Errorf("plan %s, question %q, noted %q; want plan [%s], no question and noted %q: a part of the request that may be left out is a line beside the rows", got, outcome.Question, noted, commentRow, tc.noted)
			}
		})
	}
}

func TestALeftOutLineQuotesTheWordsOfTheRequestThatNoRowMakes(t *testing.T) {
	t.Parallel()
	const words = "comment that it shipped on Monday and ask the reviewer to check every line of the new retention rules against the legal text from March"
	for _, tc := range []struct {
		name    string
		written string
		noted   []string
	}{
		{"words of the request", `{"words":"ask the reviewer to check every line"}`, []string{"Left out: “ask the reviewer to check every line”. Say so if you want it too."}},
		{"words cut at a word", `{"words":"ask the reviewer to check every line of the new retention rules against the legal text from March"}`, []string{"Left out: “ask the reviewer to check every line of the new retention rules against the…”. Say so if you want it too."}},
		{"none", `{"words":""}`, nil},
		{"words that the request does not hold", `{"words":"ask the planner to check it"}`, []string{"Left out: a part of your request. Say so if you want it too."}},
		{"no answer it can read", "I cannot tell.", []string{"Left out: a part of your request. Say so if you want it too."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := hearing(commenting("op:status"), `{"body":"`+commentSaid+`"}`)
			source.titles = tc.written
			source.odds = map[string]map[string]float64{
				"change:2": {none: 0.73, changeIssue: 0.08, reviewIssue: 0.07},
				"further":  {"yes": 0.4, "no": 0.6},
			}
			outcome, got := plannedChosen(t, source, Request{Words: words, Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}})
			var noted []string
			for _, note := range *source.notes {
				if strings.HasPrefix(note, "Left out: a part") || strings.HasPrefix(note, "Left out: “") {
					noted = append(noted, note)
				}
			}
			if !slices.Equal(got, []string{commentRow}) || outcome.Question != "" || !slices.Equal(noted, tc.noted) {
				t.Errorf("plan %s, question %q, noted %q; want plan [%s], no question and noted %q: the line quotes the words of the request that no row makes", got, outcome.Question, noted, commentRow, tc.noted)
			}
		})
	}
}
