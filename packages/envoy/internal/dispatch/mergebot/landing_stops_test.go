package mergebot_test

import (
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
)

func (g *landingGitHub) pushMainSameTree() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.commitN++
	sha := fmt.Sprintf("outside-%d", g.commitN)
	g.commits[sha] = mergebot.Commit{Tree: g.commits[g.main].Tree, Parents: []string{g.main}}
	g.main = sha
}

func journal(t *testing.T, r *stagingRig) []string {
	t.Helper()
	rows, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, len(rows))
	for i, a := range rows {
		layers := make([]string, len(a.Layers))
		for k, l := range a.Layers {
			layers[k] = fmt.Sprintf("#%d@%s=%s", l.Number, l.Head, l.Commit)
		}
		out[i] = fmt.Sprintf("%s confirmed=%t %s", a.Action, !a.ConfirmedAt.IsZero(), strings.Join(layers, ","))
	}
	return out
}

func discarded(t *testing.T, r *stagingRig) bool {
	t.Helper()
	var discarded bool
	if err := r.p.QueryRow(t.Context(), `select discarded_at is not null from merge_bot_stagings where repo=$1 and id=$2`, stagingRepo, r.first(t).ID).Scan(&discarded); err != nil {
		t.Fatal(err)
	}
	return discarded
}

func TestMergeBotLandsDirectRecordsEachMergedMemberAfterAStop(t *testing.T) {
	stop := func(t *testing.T, r *stagingRig) {
		t.Helper()
		holdNewStagings(r)
		r.b.Modes[stagingRepo] = mergebot.ModeStage
		r.step(t)
		if failure := landingFailure(t, r); !strings.Contains(failure, "stage") || !discarded(t, r) {
			t.Fatalf("the landing did not stop: failure=%q staging=%+v", failure, r.first(t))
		}
		r.b.Modes[stagingRepo] = mergebot.ModeLand
		r.step(t)
	}
	t.Run("a merge whose answer was lost", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.lose[2] = true
		r.step(t)
		if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge #2 head-2"}) {
			t.Fatalf("setup merges = %v", got)
		}
		stop(t, r)
		want := []string{"success_posted confirmed=true #1@head-1=squash-1-of-1", "found_done confirmed=true #2@head-2=squash-2-of-2"}
		if got := journal(t, r); !slices.Equal(got, want) {
			t.Fatalf("journal after the stop =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	})
	t.Run("a stack merge GitHub ran after the stop", func(t *testing.T) {
		r, g := newLandingRig(t, 2, 3)
		g.pending = 1
		r.step(t)
		if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge-async #3 head-3"}) || g.pulls[2].merged {
			t.Fatalf("setup merges = %v", got)
		}
		stop(t, r)
		if !g.pulls[2].merged || !g.pulls[3].merged {
			t.Fatalf("GitHub did not run the stack merge after the stop: calls=%v", g.calls)
		}
		want := []string{"success_posted confirmed=true #1@head-1=squash-1-of-1", "success_posted confirmed=true #2@head-2=squash-2-of-2,#3@head-3=squash-3-of-3"}
		if got := journal(t, r); !slices.Equal(got, want) {
			t.Fatalf("journal after the stop =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	})
}

func TestMergeBotLandsDirectCountingAStackUnitOnlyInStackOrder(t *testing.T) {
	r, g := newLandingRig(t, 2, 3, 4)
	g.pending = 10
	r.step(t)
	if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge-async #4 head-4"}) {
		t.Fatalf("setup merges = %v", got)
	}
	g.mergeOutside(3)
	g.mergeOutside(2)
	g.mergeOutside(4)
	g.mu.Lock()
	for _, req := range g.requests {
		req.status, req.commit = mergebot.StackMergeMerged, g.main
	}
	g.mu.Unlock()
	if tree := g.commits[g.main].Tree; tree != "tree" {
		t.Fatalf("setup: main holds %s, not the tested tree", tree)
	}
	r.step(t)
	if landed(t, r) || landingFailure(t, r) == "" {
		t.Fatalf("a stack merged out of order counted as the bot's: staging=%+v failure=%q calls=%v", r.first(t), landingFailure(t, r), g.calls)
	}
}

func TestMergeBotLandsDirectStoppingWhenMainMovedPastTheLastFoundMerge(t *testing.T) {
	r, g := newLandingRig(t)
	g.lose[4] = true
	r.step(t)
	if got := g.merges(); len(got) != len(r.group.Members) || landed(t, r) {
		t.Fatalf("setup: merges=%v staging=%+v", got, r.first(t))
	}
	g.pushMainSameTree()
	r.step(t)
	if landed(t, r) || !strings.Contains(landingFailure(t, r), "main moved") || !discarded(t, r) {
		t.Fatalf("main moved past the last found merge: staging=%+v failure=%q discarded=%t", r.first(t), landingFailure(t, r), discarded(t, r))
	}
	if got := journal(t, r); len(got) != 4 || got[3] != "found_done confirmed=true #4@head-4=squash-4-of-4" {
		t.Fatalf("the last member's merge is not counted as found done: journal=\n%s", strings.Join(got, "\n"))
	}
}

func TestMergeBotLandsDirectCountingNoStackRunThatSkipsTheLowestLayer(t *testing.T) {
	r, g := newLandingRig(t, 2, 3)
	g.failPostAt["head-3"] = true
	r.step(t)
	if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) || g.check("head-2") != "failure" {
		t.Fatalf("setup: merges=%v head-2 merge-bot=%q", got, g.check("head-2"))
	}
	g.mu.Lock()
	delete(g.failPostAt, "head-3")
	g.mu.Unlock()
	g.mergeOutside(3)
	r.step(t)
	if landed(t, r) || landingFailure(t, r) == "" || slices.Contains(g.merges(), "merge-async #3 head-3") || g.check("head-2") == "success" {
		t.Fatalf("an upper layer merged alone counted: staging=%+v failure=%q merges=%v head-2 merge-bot=%q", r.first(t), landingFailure(t, r), g.merges(), g.check("head-2"))
	}
}

func TestMergeBotLandsDirectStartsAndCancelsNoRunThroughGitHub(t *testing.T) {
	runCall := regexp.MustCompile(`(?i)cancel|rerun|re_run|restart|dispatch|trigger|start.*run|run.*start`)
	for _, typ := range []reflect.Type{
		reflect.TypeFor[mergebot.GitHubReads](), reflect.TypeFor[mergebot.StagingReads](), reflect.TypeFor[mergebot.LandReads](),
		reflect.TypeFor[mergebot.LandWrites](), reflect.TypeFor[mergebot.StagingBuilder](), reflect.TypeFor[mergebot.StagingTokens](),
		reflect.TypeFor[mergebotgithub.Reads](), reflect.TypeFor[mergebotgithub.LandWrites](), reflect.TypeFor[*githubapp.Client](),
	} {
		if typ.NumMethod() == 0 {
			t.Fatalf("%s has no method: the check reads nothing of it", typ)
		}
		for i := range typ.NumMethod() {
			if name := typ.Method(i).Name; runCall.MatchString(name) {
				t.Errorf("%s has %s, a call that starts or cancels a run", typ, name)
			}
		}
	}
}
