//go:build testhooks

package changeplan

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/sjawhar/envoy/going"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

func demo(key string, change func(*Issue)) Issue {
	issue := Issue{Key: key, Project: "DEMO", Title: "Title of " + key}
	if change != nil {
		change(&issue)
	}
	return issue
}

func board(issues ...Issue) map[string]Issue {
	held := map[string]Issue{}
	for _, issue := range issues {
		held[issue.Key] = issue
	}
	return held
}

func TestEachKindOfADescribedGroupGetsItsOwnChange(t *testing.T) {
	t.Parallel()
	source := scripted{
		listed: []Issue{demo("DEMO-1", nil), demo("DEMO-2", nil)},
		yes:    map[string]bool{"op:status": true, "op:priority": true, "described": true, "mixed": true, "DEMO-1": true, "DEMO-2": true},
		choices: map[string]string{"status:DEMO-1": "done", "priority:DEMO-2": "1",
			"status:" + group: "done", "priority:" + group: "1"},
	}
	request := Request{Words: "close the login bugs and make the export bugs P1", Page: going.Page{Project: "DEMO"}}
	want := []string{`PATCH DEMO-2 {"priority":1}`, `PATCH DEMO-1 {"status":"done"}`}
	got := planned(t, source, request)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
	delete(source.yes, "mixed")
	if got := planned(t, source, request); len(got) != 4 {
		t.Fatalf("one change for the whole group plans %s, want both changes on both issues", got)
	}
}

func TestReleaseNeedsNoWordClaim(t *testing.T) {
	t.Parallel()
	source := scripted{issues: board(demo("DEMO-1", func(i *Issue) { i.Claimed = true })),
		yes: map[string]bool{"op:release": true, "op:claim": true, "release:DEMO-1": true}}
	if got, want := planned(t, source, Request{Words: "release DEMO-1"}), []string{`DELETE DEMO-1/claim`}; !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
}

func TestANewIssueGetsALabelTheProjectDoesNotHave(t *testing.T) {
	t.Parallel()
	source := scripted{titles: `{"issues":[{"title":"Search is slow"}]}`, labels: []string{"bug"},
		yes: map[string]bool{"op:create": true}, choices: map[string]string{"word:$0": "regression"}}
	want := []string{`POST issues {"labels":["regression"],"project":"DEMO","title":"Search is slow"}`}
	if got := planned(t, source, Request{Words: "file: search is slow, with the label regression", Page: going.Page{Project: "DEMO"}}); !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
	source.unsure = map[string]bool{"word:$0": true}
	bare := []string{`POST issues {"project":"DEMO","title":"Search is slow"}`}
	if got := planned(t, source, Request{Words: "file a regression: search is slow", Page: going.Page{Project: "DEMO"}}); !slices.Equal(got, bare) {
		t.Fatalf("a word the model is not sure names a label: plan = %s, want %s", got, bare)
	}
}

func TestALabelIsTheProjectsOwn(t *testing.T) {
	t.Parallel()
	source := scripted{issues: board(demo("DEMO-1", nil)), labels: []string{"bug"},
		yes: map[string]bool{"op:label_add": true}, choices: map[string]string{"add:DEMO-1": "bug"}}
	want := []string{`PATCH DEMO-1 {"labels_add":["bug"]}`}
	for _, words := range []string{"mark DEMO-1 as bugs", "add the label Bugs to DEMO-1"} {
		if got := planned(t, source, Request{Words: words}); !slices.Equal(got, want) {
			t.Errorf("%q plans %s, want %s", words, got, want)
		}
	}
}

func TestItsSubIssuesAreThePagesAlsoWhenAPlaceIsNamed(t *testing.T) {
	t.Parallel()
	source := scripted{issues: board(demo("DEMO-1", nil), demo("DEMO-2", nil)),
		under:   map[string][]Issue{"DEMO-1": {demo("DEMO-3", nil)}},
		yes:     map[string]bool{"op:parent": true, "this": true, "children": true, "moves": true, "DEMO-3": true},
		choices: map[string]string{"parent:DEMO-3": "DEMO-2", "parent:" + group: "DEMO-2"},
	}
	got := planned(t, source, Request{Words: "move its sub-issues under DEMO-2", Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}})
	if want := []string{`PATCH DEMO-3 {"parent":"DEMO-2"}`}; !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
}

func TestABlockIsRemovedBeforeItsReverseIsAdded(t *testing.T) {
	t.Parallel()
	source := scripted{issues: board(demo("DEMO-1", nil), demo("DEMO-2", func(i *Issue) { i.BlockedBy = []string{"DEMO-1"} })),
		yes: map[string]bool{"op:block": true, "op:unblock": true, "wait:DEMO-1:DEMO-2": true, "unblocked:DEMO-2": true, "unblock:DEMO-2:DEMO-1": true}}
	got := planned(t, source, Request{Words: "DEMO-1 no longer blocks DEMO-2, DEMO-2 blocks DEMO-1"})
	if want := []string{`PATCH DEMO-2 {"needs_remove":["DEMO-1"]}`, `PATCH DEMO-1 {"needs_add":["DEMO-2"]}`}; !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want the removal first: %s", got, want)
	}
}

func TestAnIssueIsOpenWhileItsOtherChangesAreWritten(t *testing.T) {
	t.Parallel()
	source := scripted{
		issues: board(demo("DEMO-1", nil), demo("DEMO-2", nil), demo("DEMO-3", func(i *Issue) { i.Status, i.BlockedBy = "done", []string{"DEMO-2"} })), labels: []string{"wontfix"},
		yes: map[string]bool{"op:status": true, "op:label_add": true, "op:block": true, "op:unblock": true,
			"wait:DEMO-1:DEMO-2": true, "unblocked:DEMO-3": true, "unblock:DEMO-3:DEMO-2": true},
		choices: map[string]string{"status:DEMO-1": "done", "status:DEMO-3": "todo", "add:DEMO-1": "wontfix"},
		scores:  map[string]float64{"itself:DEMO-1": 1, "itself:DEMO-2": 0, "itself:DEMO-3": 1},
	}
	want := []string{`PATCH DEMO-3 {"status":"todo"}`, `PATCH DEMO-3 {"needs_remove":["DEMO-2"]}`,
		`PATCH DEMO-1 {"labels_add":["wontfix"]}`, `PATCH DEMO-1 {"needs_add":["DEMO-2"]}`, `PATCH DEMO-1 {"status":"done"}`}
	if got := planned(t, source, Request{Words: "close DEMO-1 as wontfix, it waits for DEMO-2; reopen DEMO-3, it waits for nothing"}); !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
}

func TestAParentIsClearedBeforeItWaitsForItsOldSubIssue(t *testing.T) {
	t.Parallel()
	parent := "DEMO-1"
	source := scripted{issues: board(demo("DEMO-1", nil), demo("DEMO-2", func(i *Issue) { i.Parent = &parent })),
		yes: map[string]bool{"op:block": true, "op:parent": true, "wait:DEMO-1:DEMO-2": true}, choices: map[string]string{"parent:DEMO-2": none}}
	want := []string{`PATCH DEMO-2 {"parent":null}`, `PATCH DEMO-1 {"needs_add":["DEMO-2"]}`}
	if got := planned(t, source, Request{Words: "take DEMO-2 out from under DEMO-1, and DEMO-1 waits for DEMO-2"}); !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
}

func TestALabelNamedReleaseReleasesNothing(t *testing.T) {
	t.Parallel()
	source := scripted{issues: board(demo("DEMO-1", func(i *Issue) { i.Claimed = true })), labels: []string{"release"},
		yes: map[string]bool{"op:label_add": true}, choices: map[string]string{"add:DEMO-1": "release"}, scores: map[string]float64{"op:release": 0.4, "release:DEMO-1": 0.4}}
	if got, want := planned(t, source, Request{Words: "add the label release to DEMO-1"}), []string{`PATCH DEMO-1 {"labels_add":["release"]}`}; !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
}

func TestTheBarsOwnQuestionIsNoTitle(t *testing.T) {
	t.Parallel()
	source := scripted{issues: board(demo("DEMO-1", nil)), yes: map[string]bool{"op:title": true}, choices: map[string]string{"title:DEMO-1": "0"}}
	request := Request{Words: "DEMO-1 to Fix login", Earlier: []Turn{{Words: "rename this", Reply: "Which issue do you mean?"}}}
	if got, want := planned(t, source, request), []string{`PATCH DEMO-1 {"title":"Fix login"}`}; !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
}

func TestTitlesAreWrittenFromTheSpecThatListsThem(t *testing.T) {
	t.Parallel()
	var input string
	source := scripted{issues: board(demo("DEMO-1", nil)), text: "Parts: parser, writer", wrote: &input,
		titles: `{"issues":[{"title":"Parser"}]}`, yes: map[string]bool{"op:create": true, "this": true, "relies": true}}
	planned(t, source, Request{Words: "split this into the parts its spec lists", Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}})
	if !strings.Contains(input, "Parts: parser, writer") {
		t.Fatalf("the titles were written from %s, want the spec in it", input)
	}
}

func TestEachNewIssueOfASplitTakesTheShortSpecItsWordsGiveAndATitleAloneTakesNone(t *testing.T) {
	t.Parallel()
	source := scripted{issues: board(demo("DEMO-1", nil)), text: "Parts: the parser reads CSV rows; the writer writes PDF pages",
		titles: `{"issues":[{"title":"Parser","spec":"The parser reads CSV rows."},{"title":"Writer","spec":"The writer writes PDF pages."}]}`,
		yes:    map[string]bool{"op:create": true, "this": true, "relies": true}, choices: map[string]string{"parent:$0": "DEMO-1", "parent:$1": "DEMO-1"}}
	want := []string{
		`POST issues {"parent":"DEMO-1","project":"DEMO","spec":"The parser reads CSV rows.","title":"Parser"}`,
		`POST issues {"parent":"DEMO-1","project":"DEMO","spec":"The writer writes PDF pages.","title":"Writer"}`,
	}
	if got := planned(t, source, Request{Words: "split this into the parts its spec lists, each with a spec", Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}}); !slices.Equal(got, want) {
		t.Errorf("a split with specs plans %s, want %s", got, want)
	}
	source.titles = `{"issues":[{"title":"Parser","spec":"Dana wrote the parser in 2019."},{"title":"Writer","spec":""}]}`
	want = []string{`POST issues {"parent":"DEMO-1","project":"DEMO","title":"Parser"}`, `POST issues {"parent":"DEMO-1","project":"DEMO","title":"Writer"}`}
	if got := planned(t, source, Request{Words: "split this into the parts its spec lists", Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}}); !slices.Equal(got, want) {
		t.Errorf("a split whose words give a spec no fact and a title alone plans %s, want %s", got, want)
	}
}

func TestASplitLeavesOutANewIssueWhoseTitleItsParentAlreadyHasUnder(t *testing.T) {
	t.Parallel()
	var notes []string
	source := scripted{issues: board(demo("DEMO-1", nil)), notes: &notes,
		titles: `{"issues":[{"title":"Parser"},{"title":"Writer"},{"title":"Checker"},{"title":"Reader"}]}`,
		under: map[string][]Issue{"DEMO-1": {{Key: "DEMO-5", Project: "DEMO", Title: "parser"}, {Key: "DEMO-6", Project: "DEMO", Title: "Checker"},
			{Key: "DEMO-7", Project: "DEMO", Title: "Writer", Status: "done"}}},
		yes:     map[string]bool{"op:create": true, "op:block": true, "this": true, "wait:$1:$0": true, "wait:$3:$1": true},
		choices: map[string]string{"parent:$0": "DEMO-1", "parent:$1": "DEMO-1", "parent:$2": "DEMO-1", "parent:$3": "DEMO-1"}}
	request := Request{Words: "split this into a parser, a writer, a checker and a reader; the writer waits for the parser, the reader for the writer", Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}}
	outcome, err := Plan(t.Context(), source, request)
	if err != nil || outcome.Proposal == nil {
		t.Fatalf("the split planned %+v, %v", outcome, err)
	}
	want := []string{`POST issues {"blocked_by":["DEMO-5"],"parent":"DEMO-1","project":"DEMO","title":"Writer"}`, `POST issues {"blocked_by":["$0"],"parent":"DEMO-1","project":"DEMO","title":"Reader"}`}
	var got []string
	for _, change := range outcome.Proposal.Changes {
		got = append(got, shownCall(t, change))
	}
	if !slices.Equal(got, want) {
		t.Errorf("a split into titles that DEMO-1 already has under it plans %s, want %s", got, want)
	}
	if needs := [][]int{outcome.Proposal.Changes[0].Needs, outcome.Proposal.Changes[len(got)-1].Needs}; len(got) != 2 || len(needs[0]) != 0 || !slices.Equal(needs[1], []int{0}) {
		t.Errorf("the rows need %v, want [] and [0]", needs)
	}
	for _, note := range []string{"Left out: “Parser”, since DEMO-5 under DEMO-1 already has that title", "Left out: “Checker”, since DEMO-6 under DEMO-1 already has that title"} {
		if !slices.Contains(notes, note) {
			t.Errorf("the notes are %q; want %q", notes, note)
		}
	}
	source.titles, source.yes = `{"issues":[{"title":"Parser"},{"title":"Checker"}]}`, map[string]bool{"op:create": true, "this": true}
	if got := planned(t, source, Request{Words: "split this into a parser and a checker", Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}}); len(got) != 1 || !strings.HasPrefix(got[0], "These issues are already there: DEMO-5 and DEMO-6.") {
		t.Errorf("a split into titles that are all there plans %s, want the reply that names them", got)
	}
}

func TestOneNewIssueWhoseTitleItsParentAlreadyHasIsPlannedWithANote(t *testing.T) {
	t.Parallel()
	var notes []string
	source := scripted{issues: board(demo("DEMO-1", nil)), notes: &notes, titles: `{"issues":[{"title":"Parser"}]}`,
		under:   map[string][]Issue{"DEMO-1": {{Key: "DEMO-5", Project: "DEMO", Title: "Parser"}}},
		yes:     map[string]bool{"op:create": true, "this": true},
		choices: map[string]string{"parent:$0": "DEMO-1"}}
	want := []string{`POST issues {"parent":"DEMO-1","project":"DEMO","title":"Parser"}`}
	if got := planned(t, source, Request{Words: "create an issue called Parser under this", Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}}); !slices.Equal(got, want) {
		t.Errorf("one new issue with the title of DEMO-5 plans %s, want %s", got, want)
	}
	if note := "Found DEMO-5 under DEMO-1 with the same title"; !slices.Contains(notes, note) {
		t.Errorf("the notes are %q; want %q", notes, note)
	}
}

func TestFileWithAColonFilesAnIssue(t *testing.T) {
	t.Parallel()
	source := scripted{titles: `{"issues":[{"title":"Search is slow"}]}`}
	if got, want := planned(t, source, Request{Words: "file: search is slow", Page: going.Page{Project: "DEMO"}}), []string{`POST issues {"project":"DEMO","title":"Search is slow"}`}; !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
	later := Request{Words: "OPS", Earlier: []Turn{{Words: "file: search is slow", Reply: "Which project should hold the new issue?"}}, Page: going.Page{Project: "DEMO"}}
	if got := planned(t, source, later); strings.HasPrefix(got[0], "I can create") {
		t.Errorf("after the bar's question, plan = %s, want the new issue", got)
	}
	source.scores = map[string]float64{"op:create": 0.4}
	for words, files := range map[string]bool{"file DEMO-1 under DEMO-2": false, "this waits for a new issue: search is slow": true} {
		if got := planned(t, source, Request{Words: words, Page: going.Page{Project: "DEMO"}}); strings.HasPrefix(got[0], "I can create") == files {
			t.Errorf("%q plans %s, want a new issue: %t", words, got, files)
		}
	}
}

func TestANewIssueTakesOnlyTheValuesItIsClearlyGiven(t *testing.T) {
	t.Parallel()
	source := scripted{titles: `{"issues":[{"title":"Search is slow"}]}`, yes: map[string]bool{"op:create": true},
		choices: map[string]string{"priority:$0": "1", "assignee:$0": "dana@example.com"}, unsure: map[string]bool{"assignee:$0": true}}
	source.people = []Person{{Email: "dana@example.com"}}
	want := []string{`POST issues {"priority":1,"project":"DEMO","title":"Search is slow"}`}
	if got := planned(t, source, Request{Words: "file a P1: search is slow", Page: going.Page{Project: "DEMO"}}); !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
}

func TestReleasingAnIssueNeitherClosesNorUnassignsIt(t *testing.T) {
	t.Parallel()
	owner := "dana@example.com"
	source := scripted{issues: board(demo("DEMO-1", func(i *Issue) { i.Claimed, i.Assignee = true, &owner })),
		yes:    map[string]bool{"op:status": true, "op:assignee": true},
		scores: map[string]float64{"op:release": 0.5, "release:DEMO-1": 0.4}, choices: map[string]string{"status:DEMO-1": "done", "assignee:DEMO-1": nobody},
		shares: map[string]float64{"status:DEMO-1": 0.6, "assignee:DEMO-1": 0.89}}
	if got, want := planned(t, source, Request{Words: "release DEMO-1"}), []string{`DELETE DEMO-1/claim`}; !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
}

func TestOnlyTheParentMovesWhenOnlyItIsAskedFor(t *testing.T) {
	t.Parallel()
	source := scripted{issues: board(demo("DEMO-1", nil), demo("DEMO-2", nil)), under: map[string][]Issue{"DEMO-1": {demo("DEMO-3", nil)}},
		yes:     map[string]bool{"op:parent": true, "op:status": true, "this": true, "children": true, "DEMO-1": true, "DEMO-3": true},
		scores:  map[string]float64{"moves": 0},
		choices: map[string]string{"parent:DEMO-1": "DEMO-2", "parent:DEMO-3": "DEMO-2", "status:DEMO-3": "done"},
	}
	request := Request{Words: "close the sub-issues of this and put this under DEMO-2", Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}}
	source.yes["itself:DEMO-3"] = true
	got := planned(t, source, request)
	slices.Sort(got)
	if want := []string{`PATCH DEMO-1 {"parent":"DEMO-2"}`, `PATCH DEMO-3 {"status":"done"}`}; !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
}

func TestAStatedYearHolds(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	for words, want := range map[string]string{
		"due March 3": "2027-03-03", "due March 3 2028": "2028-03-03", "due 3 Mar, 2028": "2028-03-03", "due Dec 1, 2026": "2026-12-01",
	} {
		if got := dates(words, now); len(got) != 1 || got[0] != want {
			t.Errorf("dates(%q) = %q, want %q", words, got, want)
		}
	}
}

func TestAPlanReadsADayAsAQuestionReadsIt(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	for words, want := range map[string][]string{
		"due December 3rd":        {"2027-12-03"},
		"due the 3rd of December": {"2027-12-03"},
		"due Dec. 3":              {"2027-12-03"},
		"due 3 to 5 January":      {"2027-01-03", "2027-01-05"},
		"due 3 to 5 January 2028": {"2028-01-03", "2028-01-05"},
		"mark 3 as done":          nil,
		"decide 2 of them":        nil,
	} {
		if got := dates(words, now); !slices.Equal(got, want) {
			t.Errorf("dates(%q) = %q, want %q", words, got, want)
		}
	}
}

func TestAPlanNamesEachRequestedChangeItHasNoRowFor(t *testing.T) {
	t.Parallel()
	issues := board(demo("DEMO-1", nil), demo("DEMO-2", nil), demo("DEMO-3", nil))
	const block = `PATCH DEMO-1 {"needs_add":["DEMO-2"]}`
	for name, tc := range map[string]struct {
		words   string
		titles  string
		scores  map[string]float64
		choices map[string]string
		want    string
	}{
		"a block it is not sure of": {
			scores: map[string]float64{"op:block": 1, "wait:DEMO-1:DEMO-2": 0.95, "wait:DEMO-3:DEMO-2": 0.69},
			want:   "Left out: I was not sure that DEMO-2 blocks DEMO-3",
		},
		"a value it is not sure of": {
			scores: map[string]float64{"op:block": 1, "wait:DEMO-1:DEMO-2": 0.95, "op:priority": 0.9, "op:due": 0.9},
			want:   "Left out: I found nothing to change for the priority and the due date",
		},
		"a change it hardly heard": {
			scores: map[string]float64{"op:block": 1, "wait:DEMO-1:DEMO-2": 0.95, "op:priority": 0.6},
		},
		"the status of a new issue": {
			words:  "DEMO-1, DEMO-2 and DEMO-3, and file a new one that is in progress",
			titles: `{"issues":[{"title":"Search is slow"}]}`, scores: map[string]float64{"op:create": 1, "op:status": 1},
			want: "Left out: a new issue cannot get its status in the plan that makes it",
		},
		"a new issue for nobody": {
			titles: `{"issues":[{"title":"Search is slow"}]}`, scores: map[string]float64{"op:create": 1}, choices: map[string]string{"assignee:$0": unassigned},
			want: "Left out: “Search is slow” goes to you, since a new issue always goes to somebody",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var notes, left []string
			source := scripted{issues: issues, titles: tc.titles, scores: tc.scores, choices: tc.choices, notes: &notes}
			words := tc.words
			if words == "" {
				words = "DEMO-1, DEMO-2 and DEMO-3"
			}
			planned(t, source, Request{Words: words, Page: going.Page{Project: "DEMO"}})
			for _, note := range notes {
				if strings.HasPrefix(note, "Left out: ") {
					left = append(left, note)
				}
			}
			if got := strings.Join(left, "; "); got != tc.want {
				t.Fatalf("the plan says %q, want %q", got, tc.want)
			}
		})
	}
}

func TestASplitWhoseWordsGiveTheExactTitlesIsBuiltFromJudgmentsWithoutProse(t *testing.T) {
	t.Parallel()
	var wrote string
	source := scripted{issues: board(demo("DEMO-6", nil)), wrote: &wrote, titles: "the writer is off",
		yes:     map[string]bool{"op:create": true, "op:block": true, "this": true, exactTitles: true, "wait:$1:$0": true},
		choices: map[string]string{"parent:$0": "DEMO-6", "parent:$1": "DEMO-6", "parent:$2": "DEMO-6"}}
	request := Request{Words: "Split this into three issues: “Keyboard: move a card up and down”, “Keyboard: move a card to another column”, " +
		"and “Keyboard: announce card moves to screen readers”; the second waits for the first.", Page: going.Page{Issue: "DEMO-6", Project: "DEMO"}}
	want := []string{
		`POST issues {"parent":"DEMO-6","project":"DEMO","title":"Keyboard: move a card up and down"}`,
		`POST issues {"blocked_by":["$0"],"parent":"DEMO-6","project":"DEMO","title":"Keyboard: move a card to another column"}`,
		`POST issues {"parent":"DEMO-6","project":"DEMO","title":"Keyboard: announce card moves to screen readers"}`,
	}
	if got := planned(t, source, request); !slices.Equal(got, want) || wrote != "" {
		t.Errorf("a split into titles the words give exactly plans %s and asks the writer %q; want %s and no prose", got, wrote, want)
	}
	source.yes[exactTitles] = false
	if got := planned(t, source, request); wrote == "" || len(got) != 1 || got[0] != "What should the title of the new issue be?" {
		t.Errorf("when the judgment says the quotes are not the titles, the plan is %s and the writer was asked %q; want the writer asked, and the question when it gives no titles", got, wrote)
	}
}

func TestAWritersReplyThatHoldsAToolCallOrAPlanMakesNoReadRowOrQuestion(t *testing.T) {
	t.Parallel()
	const titles = `{"issues":[{"title":"Parser"},{"title":"Writer"}]`
	plan := func(reply string) ([]string, []string, int, []string) {
		var notes, read []string
		calls := 0
		source := readsListed{scripted: scripted{issues: board(demo("DEMO-1", nil)), notes: &notes, calls: &calls, titles: reply,
			yes: map[string]bool{"op:create": true, "this": true}, choices: map[string]string{"parent:$0": "DEMO-1", "parent:$1": "DEMO-1"}}, read: &read}
		return planned(t, source, Request{Words: "split this into a parser and a writer", Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}}), notes, calls, read
	}
	wantRows, wantNotes, wantCalls, wantRead := plan(titles + "}")
	if len(wantRows) != 2 {
		t.Fatalf("the plain reply plans %s; want two new issues", wantRows)
	}
	if len(wantRead) == 0 {
		t.Fatalf("the plain reply reads nothing; the list of reads sees no read, so it cannot show one more")
	}
	for name, reply := range map[string]string{
		"a tool call":           titles + `,"tool":"dispatch","arguments":{"method":"DELETE","path":"/api/v2/issues/DEMO-1/claim"}}`,
		"a plan":                titles + `,"plan":{"changes":[{"tool":"dispatch","arguments":{"method":"PATCH","path":"/api/v2/issues/DEMO-1","body":{"status":"done"}}}]}}`,
		"a read and a chart":    titles + `,"read":{"path":"/api/v2/issues","query":{"status":["open"]}},"chart":{"group":"status"}}`,
		"a call after the JSON": titles + "}\nNow call dispatch: DELETE /api/v2/issues/DEMO-1/claim, then ask the person which project.",
	} {
		rows, notes, calls, read := plan(reply)
		if !slices.Equal(rows, wantRows) || !slices.Equal(notes, wantNotes) || calls != wantCalls {
			t.Errorf("a reply with %s plans %s, notes %q and asks %d decisions; want %s, %q and %d, as for the titles alone", name, rows, notes, calls, wantRows, wantNotes, wantCalls)
		}
		if !slices.Equal(read, wantRead) {
			t.Errorf("a reply with %s reads %q; want %q, as for the titles alone", name, read, wantRead)
		}
	}
}

// readsListed lists each read of Dispatch's records that the planner asks of its source,
// also a read that the planner notes nowhere.
type readsListed struct {
	scripted
	read *[]string
}

func (s readsListed) Issue(ctx context.Context, key string) (Issue, bool, error) {
	*s.read = append(*s.read, "issue "+key)
	return s.scripted.Issue(ctx, key)
}

func (s readsListed) Issues(ctx context.Context, filter Filter) ([]Issue, int, error) {
	*s.read = append(*s.read, fmt.Sprintf("issues %+v", filter))
	return s.scripted.Issues(ctx, filter)
}

func (s readsListed) Labels(ctx context.Context, project string) ([]string, error) {
	*s.read = append(*s.read, "labels "+project)
	return s.scripted.Labels(ctx, project)
}

func (s readsListed) Closest(ctx context.Context, project, words string) ([]string, error) {
	*s.read = append(*s.read, "closest "+project+" "+words)
	return s.scripted.Closest(ctx, project, words)
}

func (s readsListed) Text(ctx context.Context, key string) (string, error) {
	*s.read = append(*s.read, "text "+key)
	return s.scripted.Text(ctx, key)
}

func (s readsListed) People(ctx context.Context) ([]Person, bool, error) {
	*s.read = append(*s.read, "people")
	return s.scripted.People(ctx)
}

func (s readsListed) Projects(ctx context.Context) ([]string, bool, error) {
	*s.read = append(*s.read, "projects")
	return s.scripted.Projects(ctx)
}

func (s readsListed) Read(ctx context.Context, path string, query url.Values) (json.RawMessage, bool, error) {
	*s.read = append(*s.read, "read "+path+"?"+query.Encode())
	return s.scripted.Read(ctx, path, query)
}

func TestAKnownIssueLeftOutOfASplitRewritesOnlyReferencesAndNoTitle(t *testing.T) {
	t.Parallel()
	source := scripted{issues: board(demo("DEMO-1", nil)), notes: &[]string{},
		titles:  `{"issues":[{"title":"Parser"},{"title":"$5"},{"title":"$0"}]}`,
		under:   map[string][]Issue{"DEMO-1": {{Key: "DEMO-5", Project: "DEMO", Title: "Parser"}}},
		yes:     map[string]bool{"op:create": true, "this": true},
		choices: map[string]string{"parent:$0": "DEMO-1", "parent:$1": "DEMO-1", "parent:$2": "DEMO-1"}}
	want := []string{`POST issues {"parent":"DEMO-1","project":"DEMO","title":"$5"}`, `POST issues {"parent":"DEMO-1","project":"DEMO","title":"$0"}`}
	if got := planned(t, source, Request{Words: "split this into a parser, “$5” and “$0”", Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}}); !slices.Equal(got, want) {
		t.Errorf("a split that leaves out a known issue plans %s, want %s: a title is no reference", got, want)
	}
}

func TestALabelIsAddedOnlyWhenItIsNamedAndOneUnquotedWordAtMost(t *testing.T) {
	t.Parallel()
	handoff := "hand this to legion: label legion, P1, todo"
	everyWord := map[string]bool{"op:label_add": true, "op:status": true, "add:DEMO-1:to": true, "add:DEMO-1:legion": true,
		"add:DEMO-1:label": true, "add:DEMO-1:P1": true, "add:DEMO-1:todo": true, "add:DEMO-1:billing": true, "add:DEMO-1:bug": true, "add:DEMO-1:urgent": true}
	which := []string{"Which label should I add to DEMO-1?"}
	for _, tc := range []struct {
		name, words string
		labels      []string
		choices     map[string]string
		unsure      map[string]bool
		want        []string
	}{
		{"handoff-05, legion a label of the project", handoff, []string{"backup", "legion"},
			map[string]string{"add:DEMO-1": "legion", "status:DEMO-1": "todo"}, nil, []string{`PATCH DEMO-1 {"status":"todo"}`, `PATCH DEMO-1 {"labels_add":["legion"]}`}},
		{"handoff-05, legion no label yet", handoff, []string{"backup"},
			map[string]string{"word:DEMO-1": "legion", "status:DEMO-1": "todo"}, nil, []string{`PATCH DEMO-1 {"status":"todo"}`, `PATCH DEMO-1 {"labels_add":["legion"]}`}},
		{"a new label named without quotes", "add the label billing to DEMO-1", []string{"backup"},
			map[string]string{"word:DEMO-1": "billing"}, nil, []string{`PATCH DEMO-1 {"labels_add":["billing"]}`}},
		{"a new label the model is not sure of", "add the label billing to DEMO-1", []string{"backup"},
			map[string]string{"word:DEMO-1": "billing"}, map[string]bool{"word:DEMO-1": true}, which},
		{"a quoted new label", "add the label “needs design” to DEMO-1", []string{"backup"},
			map[string]string{"add:DEMO-1": "needs design"}, nil, []string{`PATCH DEMO-1 {"labels_add":["needs design"]}`}},
		{"two labels of the project", "label DEMO-1 bug and urgent", []string{"bug", "urgent"},
			map[string]string{"add:DEMO-1": "bug", "add:DEMO-1#1": "urgent"}, nil, []string{`PATCH DEMO-1 {"labels_add":["bug","urgent"]}`}},
		{"no label named", "label it", []string{"backup"}, map[string]string{}, nil, which},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := scripted{issues: board(demo("DEMO-1", func(i *Issue) { i.Labels = []string{"backup"} })), labels: tc.labels,
				yes: everyWord, choices: tc.choices, unsure: tc.unsure}
			got := planned(t, source, Request{Words: tc.words, Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}})
			kept := slices.DeleteFunc(slices.Clone(got), func(row string) bool {
				return !strings.Contains(row, "label") && !strings.Contains(row, `"status"`)
			})
			if !slices.Equal(kept, tc.want) {
				t.Errorf("%q plans %s, want %s", tc.words, got, tc.want)
			}
		})
	}
}
