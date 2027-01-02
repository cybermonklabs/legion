//go:build testhooks

package changeplan

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
)

func TestAValueForANamedIssueIsNoNewIssue(t *testing.T) {
	t.Parallel()
	issues := map[string]Issue{
		"DEMO-2": {Key: "DEMO-2", Project: "DEMO", Title: "Login loops"},
		"DEMO-3": {Key: "DEMO-3", Project: "DEMO", Title: "Dark mode"},
	}
	written := `{"issues":[{"title":"Write the docs"}]}`
	for name, tc := range map[string]struct {
		words, page, titles string
		yes                 []string
		choices             map[string]string
		want                []string
	}{
		"a priority for a key": {
			words: "make DEMO-2 P1", yes: []string{"op:create", "op:priority"},
			choices: map[string]string{"priority:DEMO-2": "1"},
			want:    []string{`PATCH DEMO-2 {"priority":1}`},
		},
		"a priority for the page's issue": {
			words: "make this P1", page: "DEMO-2", yes: []string{"op:create", "op:priority", "this"},
			choices: map[string]string{"priority:DEMO-2": "1"},
			want:    []string{`PATCH DEMO-2 {"priority":1}`},
		},
		"a parent for a key": {
			words: "make DEMO-3 a sub-issue of DEMO-2", yes: []string{"op:create", "op:parent"},
			choices: map[string]string{"parent:DEMO-3": "DEMO-2"},
			want:    []string{`PATCH DEMO-3 {"parent":"DEMO-2"}`},
		},
		"a sub-issue to add stays new": {
			words: "add a sub-issue to DEMO-2 for the docs", titles: written, yes: []string{"op:create", "op:parent"},
			choices: map[string]string{"project:$0": "DEMO", "parent:$0": "DEMO-2"},
			want:    []string{`POST issues {"parent":"DEMO-2","project":"DEMO","title":"Write the docs"}`},
		},
		"a sub-issue that an issue needs stays new": {
			words: "DEMO-2 needs a sub-issue for the docs", titles: written, yes: []string{"op:create", "op:parent"},
			choices: map[string]string{"project:$0": "DEMO", "parent:$0": "DEMO-2"},
			want:    []string{`POST issues {"parent":"DEMO-2","project":"DEMO","title":"Write the docs"}`},
		},
		"a follow-up to file beside a priority stays new": {
			words: "file a follow-up for DEMO-2 and make DEMO-2 P1", titles: written, yes: []string{"op:create", "op:priority"},
			choices: map[string]string{"project:$0": "DEMO", "parent:$0": "DEMO-2", "priority:DEMO-2": "1"},
			want:    []string{`POST issues {"parent":"DEMO-2","project":"DEMO","title":"Write the docs"}`, `PATCH DEMO-2 {"priority":1}`},
		},
		"a problem to capture under an issue stays new": {
			words: "capture the PDF export timeout under DEMO-2", titles: written, yes: []string{"op:create", "op:parent"},
			choices: map[string]string{"project:$0": "DEMO", "parent:$0": "DEMO-2"},
			want:    []string{`POST issues {"parent":"DEMO-2","project":"DEMO","title":"Write the docs"}`},
		},
		"a problem to record beside a priority stays new": {
			words: "record the PDF export timeout under DEMO-2 and make DEMO-2 P1", titles: written, yes: []string{"op:create", "op:priority"},
			choices: map[string]string{"project:$0": "DEMO", "parent:$0": "DEMO-2", "priority:DEMO-2": "1"},
			want:    []string{`POST issues {"parent":"DEMO-2","project":"DEMO","title":"Write the docs"}`, `PATCH DEMO-2 {"priority":1}`},
		},
		"a follow-up an issue owns stays new": {
			words: "create DEMO-2's follow-up and make DEMO-2 P1", titles: written, yes: []string{"op:create", "op:priority"},
			choices: map[string]string{"project:$0": "DEMO", "parent:$0": "DEMO-2", "priority:DEMO-2": "1"},
			want:    []string{`POST issues {"parent":"DEMO-2","project":"DEMO","title":"Write the docs"}`, `PATCH DEMO-2 {"priority":1}`},
		},
		"a follow-up an issue owns, made beside a priority, stays new": {
			words: "make DEMO-2's follow-up and make DEMO-2 P1", titles: written, yes: []string{"op:create", "op:priority"},
			choices: map[string]string{"project:$0": "DEMO", "parent:$0": "DEMO-2", "priority:DEMO-2": "1"},
			want:    []string{`POST issues {"parent":"DEMO-2","project":"DEMO","title":"Write the docs"}`, `PATCH DEMO-2 {"priority":1}`},
		},
		"a value of an issue it owns is no new issue": {
			words: "make DEMO-2’s priority P1", yes: []string{"op:create", "op:priority"},
			choices: map[string]string{"priority:DEMO-2": "1"},
			want:    []string{`PATCH DEMO-2 {"priority":1}`},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			yes := map[string]bool{}
			for _, id := range tc.yes {
				yes[id] = true
			}
			source := scripted{issues: issues, yes: yes, choices: tc.choices, titles: tc.titles}
			if got := planned(t, source, Request{Words: tc.words, Page: going.Page{Issue: tc.page, Project: "DEMO"}}); !slices.Equal(got, tc.want) {
				t.Fatalf("plan = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestTheWordsForANewIssue(t *testing.T) {
	t.Parallel()
	for words, want := range map[string]bool{
		"make DEMO-2 P1":                                 false,
		"make this P1 and it blocks DEMO-3":              false,
		"make DEMO-3 a sub-issue of DEMO-2":              false,
		"make it a P1 issue":                             false,
		"open DEMO-2 again and add DEMO-3 to it":         false,
		"note that DEMO-2 is blocked by DEMO-3":          false,
		"track DEMO-3 under DEMO-2":                      false,
		"file a bug for the login loop":                  true,
		"add a sub-issue to DEMO-2":                      true,
		"DEMO-2 needs two docs tasks":                    true,
		"split DEMO-2 in two":                            true,
		"put it under DEMO-2 as a new one":               true,
		"log the PDF timeout under DEMO-2":               true,
		"track the PDF timeout under DEMO-2":             true,
		"jot down the PDF timeout under DEMO-2":          true,
		"note the PDF timeout under DEMO-2, make it P1":  true,
		"make DEMO-2's priority P1":                      false,
		"create DEMO-2's follow-up":                      true,
		"file DEMO-2’s two docs tasks":                   true,
		"make DEMO-2's sub-issues P1":                    false,
		"make DEMO-2’s children P1":                      false,
		"make DEMO-2's follow-up and make DEMO-2 P1":     true,
		"make DEMO-2’s two docs tasks and set DEMO-2 P1": true,
	} {
		if got := asksForNew(words); got != want {
			t.Errorf("asksForNew(%q) = %v, want %v", words, got, want)
		}
	}
}

func TestAnIssueNamedByItsTitleTakesItsRole(t *testing.T) {
	t.Parallel()
	issues := map[string]Issue{
		"DEMO-2": {Key: "DEMO-2", Project: "DEMO", Title: "Login loops"},
		"DEMO-3": {Key: "DEMO-3", Project: "DEMO", Title: "Dark mode"},
	}
	listed := []Issue{
		{Key: "DEMO-1", Project: "DEMO", Title: "Set up the build pipeline", Status: "done"},
		{Key: "DEMO-6", Project: "DEMO", Title: "Navigation light wiring", Labels: []string{"hardware"}},
		{Key: "DEMO-7", Project: "DEMO", Title: "Navigation light test", Labels: []string{"hardware"}},
		{Key: "DEMO-8", Project: "DEMO", Title: "Login loops on Safari", Labels: []string{"bug"}},
		{Key: "DEMO-9", Project: "DEMO", Title: "Search drops accents", Labels: []string{"bug"}},
		issues["DEMO-2"], issues["DEMO-3"],
	}
	for name, tc := range map[string]struct {
		words, page, titles string
		yes                 []string
		choices             map[string]string
		want                []string
	}{
		"the blocker": {
			words: "the Navigation light test issue blocks DEMO-2", yes: []string{"op:block", "titled", "titled:DEMO-7", "wait:DEMO-2:DEMO-7"},
			want: []string{`PATCH DEMO-2 {"needs_add":["DEMO-7"]}`},
		},
		"the blocker, when a block names one issue alone": {
			words: "the Navigation light test issue blocks DEMO-2", yes: []string{"op:block", "titled:DEMO-7", "wait:DEMO-2:DEMO-7"},
			want: []string{`PATCH DEMO-2 {"needs_add":["DEMO-7"]}`},
		},
		"the blocked issue": {
			words: "DEMO-2 blocks the Navigation light test issue", yes: []string{"op:block", "titled", "titled:DEMO-7", "wait:DEMO-7:DEMO-2"},
			want: []string{`PATCH DEMO-7 {"needs_add":["DEMO-2"]}`},
		},
		"the parent": {
			words: "put DEMO-3 under the Navigation light test issue", yes: []string{"op:parent", "titled", "titled:DEMO-7"},
			choices: map[string]string{"parent:DEMO-3": "DEMO-7"},
			want:    []string{`PATCH DEMO-3 {"parent":"DEMO-7"}`},
		},
		"the parent, when a move names one issue alone": {
			words: "put DEMO-3 under the Navigation light test issue", yes: []string{"op:parent", "titled:DEMO-7"},
			choices: map[string]string{"parent:DEMO-3": "DEMO-7"},
			want:    []string{`PATCH DEMO-3 {"parent":"DEMO-7"}`},
		},
		"the parent of a sub-issue": {
			words: "make DEMO-3 a sub-issue of the Navigation light test issue", yes: []string{"op:create", "op:parent", "titled", "titled:DEMO-7"},
			choices: map[string]string{"parent:DEMO-3": "DEMO-7"},
			want:    []string{`PATCH DEMO-3 {"parent":"DEMO-7"}`},
		},
		"the issue to split": {
			words: "split the Navigation light test issue into a hardware check and a software check", yes: []string{"op:create", "titled", "titled:DEMO-7"},
			titles:  `{"issues":[{"title":"Check the hardware"},{"title":"Check the software"}]}`,
			choices: map[string]string{"project:$0": "DEMO", "project:$1": "DEMO", "parent:$0": "DEMO-7", "parent:$1": "DEMO-7"},
			want:    []string{`POST issues {"parent":"DEMO-7","project":"DEMO","title":"Check the hardware"}`, `POST issues {"parent":"DEMO-7","project":"DEMO","title":"Check the software"}`},
		},
		"the parent of a new issue": {
			words: "file a follow-up under the Navigation light test issue for the battery check", yes: []string{"op:create", "titled", "titled:DEMO-7"},
			titles:  `{"issues":[{"title":"Check the battery"}]}`,
			choices: map[string]string{"project:$0": "DEMO", "parent:$0": "DEMO-7"},
			want:    []string{`POST issues {"parent":"DEMO-7","project":"DEMO","title":"Check the battery"}`},
		},
		"a blocker by a title that no issue has": {
			words: "the Navigation light battery issue blocks DEMO-2", yes: []string{"op:block", "titled", "wait:DEMO-2:DEMO-7"},
			want: []string{"I found no issue by that title. Which issue do you mean? Give its key."},
		},
		"a parent by a title that no issue has": {
			words: "put DEMO-3 under the Navigation light battery issue", yes: []string{"op:parent", "titled"},
			choices: map[string]string{"parent:DEMO-3": "DEMO-7"},
			want:    []string{"I found no issue by that title. Which issue do you mean? Give its key."},
		},
		"a new issue under a title that no issue has": {
			words: "file a follow-up under the Navigation light battery issue for the fuse check", yes: []string{"op:create", "titled"},
			titles:  `{"issues":[{"title":"Check the fuse"}]}`,
			choices: map[string]string{"project:$0": "DEMO", "parent:$0": "DEMO-7"},
			want:    []string{"I found no issue by that title. Which issue do you mean? Give its key."},
		},
		"a new issue under a key, when the title judgment errs": {
			words: "put the PDF export timeout under DEMO-2 as a new issue", yes: []string{"op:create", "titled"},
			titles:  `{"issues":[{"title":"PDF export times out"}]}`,
			choices: map[string]string{"project:$0": "DEMO", "parent:$0": "DEMO-2"},
			want:    []string{`POST issues {"parent":"DEMO-2","project":"DEMO","title":"PDF export times out"}`},
		},
		"no title search for the blocker of a new issue": {
			words: "file a docs task that waits for DEMO-2", titles: `{"issues":[{"title":"Document it"}]}`,
			yes:     []string{"op:create", "op:block", "titled:DEMO-7", "wait:$0:DEMO-2", "wait:DEMO-2:DEMO-7"},
			choices: map[string]string{"project:$0": "DEMO"},
			want:    []string{`POST issues {"blocked_by":["DEMO-2"],"project":"DEMO","title":"Document it"}`},
		},
		"no title search when the page's issue is the other": {
			words: "this blocks DEMO-2", page: "DEMO-3", yes: []string{"op:block", "this", "titled:DEMO-7", "wait:DEMO-2:DEMO-3", "wait:DEMO-2:DEMO-7"},
			want: []string{`PATCH DEMO-2 {"needs_add":["DEMO-3"]}`},
		},
		"the assignee's issue, found as before": {
			words: "assign the Navigation light test issue to Ben", yes: []string{"op:assignee", "described", "DEMO-7"},
			choices: map[string]string{"assignee:*": "ben@example.com"},
			want:    []string{`PATCH DEMO-7 {"assignee":"ben@example.com"}`},
		},
		"a closed parent": {
			words: "put DEMO-3 under the Set up the build pipeline issue", yes: []string{"op:parent", "titled", "titled:DEMO-1"},
			choices: map[string]string{"status": "open", "parent:DEMO-3": "DEMO-1"},
			want:    []string{`PATCH DEMO-3 {"parent":"DEMO-1"}`},
		},
		"a parent without the label of the issues it takes": {
			words:   "put all open bug issues under the Navigation light test issue",
			yes:     []string{"op:parent", "described", "titled", "titled:DEMO-7", "others", "DEMO-8", "DEMO-9"},
			choices: map[string]string{"parent:*": "DEMO-7", "label:bug": picksByLabel},
			want:    []string{`PATCH DEMO-8 {"parent":"DEMO-7"}`, `PATCH DEMO-9 {"parent":"DEMO-7"}`},
		},
		"issues of the kind a label names, which the words call by that kind": {
			words:   "every open bug goes to ben",
			yes:     []string{"op:assignee", "described", "others", "DEMO-2", "DEMO-8", "DEMO-9"},
			choices: map[string]string{"assignee:*": "ben@example.com", "label:bug": picksByLabel},
			want:    []string{`PATCH DEMO-8 {"assignee":"ben@example.com"}`, `PATCH DEMO-9 {"assignee":"ben@example.com"}`},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			yes := map[string]bool{}
			for _, id := range tc.yes {
				yes[id] = true
			}
			source := filtering{scripted{issues: issues, listed: listed, yes: yes, choices: tc.choices, titles: tc.titles,
				labels: []string{"bug", "hardware"}, people: []Person{{Email: "ben@example.com", Name: "Ben"}}}}
			if got := planned(t, source, Request{Words: tc.words, Page: going.Page{Issue: tc.page, Project: "DEMO"}}); !slices.Equal(got, tc.want) {
				t.Fatalf("plan = %s, want %s", got, tc.want)
			}
		})
	}
}

type filtering struct{ scripted }

func (f filtering) Issues(ctx context.Context, filter Filter) ([]Issue, int, error) {
	found, _, err := f.scripted.Issues(ctx, filter)
	found = slices.DeleteFunc(found, func(issue Issue) bool {
		return filter.Open && issue.Status == "done" || len(filter.Labels) != 0 && !slices.ContainsFunc(filter.Labels, func(label string) bool {
			return slices.Contains(issue.Labels, label)
		})
	})
	return found, len(found), err
}

func TestNoTitleIsSearchedWithoutAProjectToLookIn(t *testing.T) {
	t.Parallel()
	parent := "DEMO-2"
	source := scripted{
		issues:  map[string]Issue{"DEMO-3": {Key: "DEMO-3", Project: "DEMO", Title: "Dark mode", Parent: &parent}},
		listed:  []Issue{{Key: "DEMO-7", Project: "DEMO", Title: "Navigation light test"}},
		yes:     map[string]bool{"op:parent": true, "this": true, "titled:DEMO-7": true},
		choices: map[string]string{"parent:DEMO-3": none},
	}
	want := []string{`PATCH DEMO-3 {"parent":null}`}
	if got := planned(t, source, Request{Words: "take this out from under its parent", Page: going.Page{Issue: "DEMO-3"}}); !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
}

func TestATitleWithNoProjectToLookInAsksForTheKeyOrTheProject(t *testing.T) {
	t.Parallel()
	source := scripted{
		listed:  []Issue{{Key: "DEMO-7", Project: "DEMO", Title: "Navigation light test"}},
		yes:     map[string]bool{"op:create": true, "titled": true, "titled:DEMO-7": true},
		titles:  `{"issues":[{"title":"Check the battery"}]}`,
		choices: map[string]string{"project:$0": "DEMO", "parent:$0": "DEMO-7"},
	}
	want := []string{"Which issue do you mean? Give its key, or the project to look in."}
	if got := planned(t, source, Request{Words: "file a follow-up under the Navigation light test issue for the battery check"}); !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
}

func TestATitleIsSearchedAmongTheIssuesNearestItsWords(t *testing.T) {
	t.Parallel()
	var listed []Issue
	for n := range 80 {
		listed = append(listed, Issue{Key: fmt.Sprintf("DEMO-%d", 100+n), Project: "DEMO", Title: fmt.Sprintf("Unrelated chore %d", n)})
	}
	listed = append(listed, Issue{Key: "DEMO-7", Project: "DEMO", Title: "Navigation light test"})
	asked := 0
	source := titleCount{scripted: scripted{
		issues: map[string]Issue{"DEMO-2": {Key: "DEMO-2", Project: "DEMO", Title: "Login loops"}},
		listed: listed,
		yes:    map[string]bool{"op:block": true, "titled": true, "titled:DEMO-7": true, "wait:DEMO-2:DEMO-7": true},
	}, asked: &asked}
	want := []string{`PATCH DEMO-2 {"needs_add":["DEMO-7"]}`}
	if got := planned(t, source, Request{Words: "the Navigation light test issue blocks DEMO-2", Page: going.Page{Project: "DEMO"}}); !slices.Equal(got, want) || asked != batchSize {
		t.Fatalf("plan = %s after %d title questions, want %s after %d", got, asked, want, batchSize)
	}
}

type titleCount struct {
	scripted
	asked *int
}

func (c titleCount) Decide(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	for id := range questions {
		if strings.HasPrefix(id, "titled:") {
			*c.asked++
		}
	}
	return c.scripted.Decide(ctx, state, questions)
}
