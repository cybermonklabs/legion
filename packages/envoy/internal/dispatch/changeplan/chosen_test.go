package changeplan

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

const (
	postComment = "POST /api/v2/issues/{key}/comments"
	reviewIssue = "POST /api/v2/issues/{key}/reviews"
	listIssues  = "GET /api/v2/issues"
	commentSaid = "It shipped on Monday."
	commentRow  = `POST DEMO-1/comments {"body":"` + commentSaid + `"}`
)

func chosenCatalogue(t *testing.T) goingapi.Catalogue {
	t.Helper()
	catalogue, err := goingapi.New([]goingapi.Operation{
		{Name: createIssue, Method: "POST", Pattern: "/api/v2/issues", Group: "issues", Description: "Create an issue.", Kept: goingapi.KeptMade},
		{Name: changeIssue, Method: "PATCH", Pattern: "/api/v2/issues/{key}", Group: "issues", Description: "Change an issue.", Kept: goingapi.KeptFields},
		{Name: listIssues, Method: "GET", Pattern: "/api/v2/issues", Group: "issues", Description: "List issues.", Query: []goingapi.Parameter{{Name: "limit"}}},
		{Name: readIssue, Method: "GET", Pattern: "/api/v2/issues/{key}", Group: "issues", Description: "Read an issue."},
		{Name: postComment, Method: "POST", Pattern: "/api/v2/issues/{key}/comments", Group: "issues",
			Description: "Comment on an issue, a quote of one of its documents, or an ask.", Body: json.RawMessage(`{"$ref":"#/components/schemas/CommentInput"}`)},
		{Name: reviewIssue, Method: "POST", Pattern: "/api/v2/issues/{key}/reviews", Group: "issues", Description: "Review an issue's change.",
			Body: json.RawMessage(`{"type":"object","required":["verdict"],"properties":{"verdict":{"enum":["approve","reject"],"type":"string"},"urgent":{"type":"boolean"}}}`)},
	}, nil, map[string]json.RawMessage{
		"CommentInput": json.RawMessage(`{"type":"object","properties":{"body":{"type":"string"},"reply_to":{"type":["null","string"]},
			"visibility":{"anyOf":[{"$ref":"#/components/schemas/Visibility"},{"type":"null"}]}}}`),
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
	turns map[int]map[string]string
	prose string
	wrote *[]string
}

func (h heard) Decide(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	*h.asked = append(*h.asked, questions)
	found, err := h.scripted.Decide(ctx, state, questions)
	for id, choice := range h.turns[len(*h.asked)] {
		if _, held := questions[id]; held {
			found[id] = agentloop.Decision{Choice: choice, Confidence: 1}
		}
	}
	return found, err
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
	said := map[string]bool{"instructs": true, "touch:body": true}
	for _, id := range yes {
		said[id] = true
	}
	return scripted{
		issues:  map[string]Issue{"DEMO-1": {Key: "DEMO-1", Project: "DEMO", Title: "Login"}},
		yes:     said,
		choices: map[string]string{"group": "issues", "route": postComment, "path:key": "DEMO-1"},
		notes:   &[]string{},
	}
}

func TestACommentOnThePageIssueIsPlannedAsItsRouteWithTheWordsTheWriterWrote(t *testing.T) {
	t.Parallel()
	source := hearing(commenting(), `{"body":"`+commentSaid+`","visibility":"author","reply_to":"`+strings.Repeat("0", 8)+`"}`)
	outcome, got := plannedChosen(t, source, Request{Words: "comment that it shipped on Monday", Issue: "DEMO-1", Project: "DEMO"})
	if want := []string{commentRow}; !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
	if outcome.Proposal.Summary != "Comment on an issue (DEMO-1)" {
		t.Errorf("summary = %q, want the route's words and the issue", outcome.Proposal.Summary)
	}
	if len(*source.asked) != 3 {
		t.Fatalf("%d decisions; want the group, the route, then the comment's values", len(*source.asked))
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
	if !slices.Contains(*source.notes, "Wrote the body") {
		t.Errorf("notes = %q; want one that says the writer wrote the body", *source.notes)
	}
}

func TestAnEnumMemberIsChosenAmongTheValuesItsSchemaAllows(t *testing.T) {
	t.Parallel()
	source := hearing(commenting("touch:visibility"), `{"body":"`+commentSaid+`"}`)
	source.choices["value:visibility"] = "author"
	_, got := plannedChosen(t, source, Request{Words: "comment that it shipped on Monday, for my eyes only", Issue: "DEMO-1", Project: "DEMO"})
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
		"an unsure answer": {true, "Which verdict should it have: approve or reject? I need it to review an issue's change."},
	} {
		source := hearing(commenting("touch:urgent", "value:urgent"), "")
		source.choices["route"], source.choices["value:verdict"] = reviewIssue, "reject"
		source.unsure = map[string]bool{"value:verdict": tc.unsure}
		if _, got := plannedChosen(t, source, Request{Words: "reject this, urgently", Issue: "DEMO-1", Project: "DEMO"}); !slices.Equal(got, []string{tc.want}) {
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
		"no issue anywhere":           {"comment that it shipped on Monday", nil, "Which issue is it for? I need its key to comment on an issue."},
		"a key the person cannot see": {"comment on DEMO-9 that it shipped on Monday", nil, Unfound("DEMO-9")},
		"an issue the person may read": {"comment on the login issue that it shipped on Monday",
			map[string]string{"/api/v2/issues": `{"items":[{"key":"DEMO-1","title":"Login"},{"key":"DEMO-2","title":"Logo"}]}`}, commentRow},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			source := hearing(commenting(), `{"body":"`+commentSaid+`"}`)
			source.issues, source.reads = nil, tc.reads
			if _, got := plannedChosen(t, source, Request{Words: tc.words, Project: "DEMO"}); !slices.Equal(got, []string{tc.want}) {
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
	change := hearing(commenting("several", "op:status", "beyond"), `{"body":"`+commentSaid+`"}`)
	change.choices["route"], change.choices["next"], change.choices["status:DEMO-1"] = changeIssue, "issues", "done"
	change.turns = map[int]map[string]string{3: {"route": postComment}}
	outcome, got := plannedChosen(t, change, Request{Words: "close this and comment that it shipped on Monday", Issue: "DEMO-1", Project: "DEMO"})
	if want := []string{`PATCH DEMO-1 {"status":"done"}`, commentRow}; !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
	if want := "Change DEMO-1 and comment on an issue (DEMO-1)"; outcome.Proposal.Summary != want {
		t.Errorf("summary = %q, want %q", outcome.Proposal.Summary, want)
	}
	if slices.ContainsFunc(*change.notes, func(note string) bool { return strings.HasPrefix(note, "Left out: what the request asks") }) {
		t.Errorf("notes = %q; want none that leaves out the comment the plan holds", *change.notes)
	}

	made := hearing(commenting("several", "op:create", "op:block", "described", "others", "wait:DEMO-1:$0"), `{"body":"`+commentSaid+`"}`)
	made.titles, made.choices["next"] = `{"issues":[{"title":"Change the schema"}]}`, "issues"
	made.turns = map[int]map[string]string{3: {"route": createIssue}}
	outcome, got = plannedChosen(t, made, Request{Words: "comment on DEMO-1 that it waits for the schema, and file a schema change that blocks DEMO-1", Project: "DEMO"})
	want := []string{commentRow, `POST issues {"project":"DEMO","title":"Change the schema"}`, `PATCH DEMO-1 {"needs_add":["$1"]}`}
	if !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
	if needs := outcome.Proposal.Changes[2].Needs; !slices.Equal(needs, []int{1}) {
		t.Errorf("the block needs changes %v, want the new issue's, 1", needs)
	}
}

func TestWordsThatChooseNoWriteOrOnlyIssueChangesArePlannedAsBefore(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		group, route string
		yes          map[string]bool
		words        string
	}{
		"no write":                 {noWrite, "", map[string]bool{"op:status": true, "beyond": true}, "close DEMO-1 and comment that it shipped"},
		"an issue change":          {"issues", changeIssue, map[string]bool{"instructs": true, "op:status": true, "beyond": true}, "close DEMO-1 and comment that it shipped"},
		"an issue change in vain":  {"issues", changeIssue, map[string]bool{"instructs": true}, "make DEMO-1 better"},
		"no write and no change":   {noWrite, "", nil, "the login issue"},
		"a route the words refuse": {"issues", noRoute, map[string]bool{"instructs": true, "op:status": true}, "close DEMO-1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			source := scripted{
				issues:  map[string]Issue{"DEMO-1": {Key: "DEMO-1", Project: "DEMO"}},
				yes:     tc.yes,
				choices: map[string]string{"group": tc.group, "route": tc.route, "status:DEMO-1": "done"},
				notes:   &[]string{},
			}
			request := Request{Words: tc.words, Project: "DEMO"}
			before := planned(t, source, request)
			noted := slices.Clone(*source.notes)
			*source.notes = nil
			if _, got := plannedChosen(t, source, request); !slices.Equal(got, before) || !slices.Equal(*source.notes, noted) {
				t.Fatalf("plan = %s with notes %q, want %s with %q, as the issue planner plans it alone", got, *source.notes, before, noted)
			}
		})
	}
}
