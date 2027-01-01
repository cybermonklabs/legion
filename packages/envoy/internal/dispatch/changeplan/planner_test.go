package changeplan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/question"
)

type scripted struct {
	issues  map[string]Issue
	yes     map[string]bool
	choices map[string]string
	titles  string
	listed  []Issue
	labels  []string
	scores  map[string]float64
	notes   *[]string
	steps   *[]string
	total   int
	calls   *int
	unsure  map[string]bool
	leans   map[string]bool
	text    string
	wrote   *string
	under   map[string][]Issue
	people  []Person
	shares  map[string]float64
	reads   map[string]string
	odds    map[string]map[string]float64
}

func (s scripted) Issue(_ context.Context, key string) (Issue, bool, error) {
	issue, found := s.issues[key]
	return issue, found, nil
}

func (s scripted) Issues(_ context.Context, filter Filter) ([]Issue, int, error) {
	if filter.Parent != "" && s.under != nil {
		return slices.Clone(s.under[filter.Parent]), len(s.under[filter.Parent]), nil
	}
	return slices.Clone(s.listed), max(s.total, len(s.listed)), nil
}
func (s scripted) Labels(context.Context, string) ([]string, error)          { return s.labels, nil }
func (s scripted) Closest(context.Context, string, string) ([]string, error) { return nil, nil }
func (s scripted) Text(context.Context, string) (string, error)              { return s.text, nil }
func (s scripted) People(context.Context) ([]Person, bool, error)            { return s.people, true, nil }
func (s scripted) Projects(context.Context) ([]string, bool, error) {
	return []string{"DEMO", "OPS"}, true, nil
}
func (s scripted) Write(_ context.Context, _, input string) (string, error) {
	if s.wrote != nil {
		*s.wrote = input
	}
	return s.titles, nil
}
func (s scripted) Read(_ context.Context, path string, _ url.Values) (json.RawMessage, bool, error) {
	raw, found := s.reads[path]
	return json.RawMessage(raw), found, nil
}
func (s scripted) Starts(_ context.Context, label string) error {
	if s.steps != nil {
		*s.steps = append(*s.steps, "started "+label)
	}
	return nil
}
func (s scripted) Note(_ context.Context, label string) error {
	if s.notes != nil {
		*s.notes = append(*s.notes, label)
	}
	if s.steps != nil {
		*s.steps = append(*s.steps, "ended "+label)
	}
	return nil
}
func (s scripted) Decide(_ context.Context, _ json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	found := map[string]agentloop.Decision{}
	if s.calls != nil {
		*s.calls++
	}
	for id, question := range questions {
		decision := agentloop.Decision{Choice: s.choices[id], Confidence: 1}
		var offered map[string]string
		if question.Type == "choice" {
			_ = json.Unmarshal(question.Criteria, &offered)
		}
		if odds, set := s.odds[id]; set {
			decision.Probabilities = map[string]float64{}
			for option, p := range odds {
				if _, held := offered[option]; held || offered == nil {
					decision.Probabilities[option] = p
				}
			}
			for option, p := range decision.Probabilities {
				if p > decision.Probabilities[decision.Choice] {
					decision.Choice = option
				}
			}
		}
		if question.Type == "choice" && decision.Choice == "" && offered != nil {
			decision.Choice = slices.Sorted(maps.Keys(offered))[0]
			for _, silent := range []string{unchanged, none, nobody, anyone, "open"} {
				if _, held := offered[silent]; held {
					decision.Choice = silent
					break
				}
			}
		}
		if s.unsure[id] {
			decision.Confidence = 0.4
		} else if s.leans[id] {
			decision.Confidence = 0.8
		}
		if share, set := s.shares[id]; set {
			decision.Confidence = share
		}
		if s.yes[id] || strings.HasPrefix(id, fitsOf) {
			decision.Noul = 1
		}
		if score, scored := s.scores[id]; scored {
			decision.Noul = score
		}
		found[id] = decision
	}
	return found, nil
}

func TestAFollowUpThatWaitsForItsIssueIsNotItsChild(t *testing.T) {
	t.Parallel()
	source := scripted{
		issues:  map[string]Issue{"DEMO-16": {Key: "DEMO-16", Project: "DEMO", Title: "CSV export: times out"}},
		titles:  `{"issues":[{"title":"Document the CSV limits"}]}`,
		yes:     map[string]bool{"op:create": true, "op:block": true, "this": true, "wait:$0:DEMO-16": true},
		choices: map[string]string{"project:$0": "DEMO", "parent:$0": "DEMO-16", "priority:$0": none, "assignee:$0": nobody},
	}
	request := Request{Words: "file a follow-up to this for the docs, blocked by this one", Page: going.Page{Issue: "DEMO-16", Project: "DEMO"}}
	for name, tc := range map[string]struct {
		waits bool
		want  string
	}{
		"waits for it": {true, `POST issues {"blocked_by":["DEMO-16"],"project":"DEMO","title":"Document the CSV limits"}`},
		"only follows": {false, `POST issues {"parent":"DEMO-16","project":"DEMO","title":"Document the CSV limits"}`},
	} {
		source.yes["wait:$0:DEMO-16"] = tc.waits
		outcome, err := Plan(t.Context(), source, request)
		if err != nil || outcome.Proposal == nil || len(outcome.Proposal.Changes) != 1 {
			t.Fatalf("%s: outcome = %+v, %v; want one change", name, outcome, err)
		}
		if got := shownCall(t, outcome.Proposal.Changes[0]); got != tc.want {
			t.Errorf("%s: change = %s, want %s", name, got, tc.want)
		}
	}
}

func planned(t *testing.T, source Source, request Request) []string {
	t.Helper()
	outcome, err := Plan(t.Context(), source, request)
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Proposal == nil {
		return []string{outcome.Question}
	}
	var changes []string
	for _, change := range outcome.Proposal.Changes {
		changes = append(changes, shownCall(t, change))
	}
	return changes
}

func shownCall(t *testing.T, change agentwire.PlanChange) string {
	t.Helper()
	var call struct {
		Method string          `json:"method"`
		Path   string          `json:"path"`
		Body   json.RawMessage `json:"body"`
	}
	if change.Tool != agentwire.ToolDispatch || json.Unmarshal(change.Arguments, &call) != nil {
		t.Fatalf("the plan holds %s %s, want a call of the dispatch tool", change.Tool, change.Arguments)
	}
	target := strings.TrimPrefix(strings.TrimPrefix(call.Path, "/api/v2/"), "issues/")
	if call.Body == nil {
		return call.Method + " " + target
	}
	return call.Method + " " + target + " " + string(call.Body)
}

func TestADescribedGroupIsPlannedBesideTheIssuesTheRequestNames(t *testing.T) {
	t.Parallel()
	issues := map[string]Issue{"DEMO-12": {Key: "DEMO-12", Project: "DEMO", Title: "Login"}}
	login := []Issue{{Key: "DEMO-32", Project: "DEMO", Title: "Login: session expires", Labels: []string{"bug"}}}
	for name, tc := range map[string]struct {
		words   string
		yes     map[string]bool
		choices map[string]string
		want    []string
	}{
		"a named place is not changed": {
			words:   "put the login bugs under DEMO-12",
			yes:     map[string]bool{"op:parent": true, "children": true, "described": true, "others": true, "DEMO-32": true},
			choices: map[string]string{"parent:" + group: "DEMO-12"},
			want:    []string{`PATCH DEMO-32 {"parent":"DEMO-12"}`},
		},
		"a group that waits for an issue is not put under it": {
			words:   "the login bugs wait for DEMO-12",
			yes:     map[string]bool{"op:parent": true, "op:block": true, "described": true, "others": true, "DEMO-32": true, "wait:DEMO-32:DEMO-12": true},
			choices: map[string]string{"parent:" + group: "DEMO-12"},
			want:    []string{`PATCH DEMO-32 {"needs_add":["DEMO-12"]}`},
		},
		"a named issue and a group": {
			words:   "close DEMO-12 and the login bugs",
			yes:     map[string]bool{"op:status": true, "described": true, "others": true, "DEMO-12": true, "DEMO-32": true},
			choices: map[string]string{"status:DEMO-12": "done", "status:DEMO-32": "done"},
			want:    []string{`PATCH DEMO-12 {"status":"done"}`, `PATCH DEMO-32 {"status":"done"}`},
		},
		"only the named issue": {
			words:   "close DEMO-12",
			yes:     map[string]bool{"op:status": true, "described": true, "DEMO-12": true, "DEMO-32": true},
			choices: map[string]string{"status:DEMO-12": "done"},
			want:    []string{`PATCH DEMO-12 {"status":"done"}`},
		},
	} {
		source := scripted{issues: issues, listed: login, yes: tc.yes, choices: tc.choices}
		if got := planned(t, source, Request{Words: tc.words, Page: going.Page{Project: "DEMO"}}); !slices.Equal(got, tc.want) {
			t.Errorf("%s: plan = %s, want %s", name, got, tc.want)
		}
	}
}

func TestALabelAskedForEveryNewIssueReachesEachOfThem(t *testing.T) {
	t.Parallel()
	source := scripted{
		titles:  `{"issues":[{"title":"Search is slow"},{"title":"Logo disappears"}]}`,
		labels:  []string{"bug"},
		yes:     map[string]bool{"op:create": true, "label:all:bug": true},
		choices: map[string]string{"project:$0": "DEMO", "project:$1": "DEMO", "parent:$0": none, "parent:$1": none, "priority:$0": none, "priority:$1": none, "assignee:$0": nobody, "assignee:$1": nobody},
	}
	want := []string{`POST issues {"labels":["bug"],"project":"DEMO","title":"Search is slow"}`, `POST issues {"labels":["bug"],"project":"DEMO","title":"Logo disappears"}`}
	if got := planned(t, source, Request{Words: "file bugs for: slow search; lost logo", Page: going.Page{Project: "DEMO"}}); !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
}

func TestAPlanSaysWhatItLeavesOut(t *testing.T) {
	t.Parallel()
	notes := []string{}
	source := scripted{
		issues:  map[string]Issue{"DEMO-12": {Key: "DEMO-12", Project: "DEMO"}},
		yes:     map[string]bool{"op:status": true, "beyond": true},
		choices: map[string]string{"status:DEMO-12": "done"}, notes: &notes,
	}
	planned(t, source, Request{Words: "close DEMO-12 and comment that it shipped"})
	if !slices.ContainsFunc(notes, func(note string) bool { return strings.HasPrefix(note, "Left out: ") }) {
		t.Fatalf("steps = %q, want one that says what is left out", notes)
	}
}

func TestARequestOutsideAProjectIsAskedForItsIssue(t *testing.T) {
	t.Parallel()
	source := scripted{yes: map[string]bool{"op:priority": true, "this": true}}
	outcome, err := Plan(t.Context(), source, Request{Words: "set this to p1"})
	if err != nil {
		t.Fatal(err)
	}
	if want := "Which issue do you mean? Give its key, or the project to look in."; outcome.Question != want {
		t.Fatalf("question = %q, want %q", outcome.Question, want)
	}
}

func TestAWordShapedLikeAKeyIsNotAlwaysAnIssue(t *testing.T) {
	t.Parallel()
	source := scripted{
		titles: `{"issues":[{"title":"UTF-8 names break the export"}]}`,
		yes:    map[string]bool{"op:create": true},
	}
	request := Request{Words: "file a bug: UTF-8 names break the export", Page: going.Page{Project: "DEMO"}}
	if got, want := planned(t, source, request), []string{`POST issues {"project":"DEMO","title":"UTF-8 names break the export"}`}; !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
	source.yes = map[string]bool{"op:status": true, "key:DEMO-99": true}
	for _, words := range []string{"close DEMO-99", "close demo-0099"} {
		if got, want := planned(t, source, Request{Words: words, Page: going.Page{Project: "DEMO"}}), "I cannot find DEMO-99. Which issue do you mean?"; got[0] != want {
			t.Fatalf("answer to %q = %q, want %q", words, got, want)
		}
	}
}

func TestSubIssuesCloseBeforeTheirParent(t *testing.T) {
	t.Parallel()
	parent := "DEMO-1"
	issues := map[string]Issue{"DEMO-1": {Key: "DEMO-1", Project: "DEMO"}, "DEMO-2": {Key: "DEMO-2", Project: "DEMO", Parent: &parent}}
	for status, want := range map[string][]string{
		"done": {`PATCH DEMO-2 {"status":"done"}`, `PATCH DEMO-1 {"status":"done"}`},
		"todo": {`PATCH DEMO-1 {"status":"todo"}`, `PATCH DEMO-2 {"status":"todo"}`},
	} {
		source := scripted{issues: issues, yes: map[string]bool{"op:status": true},
			choices: map[string]string{"status:DEMO-1": status, "status:DEMO-2": status}}
		if got := planned(t, source, Request{Words: "move DEMO-1 and DEMO-2"}); !slices.Equal(got, want) {
			t.Errorf("%s: plan = %s, want %s", status, got, want)
		}
	}
}

func TestAnAnswerOutsideItsChoicesPlansNothing(t *testing.T) {
	t.Parallel()
	calls := 0
	source := scripted{issues: map[string]Issue{"DEMO-1": {Key: "DEMO-1", Project: "DEMO"}},
		yes: map[string]bool{"op:priority": true}, choices: map[string]string{"priority:DEMO-1": "P2"}, calls: &calls}
	_, err := Plan(t.Context(), source, Request{Words: "set DEMO-1 to P2"})
	var fault ModelFault
	if !errors.As(err, &fault) || fault.Fault != agentloop.FaultMalformed || calls != 1+decisionTries {
		t.Fatalf("Plan = %v after %d decisions, want a malformed answer after %d", err, calls, 1+decisionTries)
	}
}

func TestALargeGroupIsSearchedNearestFirstAndSaysSo(t *testing.T) {
	t.Parallel()
	var listed []Issue
	for at := range 300 {
		listed = append(listed, Issue{Key: fmt.Sprintf("DEMO-%d", at+1), Project: "DEMO", Title: "Export page"})
	}
	listed = append(listed, Issue{Key: "DEMO-900", Project: "DEMO", Title: "Login: remember me is ignored"})
	var notes []string
	source := scripted{listed: listed, total: 4000, notes: &notes,
		yes: map[string]bool{"op:priority": true, "described": true, "DEMO-900": true}, choices: map[string]string{"priority:" + group: "1"}}
	request := Request{Words: "set the login issues to P1", Page: going.Page{Project: "DEMO"}}
	if got, want := planned(t, source, request), []string{`PATCH DEMO-900 {"priority":1}`}; !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
	if want := "Checked only the 240 of 4000 issues in DEMO closest to your words, so others may fit too"; !slices.Contains(notes, want) {
		t.Fatalf("steps = %q, want %q", notes, want)
	}
	source.yes = map[string]bool{"op:priority": true, "described": true}
	if got := planned(t, source, request)[0]; !strings.HasPrefix(got, "I looked at the 240 issues closest to your words, out of 4000 in DEMO") {
		t.Fatalf("answer = %q, want one that says how many issues it looked at", got)
	}
}

func TestTwoIssuesNeverBlockEachOther(t *testing.T) {
	t.Parallel()
	source := scripted{
		issues: map[string]Issue{"DEMO-1": {Key: "DEMO-1", Project: "DEMO"}, "DEMO-2": {Key: "DEMO-2", Project: "DEMO"}},
		yes:    map[string]bool{"op:block": true, "wait:DEMO-1:DEMO-2": true, "wait:DEMO-2:DEMO-1": true},
	}
	got := planned(t, source, Request{Words: "make DEMO-1 block DEMO-2"})
	if want := []string{`PATCH DEMO-2 {"needs_add":["DEMO-1"]}`}; !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
	source.titles = `{"issues":[{"title":"Document it"}]}`
	source.yes = map[string]bool{"op:create": true, "op:block": true, "wait:$0:DEMO-1": true}
	source.scores = map[string]float64{"wait:DEMO-1:$0": 0.8}
	got = planned(t, source, Request{Words: "file a docs task that waits for DEMO-1"})
	if want := []string{`POST issues {"blocked_by":["DEMO-1"],"project":"DEMO","title":"Document it"}`}; !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
}

func TestABlockIsPlannedForAnIssueThatIsNotATarget(t *testing.T) {
	t.Parallel()
	issue := func(key string, blockers ...string) Issue {
		return Issue{Key: key, Project: "DEMO", Title: "Title of " + key, BlockedBy: blockers}
	}
	for name, tc := range map[string]struct {
		words, page string
		issues      []Issue
		scores      map[string]float64
		want        []string
	}{
		"the page's issue waits": {
			words: "DEMO-2 blocks this", page: "DEMO-1", issues: []Issue{issue("DEMO-1"), issue("DEMO-2")},
			scores: map[string]float64{"op:block": 1, "this": 0.4, "wait:DEMO-1:DEMO-2": 0.6, "wait:DEMO-2:DEMO-1": 0.1},
			want:   []string{`PATCH DEMO-1 {"needs_add":["DEMO-2"]}`},
		},
		"the stronger direction holds": {
			words: "make this block DEMO-2", page: "DEMO-1", issues: []Issue{issue("DEMO-1"), issue("DEMO-2")},
			scores: map[string]float64{"op:block": 1, "wait:DEMO-1:DEMO-2": 0.8, "wait:DEMO-2:DEMO-1": 0.9},
			want:   []string{`PATCH DEMO-2 {"needs_add":["DEMO-1"]}`},
		},
		"the page's issue no longer waits": {
			words: "DEMO-2 does not block this any more", page: "DEMO-1", issues: []Issue{issue("DEMO-1", "DEMO-2"), issue("DEMO-2")},
			scores: map[string]float64{"op:unblock": 1, "this": 0.4, "unblocked:DEMO-1": 0.9, "unblock:DEMO-1:DEMO-2": 0.9},
			want:   []string{`PATCH DEMO-1 {"needs_remove":["DEMO-2"]}`},
		},
		"of several pairs, the likeliest holds when none is clear": {
			words: "DEMO-1 waits for DEMO-2, close DEMO-3", issues: []Issue{issue("DEMO-1"), issue("DEMO-2"), issue("DEMO-3")},
			scores: map[string]float64{"op:block": 1, "wait:DEMO-1:DEMO-2": 0.69, "wait:DEMO-3:DEMO-2": 0.6},
			want:   []string{`PATCH DEMO-1 {"needs_add":["DEMO-2"]}`},
		},
		"of several pairs, one that is not clear is left out": {
			words: "DEMO-1 waits for DEMO-2, close DEMO-3", issues: []Issue{issue("DEMO-1"), issue("DEMO-2"), issue("DEMO-3")},
			scores: map[string]float64{"op:block": 1, "wait:DEMO-1:DEMO-2": 0.9, "wait:DEMO-3:DEMO-2": 0.6},
			want:   []string{`PATCH DEMO-1 {"needs_add":["DEMO-2"]}`},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			held := map[string]Issue{}
			for _, one := range tc.issues {
				held[one.Key] = one
			}
			if got := planned(t, scripted{issues: held, scores: tc.scores}, Request{Words: tc.words, Page: going.Page{Issue: tc.page, Project: "DEMO"}}); !slices.Equal(got, tc.want) {
				t.Fatalf("plan = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestAnIssueNamedForItsRoleKeepsItsOwnValues(t *testing.T) {
	t.Parallel()
	source := scripted{
		issues:  map[string]Issue{"DEMO-1": {Key: "DEMO-1", Project: "DEMO"}, "DEMO-2": {Key: "DEMO-2", Project: "DEMO"}},
		yes:     map[string]bool{"op:block": true, "op:priority": true, "this": true, "wait:DEMO-2:DEMO-1": true, "itself:DEMO-1": true},
		leans:   map[string]bool{"priority:DEMO-2": true},
		choices: map[string]string{"priority:DEMO-1": "0", "priority:DEMO-2": "0"},
	}
	request := Request{Words: "P0 for this, and it blocks DEMO-2", Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}}
	want := []string{`PATCH DEMO-1 {"priority":0}`, `PATCH DEMO-2 {"needs_add":["DEMO-1"]}`}
	if got := planned(t, source, request); !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
	delete(source.yes, "itself:DEMO-1")
	if got := planned(t, source, request); !slices.Equal(got, want) {
		t.Fatalf("with a doubtful role and a sure value, plan = %s, want %s", got, want)
	}
}

func TestAWeakMoveBesideABlockIsNotPlanned(t *testing.T) {
	t.Parallel()
	source := scripted{
		issues:  map[string]Issue{"DEMO-1": {Key: "DEMO-1", Project: "DEMO"}, "DEMO-2": {Key: "DEMO-2", Project: "DEMO"}},
		choices: map[string]string{"parent:DEMO-2": "DEMO-1"},
	}
	request := Request{Words: "block this on DEMO-2", Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}}
	block, move := `PATCH DEMO-1 {"needs_add":["DEMO-2"]}`, `PATCH DEMO-2 {"parent":"DEMO-1"}`
	for weight, want := range map[float64][]string{0.55: {block}, 0.8: {move, block}} {
		source.scores = map[string]float64{"op:block": 0.9, "op:parent": weight, "wait:DEMO-1:DEMO-2": 0.9}
		if got := planned(t, source, request); !slices.Equal(got, want) {
			t.Errorf("a move of weight %g plans %s, want %s", weight, got, want)
		}
	}
}

func TestAValueTheModelIsNotSureOfIsNotPlanned(t *testing.T) {
	t.Parallel()
	source := scripted{
		issues:  map[string]Issue{"DEMO-1": {Key: "DEMO-1", Project: "DEMO", BlockedBy: []string{"DEMO-2"}}, "DEMO-2": {Key: "DEMO-2", Project: "DEMO"}},
		yes:     map[string]bool{"op:unblock": true, "op:status": true, "op:parent": true, "this": true, "itself:DEMO-1": true, "unblocked:DEMO-1": true, "unblock:DEMO-1:DEMO-2": true},
		choices: map[string]string{"status:DEMO-1": "in_progress", "parent:DEMO-1": "DEMO-2"},
	}
	request := Request{Words: "take DEMO-2 off this", Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}}
	sure := []string{`PATCH DEMO-1 {"needs_remove":["DEMO-2"]}`, `PATCH DEMO-1 {"status":"in_progress"}`, `PATCH DEMO-1 {"parent":"DEMO-2"}`}
	if got := planned(t, source, request); !slices.Equal(got, sure) {
		t.Fatalf("plan = %s, want %s", got, sure)
	}
	source.unsure = map[string]bool{"status:DEMO-1": true, "parent:DEMO-1": true}
	if got := planned(t, source, request); !slices.Equal(got, sure[:1]) {
		t.Fatalf("plan = %s, want %s", got, sure[:1])
	}
}

func TestATieToANewIssueMustBeFirm(t *testing.T) {
	t.Parallel()
	source := scripted{
		issues: map[string]Issue{"DEMO-1": {Key: "DEMO-1", Project: "DEMO"}, "DEMO-2": {Key: "DEMO-2", Project: "DEMO"}},
		titles: `{"issues":[{"title":"Write the parser"}]}`,
	}
	request := Request{Words: "split a parser off this, and it blocks DEMO-2", Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}}
	for tie, want := range map[float64]string{0.8: `PATCH DEMO-2 {"needs_add":["DEMO-1"]}`, 0.95: `PATCH DEMO-2 {"needs_add":["$0","DEMO-1"]}`} {
		source.scores = map[string]float64{"op:create": 1, "op:block": 1, "wait:DEMO-2:DEMO-1": 0.95, "wait:DEMO-2:$0": tie}
		if got := planned(t, source, request); len(got) != 2 || got[1] != want {
			t.Errorf("a tie of %g plans %s, want %s last", tie, got, want)
		}
	}
}

func TestABlockThatIsLeftOutIsSaid(t *testing.T) {
	t.Parallel()
	const unclear = "Left out: I could not tell which issue blocks which"
	for name, tc := range map[string]struct {
		words string
		yes   map[string]bool
		want  []string
		says  string
	}{
		"no pair is likely":         {"this waits for legal, close DEMO-2", map[string]bool{"op:block": true, "op:status": true, "itself:DEMO-2": true}, []string{`PATCH DEMO-2 {"status":"done"}`}, unclear},
		"an unblock is not a block": {"close DEMO-2, it no longer blocks this", map[string]bool{"op:block": true, "op:unblock": true, "op:status": true, "itself:DEMO-2": true}, []string{`PATCH DEMO-2 {"status":"done"}`}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var notes []string
			source := scripted{
				issues: map[string]Issue{"DEMO-1": {Key: "DEMO-1", Project: "DEMO"}, "DEMO-2": {Key: "DEMO-2", Project: "DEMO"}},
				yes:    tc.yes, notes: &notes, choices: map[string]string{"status:DEMO-2": "done"},
			}
			if got := planned(t, source, Request{Words: tc.words, Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}}); !slices.Equal(got, tc.want) {
				t.Fatalf("plan = %s, want %s", got, tc.want)
			}
			if slices.Contains(notes, unclear) != (tc.says != "") {
				t.Fatalf("notes = %q, want %q", notes, tc.says)
			}
		})
	}
}

func TestANewIssuesStatusDoesNotHideItsBlock(t *testing.T) {
	t.Parallel()
	source := scripted{
		issues: map[string]Issue{"DEMO-1": {Key: "DEMO-1", Project: "DEMO"}},
		titles: `{"issues":[{"title":"Change the schema"}]}`,
		yes:    map[string]bool{"op:create": true, "op:block": true, "op:status": true, "described": true, "others": true, "wait:DEMO-1:$0": true},
	}
	got := planned(t, source, Request{Words: "file a schema change that blocks DEMO-1, and close the login bugs", Page: going.Page{Project: "DEMO"}})
	if want := []string{`POST issues {"project":"DEMO","title":"Change the schema"}`, `PATCH DEMO-1 {"needs_add":["$0"]}`}; !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
}

func TestANewIssueCannotWaitForALaterOne(t *testing.T) {
	t.Parallel()
	var notes []string
	source := scripted{
		titles: `{"issues":[{"title":"Ship it"},{"title":"Test it"}]}`, notes: &notes,
		yes: map[string]bool{"op:create": true, "op:block": true, "wait:$0:$1": true},
	}
	got := planned(t, source, Request{Words: "file ship it and test it, ship waits for test", Page: going.Page{Project: "DEMO"}})
	if want := []string{`POST issues {"project":"DEMO","title":"Ship it"}`, `POST issues {"project":"DEMO","title":"Test it"}`}; !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
	if want := "Left out: “Ship it” cannot wait for “Test it”, which this plan makes after it"; !slices.Contains(notes, want) {
		t.Fatalf("notes = %q, want %q", notes, want)
	}
}

func TestAPageWhoseIssueThePersonMayNotReadNamesNoIssue(t *testing.T) {
	t.Parallel()
	source := scripted{yes: map[string]bool{"op:status": true, "children": true, "this": true}}
	got := planned(t, source, Request{Words: "close the sub-issues of this", Page: going.Page{Issue: "DEMO-7", Project: "DEMO"}})
	if want := "Which issue do you mean? Give its key, or ask from its page."; len(got) != 1 || got[0] != want {
		t.Fatalf("answer = %q, want %q", got, want)
	}
}

func TestThisOnAProjectsPageAsksWhichIssue(t *testing.T) {
	t.Parallel()
	source := scripted{listed: []Issue{{Key: "DEMO-1", Project: "DEMO", Title: "Export page"}},
		yes: map[string]bool{"op:status": true, "this": true, "DEMO-1": true}, choices: map[string]string{"status:DEMO-1": "done", "status:" + group: "done"}}
	which := "Which issue do you mean? Give its key, or ask from its page."
	if got := planned(t, source, Request{Words: "close this", Page: going.Page{Project: "DEMO"}})[0]; got != which {
		t.Fatalf("answer = %q, want %q", got, which)
	}
	source.yes = map[string]bool{"op:status": true, "DEMO-1": true}
	for _, tc := range []struct {
		this, described float64
		want            string
	}{{0.8, 0.55, which}, {0.55, 0.8, `PATCH DEMO-1 {"status":"done"}`}} {
		source.scores = map[string]float64{"this": tc.this, "described": tc.described}
		if got := planned(t, source, Request{Words: "close this export page", Page: going.Page{Project: "DEMO"}})[0]; got != tc.want {
			t.Errorf("this %v and described %v plan %q, want %q", tc.this, tc.described, got, tc.want)
		}
	}
}

func TestTypingUnblockTakesAWeakYes(t *testing.T) {
	t.Parallel()
	source := scripted{
		issues: map[string]Issue{"DEMO-1": {Key: "DEMO-1", Project: "DEMO", Title: "Export page", BlockedBy: []string{"DEMO-2"}}},
		scores: map[string]float64{"op:unblock": 0.45, "unblocked:DEMO-1": 0.9, "unblock:DEMO-1:DEMO-2": 0.9},
	}
	remove := `PATCH DEMO-1 {"needs_remove":["DEMO-2"]}`
	if got := planned(t, source, Request{Words: "unblock DEMO-1"})[0]; got != remove {
		t.Errorf("unblock plans %q, want %q", got, remove)
	}
	if got := planned(t, source, Request{Words: "look at DEMO-1"})[0]; got == remove {
		t.Errorf("a request without the word plans %q on a weak yes", got)
	}
}

func TestAWordIsALabelOnlyWhenTheProjectOrTheRequestSaysSo(t *testing.T) {
	t.Parallel()
	for words, tc := range map[string]struct {
		choices map[string]string
		want    []string
	}{
		"make DEMO-1 P1":         {map[string]string{}, []string{"Which label should I add to DEMO-1?"}},
		"DEMO-1 is a P1 bug":     {map[string]string{"add:DEMO-1": "bug"}, []string{`PATCH DEMO-1 {"labels_add":["bug"]}`}},
		"label DEMO-1 with “P1”": {map[string]string{"add:DEMO-1": "P1"}, []string{`PATCH DEMO-1 {"labels_add":["P1"]}`}},
		"label DEMO-1 with P1":   {map[string]string{"word:DEMO-1": "with"}, []string{"Which label should I add to DEMO-1?"}},
		"add sev-0 to demo-0099": {map[string]string{"add:DEMO-99": "sev-0"}, []string{`PATCH DEMO-99 {"labels_add":["sev-0"]}`}},
	} {
		source := scripted{
			issues:  map[string]Issue{"DEMO-1": {Key: "DEMO-1", Project: "DEMO", Title: "Emoji reactions"}, "DEMO-99": {Key: "DEMO-99", Project: "DEMO", Title: "Sound"}},
			labels:  []string{"bug", "sev-0"},
			yes:     map[string]bool{"op:label_add": true},
			choices: tc.choices,
			unsure:  map[string]bool{"word:DEMO-1": true},
		}
		if got := planned(t, source, Request{Words: words}); !slices.Equal(got, tc.want) {
			t.Errorf("%q plans %s, want %s", words, got, tc.want)
		}
	}
}

func TestAWeakLabelYesBesideAnotherChangeIsDroppedAndAPlainOneAsks(t *testing.T) {
	t.Parallel()
	which := []string{"Which label should I add to DEMO-10?"}
	for _, tc := range []struct {
		words    string
		labelAdd float64
		priority bool
		want     []string
	}{
		{"Set DEMO-10 to P2.", 0.56, true, []string{`PATCH DEMO-10 {"priority":2}`}},
		{"Set DEMO-10 to P2.", 0.66, true, []string{`PATCH DEMO-10 {"priority":2}`}},
		{"Set DEMO-10 to P2 and label it", 0.87, true, which},
		{"Set DEMO-10 to P2 and label it", 0.95, true, which},
		{"Label DEMO-10.", 0.80, false, which},
	} {
		source := scripted{
			issues:  map[string]Issue{"DEMO-10": {Key: "DEMO-10", Project: "DEMO", Title: "Export: PDF layout", Priority: new(3)}},
			labels:  []string{"export", "pdf"},
			scores:  map[string]float64{"op:label_add": tc.labelAdd},
			yes:     map[string]bool{"op:priority": tc.priority},
			choices: map[string]string{"priority:DEMO-10": "2"},
		}
		if got := planned(t, source, Request{Words: tc.words, Page: going.Page{Project: "DEMO"}}); !slices.Equal(got, tc.want) {
			t.Errorf("%q with label_add %.2f plans %s, want %s", tc.words, tc.labelAdd, got, tc.want)
		}
	}
}

// TestEachReadOfAPlanStartsBeforeItEnds plans a change of an issue the words name on the page of
// another, and reads the steps the planner shows: each read shows its start right before its end,
// and no line of a read ends that did not start.
func TestEachReadOfAPlanStartsBeforeItEnds(t *testing.T) {
	t.Parallel()
	var steps []string
	source := scripted{issues: board(demo("DEMO-1", nil), demo("DEMO-7", nil)), yes: map[string]bool{"op:status": true},
		scores: map[string]float64{"op:status": 1}, choices: map[string]string{"status": "done"}, steps: &steps}
	planned(t, source, Request{Words: "close DEMO-1", Page: going.Page{Issue: "DEMO-7", Project: "DEMO"}, Selected: []string{"DEMO-7"}})
	for _, want := range [][2]string{{"started Read DEMO-1", "ended Read DEMO-1"}, {"started Read DEMO-7", "ended Read DEMO-7"},
		{"started Read the selected issues", "ended Read 1 selected issue"}} {
		started, ended := slices.Index(steps, want[0]), slices.Index(steps, want[1])
		if started < 0 || ended != started+1 {
			t.Errorf("the planner's steps are %q, want %q right before %q", steps, want[0], want[1])
		}
	}
	open := ""
	for _, step := range steps {
		label, starts := strings.CutPrefix(step, "started ")
		switch {
		case starts && open != "":
			t.Errorf("the read %q starts while %q has not ended: %q", label, open, steps)
		case starts:
			open = label
		case open != "":
			if running, known := question.RunningLabel(strings.TrimPrefix(step, "ended ")); !known || running == strings.TrimPrefix(step, "ended ") {
				t.Errorf("the read that started as %q ends as %q, which has no running form", open, step)
			}
			open = ""
		case strings.HasPrefix(step, "ended Read"):
			t.Errorf("the read %q ends with no start: %q", step, steps)
		}
	}
}
