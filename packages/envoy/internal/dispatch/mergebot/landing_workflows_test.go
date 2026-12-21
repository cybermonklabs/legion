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

// restartReading makes r's bot read the members' change lists through changes, keeping every
// other part of the bot as the rig built it (its stacks among them).
func restartReading(r *stagingRig, changes landingChanges) {
	r.b.StagingGitHub = changes
}

// A unit whose member changes a file under .github/workflows/ merges with the workflows profile,
// read from its members' changed files, and every other unit with the plain one: a single pull
// request's squash merge and a stack's merge alike, a stack taking it when any layer changes one.
func TestMergeBotLandMergesAUnitThatChangesAWorkflowWithTheWorkflowsProfile(t *testing.T) {
	t.Run("single pull requests", func(t *testing.T) {
		r, g := newLandingRig(t)
		restartReading(r, landingChanges{landingGitHub: g, workflow: map[int]bool{2: true}})
		r.landSteps(t, g, 4)
		want := []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}
		if got := g.merges(); !slices.Equal(got, want) || !landed(t, r) {
			t.Fatalf("merges = %v, want %v; staging=%+v logs=%s", got, want, r.first(t), r.logs.String())
		}
		if !slices.Equal(g.workflows, []bool{false, true, false, false}) || !slices.Equal(g.prepared, g.workflows) {
			t.Fatalf("merges asked for workflows %v and their grants for %v; want only #2's", g.workflows, g.prepared)
		}
	})
	t.Run("a stack whose lower layer changes a workflow", func(t *testing.T) {
		r, g := newLandingRig(t, 2, 3)
		restartReading(r, landingChanges{landingGitHub: g, workflow: map[int]bool{2: true}})
		r.landSteps(t, g, 3)
		want := []string{"merge #1 head-1", "merge-async #3 head-3", "merge #4 head-4"}
		if got := g.merges(); !slices.Equal(got, want) || !landed(t, r) {
			t.Fatalf("merges = %v, want %v; staging=%+v logs=%s", got, want, r.first(t), r.logs.String())
		}
		if !slices.Equal(g.workflows, []bool{false, true, false}) || !slices.Equal(g.prepared, g.workflows) {
			t.Fatalf("merges asked for workflows %v and their grants for %v; want only the stack's", g.workflows, g.prepared)
		}
	})
}

// A unit none of whose members changes a workflow file merges with the plain profile.
func TestMergeBotLandMergesAUnitThatChangesNoWorkflowWithThePlainProfile(t *testing.T) {
	r, g := newLandingRig(t)
	restartReading(r, landingChanges{landingGitHub: g})
	r.landSteps(t, g, 4)
	if !landed(t, r) || !slices.Equal(g.workflows, []bool{false, false, false, false}) || !slices.Equal(g.prepared, g.workflows) {
		t.Fatalf("merges %v asked for workflows %v and their grants for %v; want four plain merges", g.merges(), g.workflows, g.prepared)
	}
}

// A unit whose change lists cannot be read takes no merge grant, journals nothing, posts nothing
// and merges nothing, and the landing stays in flight. The next step reads the lists again and then
// passes every guard a first attempt passes: where main moved or a member's head changed after the
// failed read, it merges nothing, posts no success, takes no grant and fails the landing, so the
// staging is discarded and the group is tested again; where nothing changed, the group lands.
func TestMergeBotLandRetriesAnUnreadChangeListThroughEveryGuard(t *testing.T) {
	journalRows := func(t *testing.T, r *stagingRig) int {
		t.Helper()
		var rows int
		if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_merges where repo=$1`, stagingRepo).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	failed := func(reason string) func(*testing.T, *stagingRig, *landingGitHub) {
		return func(t *testing.T, r *stagingRig, g *landingGitHub) {
			t.Helper()
			if got, rows := g.merges(), journalRows(t, r); len(got) != 0 || len(g.prepares) != 0 || rows != 0 {
				t.Fatalf("the retry merged %v, took %d merge grants and journalled %d units; calls=%v", got, len(g.prepares), rows, g.calls)
			}
			for _, m := range r.group.Members {
				if g.check(m.Head) == "success" {
					t.Fatalf("head %s holds merge-bot success after the retry: calls=%v", m.Head, g.calls)
				}
			}
			if failure := landingFailure(t, r); !strings.Contains(failure, reason) || landed(t, r) || !discarded(t, r) {
				t.Fatalf("the retry's landing failure = %q, want one saying %q and the staging discarded: staging=%+v logs=%s", failure, reason, r.first(t), r.logs.String())
			}
		}
	}
	for _, row := range []struct {
		name   string
		change func(*landingGitHub)
		want   func(*testing.T, *stagingRig, *landingGitHub)
	}{
		{"main moved", (*landingGitHub).pushMain, failed("main moved")},
		{"member head changed", func(g *landingGitHub) {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.pulls[1].head = "head-1-pushed"
		}, failed("member head, state or base changed")},
		{"control: nothing changed", func(*landingGitHub) {}, func(t *testing.T, r *stagingRig, g *landingGitHub) {
			t.Helper()
			if !landed(t, r) || !slices.Equal(g.workflows, []bool{true, false, false, false}) || !slices.Equal(g.prepared, g.workflows) {
				t.Fatalf("after the read, merges %v asked for workflows %v and their grants for %v; want #1's workflows and three plain: staging=%+v logs=%s", g.merges(), g.workflows, g.prepared, r.first(t), r.logs.String())
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, g := newLandingRig(t)
			unread, reads := true, 0
			restartReading(r, landingChanges{landingGitHub: g, workflow: map[int]bool{1: true}, unread: &unread, read: func() { reads++ }})
			r.step(t)
			if reads == 0 {
				t.Fatal("the landing read no change list")
			}
			for _, call := range g.calls {
				if call != "read main" {
					t.Fatalf("an unread change list let the landing write %v", g.calls)
				}
			}
			if rows := journalRows(t, r); rows != 0 || len(g.prepares) != 0 {
				t.Fatalf("an unread change list let the landing journal %d units and take %d merge grants", rows, len(g.prepares))
			}
			if landed(t, r) || landingFailure(t, r) != "" {
				t.Fatalf("an unread change list ended the landing: staging=%+v failure=%q", r.first(t), landingFailure(t, r))
			}
			unread = false
			before := reads
			row.change(g)
			r.step(t)
			if row.name == "control: nothing changed" {
				r.landSteps(t, g, 3)
			}
			if reads == before {
				t.Fatal("the next step read no change list again")
			}
			row.want(t, r, g)
		})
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
