//go:build testhooks

package changeplan

import (
	"context"
	"github.com/sjawhar/envoy/going"
	"slices"
	"strings"
	"testing"
)

type hiding struct {
	scripted
	hidden map[string]bool
}

func (h hiding) Issue(ctx context.Context, key string) (Issue, bool, error) {
	if h.hidden[key] {
		return Issue{}, false, nil
	}
	return h.scripted.Issue(ctx, key)
}

func (h hiding) Issues(ctx context.Context, filter Filter) ([]Issue, int, error) {
	found, _, err := h.scripted.Issues(ctx, filter)
	found = slices.DeleteFunc(found, func(issue Issue) bool { return h.hidden[issue.Key] })
	return found, len(found), err
}

func TestAnEmptyGroupIsSaidAndNeverReplacedByTheIssueItHangsOn(t *testing.T) {
	t.Parallel()
	parent := "DEMO-2"
	under := func(change func(*Issue)) func(*Issue) {
		return func(issue *Issue) {
			issue.Parent = &parent
			if change != nil {
				change(issue)
			}
		}
	}
	done := func(issue *Issue) { issue.Status = "done" }
	docs := func(issue *Issue) { issue.Labels = []string{"docs"} }
	waits := func(issue *Issue) { issue.BlockedBy = []string{"DEMO-4"} }
	for name, tc := range map[string]struct {
		words, page string
		board       []Issue
		children    []Issue
		hidden      []string
		listed      []Issue
		yes         []string
		choices     map[string]string
		scores      map[string]float64
		want        []string
		notes       []string
	}{
		"the sub-issues of an issue that has none": {
			words: "make DEMO-2's sub-issues P1", yes: []string{"op:priority", "children", "children:DEMO-2"},
			choices: map[string]string{"priority:DEMO-2": "1"},
			want:    []string{"DEMO-2 has no sub-issues."},
		},
		"the sub-issues of the page's issue": {
			words: "make its sub-issues P1", page: "DEMO-2", yes: []string{"op:priority", "children", "this", "children:DEMO-2"},
			choices: map[string]string{"priority:DEMO-2": "1"},
			want:    []string{"DEMO-2 has no sub-issues."},
		},
		"the sub-issues that the reader cannot see": {
			words: "make DEMO-2's sub-issues P1", yes: []string{"op:priority", "children", "children:DEMO-2"},
			children: []Issue{demo("DEMO-9", under(nil))}, hidden: []string{"DEMO-9"},
			choices: map[string]string{"priority:DEMO-2": "1"},
			want:    []string{"DEMO-2 has no sub-issues."},
		},
		"sub-issues of which none fits": {
			words: "close DEMO-2's open sub-issues", yes: []string{"op:status", "children", "children:DEMO-2"},
			children: []Issue{demo("DEMO-5", under(done))},
			choices:  map[string]string{"status:DEMO-2": "done"},
			want:     []string{"DEMO-2 has no sub-issue that fits."},
		},
		"sub-issues of which none fits, beside one the reader cannot see": {
			words: "close DEMO-2's open sub-issues", yes: []string{"op:status", "children", "children:DEMO-2"},
			children: []Issue{demo("DEMO-5", under(done)), demo("DEMO-9", under(nil))}, hidden: []string{"DEMO-9"},
			choices: map[string]string{"status:DEMO-2": "done"},
			want:    []string{"DEMO-2 has no sub-issue that fits."},
		},
		"an empty group beside a change that goes on": {
			words: "make DEMO-2's sub-issues P1 and close DEMO-3", yes: []string{"op:priority", "op:status", "children", "DEMO-3", "children:DEMO-2"},
			choices: map[string]string{"priority:DEMO-2": "1", "status:DEMO-3": "done"},
			want:    []string{`PATCH DEMO-3 {"status":"done"}`},
			notes:   []string{"Left out: DEMO-2 has no sub-issues"},
		},
		"an issue that is changed itself beside its empty group": {
			words: "close DEMO-2 and its sub-issues", yes: []string{"op:status", "children", "DEMO-2", "children:DEMO-2"},
			choices: map[string]string{"status:DEMO-2": "done"},
			want:    []string{`PATCH DEMO-2 {"status":"done"}`},
			notes:   []string{"Left out: DEMO-2 has no sub-issues"},
		},
		"the blockers of an issue that has none": {
			words: "remove DEMO-2's blockers", yes: []string{"op:unblock", "unblocked:DEMO-2"},
			want: []string{"DEMO-2 has no blockers."},
		},
		"the blockers of an issue that has none beside another change": {
			words: "remove DEMO-2's blockers and close DEMO-3", yes: []string{"op:unblock", "op:status", "unblocked:DEMO-2"},
			choices: map[string]string{"status:DEMO-3": "done"},
			want:    []string{`PATCH DEMO-3 {"status":"done"}`},
			notes:   []string{"Left out: DEMO-2 has no blockers"},
		},
		"the blockers of an issue that has none beside an issue that has some": {
			words: "remove DEMO-2's blockers and close DEMO-3", board: []Issue{demo("DEMO-2", nil), demo("DEMO-3", waits)},
			yes:     []string{"op:unblock", "op:status", "unblocked:DEMO-2", "unblock:DEMO-3:DEMO-4"},
			choices: map[string]string{"status:DEMO-3": "done"},
			want:    []string{`PATCH DEMO-3 {"status":"done"}`},
			notes:   []string{"Left out: DEMO-2 has no blockers"},
		},
		"the blockers of an issue that has some": {
			words: "remove DEMO-3's blockers", board: []Issue{demo("DEMO-2", nil), demo("DEMO-3", waits)},
			yes:  []string{"op:unblock", "unblocked:DEMO-3", "unblock:DEMO-3:DEMO-4"},
			want: []string{`PATCH DEMO-3 {"needs_remove":["DEMO-4"]}`},
		},
		"a sub-issue group beside a described group": {
			words: "close DEMO-2's sub-issues and all docs issues", yes: []string{"op:status", "children", "others", "children:DEMO-2", "DEMO-4", "DEMO-5"},
			children: []Issue{demo("DEMO-4", under(nil))}, listed: []Issue{demo("DEMO-5", docs)},
			choices: map[string]string{"status:" + group: "done"},
			want:    []string{`PATCH DEMO-4 {"status":"done"}`, `PATCH DEMO-5 {"status":"done"}`},
		},
		"a sub-issue group beside a described group with no match": {
			words: "close DEMO-2's sub-issues and all security issues", yes: []string{"op:status", "children", "others", "children:DEMO-2", "DEMO-4"},
			children: []Issue{demo("DEMO-4", under(nil))}, listed: []Issue{demo("DEMO-4", under(nil)), demo("DEMO-5", docs)},
			choices: map[string]string{"status:" + group: "done"},
			want:    []string{`PATCH DEMO-4 {"status":"done"}`},
			notes:   []string{"Left out: I found no issue in DEMO that fits the issues you describe"},
		},
		"the page's sub-issues beside a described group": {
			words: "close the sub-issues and all docs issues", page: "DEMO-2", yes: []string{"op:status", "children", "others", "DEMO-4", "DEMO-5"},
			children: []Issue{demo("DEMO-4", under(nil))}, listed: []Issue{demo("DEMO-5", docs)},
			choices: map[string]string{"status:" + group: "done"},
			want:    []string{`PATCH DEMO-4 {"status":"done"}`, `PATCH DEMO-5 {"status":"done"}`},
		},
		"a sub-issue that also fits the described group": {
			words: "close DEMO-2's sub-issues and all docs issues", yes: []string{"op:status", "children", "others", "children:DEMO-2", "DEMO-4", "also:DEMO-4"},
			children: []Issue{demo("DEMO-4", under(docs))}, listed: []Issue{demo("DEMO-4", under(docs))},
			choices: map[string]string{"status:" + group: "done"},
			want:    []string{`PATCH DEMO-4 {"status":"done"}`},
		},
		"a sub-issue that only perhaps fits the described group": {
			words: "close DEMO-2's sub-issues and all security issues", yes: []string{"op:status", "children", "others", "children:DEMO-2", "DEMO-4"},
			scores:   map[string]float64{"also:DEMO-4": 0.6},
			children: []Issue{demo("DEMO-4", under(docs))}, listed: []Issue{demo("DEMO-4", under(docs))},
			choices: map[string]string{"status:" + group: "done"},
			want:    []string{`PATCH DEMO-4 {"status":"done"}`},
			notes:   []string{"Left out: I found no issue in DEMO that fits the issues you describe"},
		},
		"a filter with no match beside a change that goes on": {
			words: "make every security issue P1 and close DEMO-3", yes: []string{"op:priority", "op:status", "described", "others", "DEMO-3"},
			listed:  []Issue{demo("DEMO-4", nil)},
			choices: map[string]string{"status:DEMO-3": "done"},
			want:    []string{`PATCH DEMO-3 {"status":"done"}`},
			notes:   []string{"Left out: I found no issue in DEMO that fits the issues you describe"},
		},
		"a filter with no match under a named issue": {
			words: "make the open docs issues under DEMO-2 P1", yes: []string{"op:priority", "described"},
			listed:  []Issue{demo("DEMO-4", nil)},
			choices: map[string]string{"priority:DEMO-2": "1"},
			want:    []string{"I found no issue in DEMO that fits. Which issues do you mean?"},
		},
		"the open ones under a named issue that has none": {
			words: "make the open docs issues under DEMO-2 P1", yes: []string{"op:priority", "described", "children:DEMO-2"},
			listed:  []Issue{demo("DEMO-4", nil)},
			choices: map[string]string{"priority:DEMO-2": "1"},
			want:    []string{"DEMO-2 has no sub-issues."},
		},
		"a filter with no match under a named issue, asked from another page": {
			words: "make the open docs issues under DEMO-2 P1", page: "DEMO-3", yes: []string{"op:priority", "described"},
			listed:  []Issue{demo("DEMO-4", nil)},
			choices: map[string]string{"priority:DEMO-2": "1", "priority:DEMO-3": "1"},
			want:    []string{"I found no issue in DEMO that fits. Which issues do you mean?"},
		},
		"a weak sub-issue judgment beside a named issue": {
			words: "make every security issue P1 and close DEMO-3", yes: []string{"op:priority", "op:status", "described", "others", "children", "DEMO-3"},
			listed:  []Issue{demo("DEMO-4", nil)},
			choices: map[string]string{"status:DEMO-3": "done"},
			want:    []string{`PATCH DEMO-3 {"status":"done"}`},
			notes:   []string{"Left out: I found no issue in DEMO that fits the issues you describe"},
		},
		"a filter with no match on a page": {
			words: "close the open design issues", page: "DEMO-2", yes: []string{"op:status", "described"},
			listed:  []Issue{demo("DEMO-4", nil)},
			choices: map[string]string{"status:DEMO-2": "done"},
			want:    []string{"I found no issue in DEMO that fits. Which issues do you mean?"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			yes := map[string]bool{}
			for _, id := range tc.yes {
				yes[id] = true
			}
			var notes []string
			hidden := map[string]bool{}
			for _, key := range tc.hidden {
				hidden[key] = true
			}
			issues := tc.board
			if issues == nil {
				issues = []Issue{demo("DEMO-2", nil), demo("DEMO-3", nil)}
			}
			source := hiding{scripted: scripted{
				issues: board(issues...), listed: tc.listed, yes: yes, choices: tc.choices, scores: tc.scores, notes: &notes,
				under: map[string][]Issue{"DEMO-2": tc.children},
			}, hidden: hidden}
			if got := planned(t, source, Request{Words: tc.words, Page: going.Page{Issue: tc.page, Project: "DEMO"}}); !slices.Equal(got, tc.want) {
				t.Fatalf("plan = %s, want %s", got, tc.want)
			}
			for _, note := range tc.notes {
				if !slices.Contains(notes, note) {
					t.Errorf("notes = %q, want %q among them", notes, note)
				}
			}
			for _, note := range notes {
				if strings.Contains(note, "DEMO-9") || strings.Contains(note, "DEMO-3 has no") {
					t.Errorf("note %q tells of an issue the request does not mean or the reader cannot see", note)
				}
				if empty := strings.Contains(note, "no blockers") || strings.Contains(note, "no sub-issue") || strings.Contains(note, "fits the issues you describe"); empty && !slices.Contains(tc.notes, note) {
					t.Errorf("note %q says a group is empty, want only %q", note, tc.notes)
				}
			}
		})
	}
}
