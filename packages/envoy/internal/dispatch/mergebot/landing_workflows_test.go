package mergebot_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// landingChanges is the landing's GitHub with the members of workflow changing a workflow file,
// and every change list unreadable while unread is set. read, if set, runs as each read begins.
type landingChanges struct {
	*landingGitHub
	workflow map[int]bool
	unread   *bool
	read     func()
}

func (c landingChanges) Changes(ctx context.Context, repo string, n int, head string) (mergebot.MemberChange, error) {
	if c.read != nil {
		c.read()
	}
	if c.unread != nil && *c.unread {
		return mergebot.MemberChange{}, errors.New("GitHub answered 502")
	}
	if c.workflow[n] {
		return mergebot.MemberChange{Number: n, Files: []string{"README.md", ".github/workflows/ci.yaml"}}, nil
	}
	return c.landingGitHub.Changes(ctx, repo, n, head)
}

// restartReading is r's bot as a new process builds it, which has read no member's change list,
// reading them through changes.
func restartReading(r *stagingRig, changes landingChanges) {
	b := r.b
	r.b = &mergebot.Bot{Modes: b.Modes, GroupSizes: b.GroupSizes, Store: b.Store, GitHub: b.GitHub, Stagings: b.Stagings,
		StagingGitHub: changes, Results: b.Results, Log: b.Log, Now: b.Now, Builder: b.Builder, Tokens: b.Tokens,
		Teller: b.Teller, Flaky: b.Flaky, Writes: b.Writes, WindowLease: b.WindowLease, Intervals: b.Intervals}
}

// A unit whose member changes a file under .github/workflows/ merges with the workflows profile,
// read from its members' changed files, and every other unit with the plain one: a single pull
// request's squash merge and a stack's merge alike, a stack taking it when any layer changes one.
func TestMergeBotLandMergesAUnitThatChangesAWorkflowWithTheWorkflowsProfile(t *testing.T) {
	t.Run("single pull requests", func(t *testing.T) {
		r, g := newLandingRig(t)
		restartReading(r, landingChanges{landingGitHub: g, workflow: map[int]bool{2: true}})
		r.step(t)
		want := []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}
		if got := g.merges(); !slices.Equal(got, want) || !landed(t, r) {
			t.Fatalf("merges = %v, want %v; staging=%+v logs=%s", got, want, r.first(t), r.logs.String())
		}
		if !slices.Equal(g.workflows, []bool{false, true, false, false}) {
			t.Fatalf("merges asked for workflows %v; want only #2's", g.workflows)
		}
	})
	t.Run("a stack whose lower layer changes a workflow", func(t *testing.T) {
		r, g := newLandingRig(t, 2, 3)
		restartReading(r, landingChanges{landingGitHub: g, workflow: map[int]bool{2: true}})
		for range 3 {
			r.step(t)
		}
		want := []string{"merge #1 head-1", "merge-async #3 head-3", "merge #4 head-4"}
		if got := g.merges(); !slices.Equal(got, want) || !landed(t, r) {
			t.Fatalf("merges = %v, want %v; staging=%+v logs=%s", got, want, r.first(t), r.logs.String())
		}
		if !slices.Equal(g.workflows, []bool{false, true, false}) {
			t.Fatalf("merges asked for workflows %v; want only the stack's", g.workflows)
		}
	})
}

// A unit none of whose members changes a workflow file merges with the plain profile.
func TestMergeBotLandMergesAUnitThatChangesNoWorkflowWithThePlainProfile(t *testing.T) {
	r, g := newLandingRig(t)
	restartReading(r, landingChanges{landingGitHub: g})
	r.step(t)
	if !landed(t, r) || !slices.Equal(g.workflows, []bool{false, false, false, false}) {
		t.Fatalf("merges %v asked for workflows %v; want four plain merges", g.merges(), g.workflows)
	}
}

// A unit whose change list cannot be read writes nothing, neither merge-bot nor a merge, and
// merges at a later step that reads it.
func TestMergeBotLandWaitsForAnUnreadChangeList(t *testing.T) {
	r, g := newLandingRig(t)
	unread := true
	restartReading(r, landingChanges{landingGitHub: g, workflow: map[int]bool{1: true}, unread: &unread})
	r.step(t)
	for _, call := range g.calls {
		if call != "read main" {
			t.Fatalf("an unread change list let the landing write %v", g.calls)
		}
	}
	if landed(t, r) || landingFailure(t, r) != "" {
		t.Fatalf("an unread change list ended the landing: staging=%+v failure=%q", r.first(t), landingFailure(t, r))
	}
	unread = false
	r.step(t)
	if !landed(t, r) || !slices.Equal(g.workflows, []bool{true, false, false, false}) {
		t.Fatalf("after the read, merges %v asked for workflows %v; want #1's workflows and three plain", g.merges(), g.workflows)
	}
}

// Main moves while the landing reads a unit's changed files: the landing reads main after those
// reads, so it posts no merge-bot success and merges nothing on the moved main, and it ends.
func TestMergeBotLandReadsMainAfterTheChangeLists(t *testing.T) {
	r, g := newLandingRig(t)
	moved := false
	restartReading(r, landingChanges{landingGitHub: g, read: func() {
		if !moved {
			moved = true
			g.pushMain()
		}
	}})
	r.step(t)
	if !moved {
		t.Fatal("the landing read no change list")
	}
	if got := g.merges(); len(got) != 0 || landed(t, r) || !strings.Contains(landingFailure(t, r), "main") {
		t.Fatalf("main moved during a change list's read, and the landing merged %v: staging=%+v failure=%q calls=%v", got, r.first(t), landingFailure(t, r), g.calls)
	}
	for _, m := range r.group.Members {
		if g.check(m.Head) == "success" {
			t.Fatalf("head %s holds merge-bot success after main moved during the change list's read: calls=%v", m.Head, g.calls)
		}
	}
}
