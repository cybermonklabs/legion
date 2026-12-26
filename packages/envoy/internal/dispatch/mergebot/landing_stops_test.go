package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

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

type landingStore interface {
	mergebot.StagingStore
	mergebot.LandStore
}

type stagingRead struct {
	landingStore
	err error
}

func (s stagingRead) Staging(context.Context, string, uuid.UUID) (mergebot.Staging, bool, error) {
	return mergebot.Staging{}, false, s.err
}

// GitHub's auto-merge merged #2 on the bot's success post, whose answer was lost, so the landing
// made no merge call for it. The sweep after the landing stops finds the merge done, counts it as
// the bot's own (found_done), and then reads the staging for the run #2's trailers should name. Its
// squash commit holds no trailer, so the bot says so at Info. The read comes after the
// confirmation: a read that fails, or a staging the store no longer holds, confirms the merge all
// the same, and the bot logs once that it could not judge the trailers, with no line per layer.
func TestMergeBotLandsDirectSettlingAnAutoMergeAfterAStop(t *testing.T) {
	for _, read := range []string{"read", "read fails", "staging gone"} {
		t.Run(read, func(t *testing.T) {
			r, g := newLandingRig(t)
			g.onPost = func(post githubapp.CheckRunPost) {
				if post.HeadSHA == "head-2" && post.Conclusion == "success" && !g.pulls[2].merged {
					g.record("auto-merge #2")
					g.apply(2)
				}
			}
			g.failPostAt["head-2"] = true
			r.step(t)
			if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) || !g.pulls[2].merged {
				t.Fatalf("setup merges = %v, #2 merged %t", got, g.pulls[2].merged)
			}
			if lines := logLines(r.logs.String(), noTrailers); len(lines) != 0 {
				t.Fatalf("setup: the landing already counted the auto-merge: %v", lines)
			}
			holdNewStagings(r)
			r.b.Modes[stagingRepo] = mergebot.ModeStage
			r.step(t)
			if !discarded(t, r) {
				t.Fatalf("the landing did not stop: staging=%+v", r.first(t))
			}
			switch read {
			case "read fails":
				r.b.Stagings = stagingRead{landingStore: r.b.Stagings.(landingStore), err: errors.New("staging read failed")}
			case "staging gone":
				r.b.Stagings = stagingRead{landingStore: r.b.Stagings.(landingStore)}
			}
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			r.step(t)
			want := []string{"success_posted confirmed=true #1@head-1=squash-1-of-1", "found_done confirmed=true #2@head-2=squash-2-of-2"}
			if got := journal(t, r); !slices.Equal(got, want) {
				t.Fatalf("journal after the sweep =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
			logs := r.logs.String()
			unjudged := logLines(logs, `msg="dispatch: merge bot: a settled merge is confirmed with its trailers unjudged, since its staging's run is unknown"`, ` layers=[2]`)
			switch read {
			case "read":
				if lines := logLines(logs, noTrailers); len(lines) != 1 || len(logLines(lines[0], "level=INFO", "number=2", "head=head-2", "commit=squash-2-of-2")) != 1 || len(unjudged) != 0 {
					t.Fatalf("want one Info line saying #2 landed with no trailer; logs:\n%s", logs)
				}
			case "read fails":
				if len(logLines(logs, noTrailers)) != 0 || len(unjudged) != 1 || len(logLines(unjudged[0], "level=WARN", `error="staging read failed"`)) != 1 {
					t.Fatalf("want one Warn line naming the read's error, and no line per layer; logs:\n%s", logs)
				}
			case "staging gone":
				if len(logLines(logs, noTrailers)) != 0 || len(unjudged) != 1 || len(logLines(unjudged[0], "level=INFO")) != 1 {
					t.Fatalf("want one Info line saying the run is unknown, and no line per layer; logs:\n%s", logs)
				}
			}
		})
	}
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
	r.b.BuildTester, _ = mergebot.NewBuildLandingRigForTest(t, r.s, nil, "//pkg:core_test")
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
	intent := requireActualMainIntent(t, r, g, "squash-4-of-4")
	requireSubmittedMainPlan(t, r, intent)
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
