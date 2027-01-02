package mergebot_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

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

func restartReading(r *stagingRig, changes landingChanges) {
	r.b.StagingGitHub = changes
}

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

func TestMergeBotLandMergesAUnitThatChangesNoWorkflowWithThePlainProfile(t *testing.T) {
	r, g := newLandingRig(t)
	restartReading(r, landingChanges{landingGitHub: g})
	r.landSteps(t, g, 4)
	if !landed(t, r) || !slices.Equal(g.workflows, []bool{false, false, false, false}) || !slices.Equal(g.prepared, g.workflows) {
		t.Fatalf("merges %v asked for workflows %v and their grants for %v; want four plain merges", g.merges(), g.workflows, g.prepared)
	}
}

func TestMergeBotLandRetriesAnUnreadChangeListThroughEveryGuard(t *testing.T) {
	journalRows := func(t *testing.T, r *stagingRig) int {
		t.Helper()
		var rows int
		if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_merges where repo=$1`, stagingRepo).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	for _, row := range []struct {
		name   string
		change func(*landingGitHub)
		want   func(*testing.T, *stagingRig, *landingGitHub)
	}{
		{"main moved", (*landingGitHub).pushMain, func(t *testing.T, r *stagingRig, g *landingGitHub) {
			t.Helper()
			if got, rows := g.merges(), journalRows(t, r); len(got) != 0 || rows != 0 || landingFailure(t, r) != "" {
				t.Fatalf("before the window judged the moved main: merges=%v journal rows=%d failure=%q; want a wait", got, rows, landingFailure(t, r))
			}
			r.landSteps(t, g, 5)
			requireLanded(t, r, g, "merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4")
			if !slices.Equal(g.workflows, []bool{true, false, false, false}) {
				t.Fatalf("on the moved main the merges asked for workflows %v; want #1's workflows and three plain", g.workflows)
			}
		}},
		{"member head changed", func(g *landingGitHub) {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.pulls[1].head = "head-1-pushed"
		}, func(t *testing.T, r *stagingRig, g *landingGitHub) {
			t.Helper()
			r.landSteps(t, g, 2)
			d := departures(t, r, r.first(t).ID)[1]
			if got := g.merges(); !slices.Equal(got, []string{"merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}) || !landed(t, r) ||
				d.reason != mergebot.LeftNotReady || d.test != "member head, state or base changed" || g.check("head-1") == "success" ||
				!slices.Equal(g.workflows, []bool{false, false, false}) {
				t.Fatalf("after #1's push: merges=%v workflows=%v #1 departure=%+v head-1 %q; want #1 gone and three plain merges; staging=%+v logs=%s",
					got, g.workflows, d, g.check("head-1"), r.first(t), r.logs.String())
			}
		}},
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

func TestMergeBotLandReadsMainAfterTheChangeLists(t *testing.T) {
	r, g := newLandingRig(t)
	withLandingGit(r, g)
	moved := ""
	restartReading(r, landingChanges{landingGitHub: g, read: func() {
		if moved == "" {
			g.pushMain()
			moved = g.main
		}
	}})
	r.step(t)
	if moved == "" {
		t.Fatal("the landing read no change list")
	}
	if got := g.merges(); len(got) != 0 || landingFailure(t, r) != "" {
		t.Fatalf("main moved during a change list's read, and the landing merged %v with failure %q; want a wait for the window's judgment of the moved main: calls=%v",
			got, landingFailure(t, r), g.calls)
	}
	for _, m := range r.group.Members {
		if g.check(m.Head) == "success" {
			t.Fatalf("head %s holds merge-bot success after main moved during the change list's read: calls=%v", m.Head, g.calls)
		}
	}
	r.landSteps(t, g, 5)
	check, merge := callIndex(g.calls, "git check #1 on "+moved, 0), callIndex(g.calls, "merge #1 head-1", 0)
	if check < 0 || merge < check || !landed(t, r) || landingFailure(t, r) != "" {
		t.Fatalf("want git to check #1 on the moved main %s before its merge and the group landed: staging=%+v failure=%q calls=%v",
			moved, r.first(t), landingFailure(t, r), g.calls)
	}
}
