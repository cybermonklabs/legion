//go:build testhooks

package docs

import (
	"context"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

// A task's workspace that a test process told to create staged elements stored
// (pmdoc.CreateStagedForTest, as DISPATCH_TEST_CREATE_STAGED=1 sets it) is one this build reads
// and does not create. The room holds it as the string the write gave, the text read renders it,
// and an upload by this build that changes only another paragraph is taken and leaves it as it
// was, in the room and in the text.
//
//nolint:paralleltest // it makes the process create staged elements while it seeds the document.
func TestTheRoomKeepsATasksWorkspaceAStagedProcessStored(t *testing.T) {
	service, artifactID := newTestService(t)
	const placed = `{#a workspace="worktree"}`
	restore := pmdoc.CreateStagedForTest()
	testcleanup.Add(t, restore)
	seedServiceText(t, service, artifactID, ":::plan_task"+placed+"\nBuild the parser.\n:::\n\nNotes.\n")
	restore()

	requireLiveWorkspace := func(what string) {
		t.Helper()
		live := liveTree(t, service, artifactID)
		if len(live.Children) == 0 || live.Children[0].Type != "plan_task" || live.Children[0].ID() != "a" {
			t.Fatalf("%s: the room's first block is %+v, want task a", what, live.Children)
		}
		if got := live.Children[0].Attrs.Block["workspace"]; got != "worktree" {
			t.Errorf("%s: the room holds task a's workspace as %#v, want \"worktree\"", what, got)
		}
	}
	requireLiveWorkspace("after the staged process's write")
	current, err := service.Text(context.Background(), artifactID)
	if err != nil || !strings.Contains(current, placed) {
		t.Fatalf("the document reads %q (%v), want task a holding workspace=\"worktree\"", current, err)
	}

	if _, err := joinedReplaceText(service, artifactID, strings.Replace(current, "Notes.", "More notes.", 1), model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("this build's upload changing only another paragraph = %v, want it taken", err)
	}
	requireLiveWorkspace("after this build's upload")
	after, err := service.Text(context.Background(), artifactID)
	if err != nil || !strings.Contains(after, placed) || !strings.Contains(after, "More notes.") {
		t.Errorf("after the upload the document reads %q (%v), want task a holding workspace=\"worktree\" and the changed paragraph", after, err)
	}
}
