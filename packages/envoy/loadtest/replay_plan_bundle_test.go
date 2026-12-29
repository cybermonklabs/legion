package main

import (
	"slices"
	"testing"
)

func TestPlanHistoryBundle(t *testing.T) {
	text := replaySynthDoc(8192, 9)
	state := rpState()
	artifact := &state.Issues[0].Artifacts[0]
	artifact.Version = 3
	artifact.TextVersion = 3
	artifact.VersionSizes = []int{len(text) - 25, len(text) - 12, len(text)}
	b := rpBundle(t, state, nil, map[string]string{artifact.TextPath: text})
	issue := &b.State.Issues[0]
	doc := &issue.Artifacts[0]
	body, err := b.readFile(doc.TextPath)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := docPlan(issue, doc, string(body))
	if err != nil {
		t.Fatal(err)
	}
	want := []int{8192 - 25, 8192 - 12, 8192}
	if plan.Unreachable != 0 || plan.Flipped != 0 || plan.Restore != 3 || !slices.Equal(plan.Sizes, want) {
		t.Errorf("history plan = %+v, want every version reachable at sizes %v and restore at version 3", plan, want)
	}
}
