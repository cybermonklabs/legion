package changeplan

import (
	"slices"
	"testing"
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
			want:    []string{`{"issue":"DEMO-2","priority":1}`},
		},
		"a priority for the page's issue": {
			words: "make this P1", page: "DEMO-2", yes: []string{"op:create", "op:priority", "this"},
			choices: map[string]string{"priority:DEMO-2": "1"},
			want:    []string{`{"issue":"DEMO-2","priority":1}`},
		},
		"a parent for a key": {
			words: "make DEMO-3 a sub-issue of DEMO-2", yes: []string{"op:create", "op:parent"},
			choices: map[string]string{"parent:DEMO-3": "DEMO-2"},
			want:    []string{`{"issue":"DEMO-3","parent":"DEMO-2"}`},
		},
		"a sub-issue to add stays new": {
			words: "add a sub-issue to DEMO-2 for the docs", titles: written, yes: []string{"op:create", "op:parent"},
			choices: map[string]string{"project:$0": "DEMO", "parent:$0": "DEMO-2"},
			want:    []string{`{"parent":"DEMO-2","project":"DEMO","title":"Write the docs"}`},
		},
		"a sub-issue that an issue needs stays new": {
			words: "DEMO-2 needs a sub-issue for the docs", titles: written, yes: []string{"op:create", "op:parent"},
			choices: map[string]string{"project:$0": "DEMO", "parent:$0": "DEMO-2"},
			want:    []string{`{"parent":"DEMO-2","project":"DEMO","title":"Write the docs"}`},
		},
		"a follow-up to file beside a priority stays new": {
			words: "file a follow-up for DEMO-2 and make DEMO-2 P1", titles: written, yes: []string{"op:create", "op:priority"},
			choices: map[string]string{"project:$0": "DEMO", "parent:$0": "DEMO-2", "priority:DEMO-2": "1"},
			want:    []string{`{"parent":"DEMO-2","project":"DEMO","title":"Write the docs"}`, `{"issue":"DEMO-2","priority":1}`},
		},
		"a problem to capture under an issue stays new": {
			words: "capture the PDF export timeout under DEMO-2", titles: written, yes: []string{"op:create", "op:parent"},
			choices: map[string]string{"project:$0": "DEMO", "parent:$0": "DEMO-2"},
			want:    []string{`{"parent":"DEMO-2","project":"DEMO","title":"Write the docs"}`},
		},
		"a problem to record beside a priority stays new": {
			words: "record the PDF export timeout under DEMO-2 and make DEMO-2 P1", titles: written, yes: []string{"op:create", "op:priority"},
			choices: map[string]string{"project:$0": "DEMO", "parent:$0": "DEMO-2", "priority:DEMO-2": "1"},
			want:    []string{`{"parent":"DEMO-2","project":"DEMO","title":"Write the docs"}`, `{"issue":"DEMO-2","priority":1}`},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			yes := map[string]bool{}
			for _, id := range tc.yes {
				yes[id] = true
			}
			source := scripted{issues: issues, yes: yes, choices: tc.choices, titles: tc.titles}
			if got := planned(t, source, Request{Words: tc.words, Issue: tc.page, Project: "DEMO"}); !slices.Equal(got, tc.want) {
				t.Fatalf("plan = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestTheWordsForANewIssue(t *testing.T) {
	t.Parallel()
	for words, want := range map[string]bool{
		"make DEMO-2 P1":                                false,
		"make this P1 and it blocks DEMO-3":             false,
		"make DEMO-3 a sub-issue of DEMO-2":             false,
		"make it a P1 issue":                            false,
		"open DEMO-2 again and add DEMO-3 to it":        false,
		"note that DEMO-2 is blocked by DEMO-3":         false,
		"track DEMO-3 under DEMO-2":                     false,
		"file a bug for the login loop":                 true,
		"add a sub-issue to DEMO-2":                     true,
		"DEMO-2 needs two docs tasks":                   true,
		"split DEMO-2 in two":                           true,
		"put it under DEMO-2 as a new one":              true,
		"log the PDF timeout under DEMO-2":              true,
		"track the PDF timeout under DEMO-2":            true,
		"jot down the PDF timeout under DEMO-2":         true,
		"note the PDF timeout under DEMO-2, make it P1": true,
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
		{Key: "DEMO-6", Project: "DEMO", Title: "Navigation light wiring"},
		{Key: "DEMO-7", Project: "DEMO", Title: "Navigation light test"},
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
			want: []string{`{"blocked_by":["DEMO-7"],"issue":"DEMO-2"}`},
		},
		"the blocker, when a block names one issue alone": {
			words: "the Navigation light test issue blocks DEMO-2", yes: []string{"op:block", "titled:DEMO-7", "wait:DEMO-2:DEMO-7"},
			want: []string{`{"blocked_by":["DEMO-7"],"issue":"DEMO-2"}`},
		},
		"the blocked issue": {
			words: "DEMO-2 blocks the Navigation light test issue", yes: []string{"op:block", "titled", "titled:DEMO-7", "wait:DEMO-7:DEMO-2"},
			want: []string{`{"blocked_by":["DEMO-2"],"issue":"DEMO-7"}`},
		},
		"the parent": {
			words: "put DEMO-3 under the Navigation light test issue", yes: []string{"op:parent", "titled", "titled:DEMO-7"},
			choices: map[string]string{"parent:DEMO-3": "DEMO-7"},
			want:    []string{`{"issue":"DEMO-3","parent":"DEMO-7"}`},
		},
		"the parent, when a move names one issue alone": {
			words: "put DEMO-3 under the Navigation light test issue", yes: []string{"op:parent", "titled:DEMO-7"},
			choices: map[string]string{"parent:DEMO-3": "DEMO-7"},
			want:    []string{`{"issue":"DEMO-3","parent":"DEMO-7"}`},
		},
		"the parent of a sub-issue": {
			words: "make DEMO-3 a sub-issue of the Navigation light test issue", yes: []string{"op:create", "op:parent", "titled", "titled:DEMO-7"},
			choices: map[string]string{"parent:DEMO-3": "DEMO-7"},
			want:    []string{`{"issue":"DEMO-3","parent":"DEMO-7"}`},
		},
		"the issue to split": {
			words: "split the Navigation light test issue into a hardware check and a software check", yes: []string{"op:create", "titled", "titled:DEMO-7"},
			titles:  `{"issues":[{"title":"Check the hardware"},{"title":"Check the software"}]}`,
			choices: map[string]string{"project:$0": "DEMO", "project:$1": "DEMO", "parent:$0": "DEMO-7", "parent:$1": "DEMO-7"},
			want:    []string{`{"parent":"DEMO-7","project":"DEMO","title":"Check the hardware"}`, `{"parent":"DEMO-7","project":"DEMO","title":"Check the software"}`},
		},
		"the parent of a new issue": {
			words: "file a follow-up under the Navigation light test issue for the battery check", yes: []string{"op:create", "titled", "titled:DEMO-7"},
			titles:  `{"issues":[{"title":"Check the battery"}]}`,
			choices: map[string]string{"project:$0": "DEMO", "parent:$0": "DEMO-7"},
			want:    []string{`{"parent":"DEMO-7","project":"DEMO","title":"Check the battery"}`},
		},
		"no issue that the model does not match": {
			words: "the Navigation light test issue blocks DEMO-2", yes: []string{"op:block", "titled", "wait:DEMO-2:DEMO-7"},
			want: []string{"I found nothing to change on DEMO-2. What should be different?"},
		},
		"no title search for the blocker of a new issue": {
			words: "file a docs task that waits for DEMO-2", titles: `{"issues":[{"title":"Document it"}]}`,
			yes:     []string{"op:create", "op:block", "titled:DEMO-7", "wait:$0:DEMO-2", "wait:DEMO-2:DEMO-7"},
			choices: map[string]string{"project:$0": "DEMO"},
			want:    []string{`{"blocked_by":["DEMO-2"],"project":"DEMO","title":"Document it"}`},
		},
		"no title search when the page's issue is the other": {
			words: "this blocks DEMO-2", page: "DEMO-3", yes: []string{"op:block", "this", "titled:DEMO-7", "wait:DEMO-2:DEMO-3", "wait:DEMO-2:DEMO-7"},
			want: []string{`{"blocked_by":["DEMO-3"],"issue":"DEMO-2"}`},
		},
		"the assignee's issue, found as before": {
			words: "assign the Navigation light test issue to Ben", yes: []string{"op:assignee", "described", "DEMO-7"},
			choices: map[string]string{"assignee:*": "ben@example.com"},
			want:    []string{`{"assignee":"ben@example.com","issue":"DEMO-7"}`},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			yes := map[string]bool{}
			for _, id := range tc.yes {
				yes[id] = true
			}
			source := scripted{issues: issues, listed: listed, yes: yes, choices: tc.choices, titles: tc.titles,
				people: []Person{{Email: "ben@example.com", Name: "Ben"}}}
			if got := planned(t, source, Request{Words: tc.words, Issue: tc.page, Project: "DEMO"}); !slices.Equal(got, tc.want) {
				t.Fatalf("plan = %s, want %s", got, tc.want)
			}
		})
	}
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
	want := []string{`{"issue":"DEMO-3","parent":null}`}
	if got := planned(t, source, Request{Words: "take this out from under its parent", Issue: "DEMO-3"}); !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
}
