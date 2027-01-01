package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"os"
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
		r.landSteps(t, g, 1)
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
		r.landSteps(t, g, 1)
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

// The sweep can see an auto-merge after the success post's answer was lost.
func TestMergeBotLandsDirectSettlingAnAutoMergeAfterAStop(t *testing.T) {
	for _, read := range []string{"read", "without train trailers", "read fails", "staging gone"} {
		t.Run(read, func(t *testing.T) {
			r, g := newLandingRig(t)
			g.onPost = func(post githubapp.CheckRunPost) {
				if post.HeadSHA == "head-2" && post.Conclusion == "success" && !g.pulls[2].merged {
					g.record("auto-merge #2")
					sha := g.apply(2)
					if read == "read" {
						commit := g.commits[sha]
						commit.Message += "\n\nTrain-Member: #2 wrong-head"
						g.commits[sha] = commit
					}
				}
			}
			g.failPostAt["head-2"] = true
			r.landSteps(t, g, 1)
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
			want := []string{"success_posted confirmed=true #1@head-1=squash-1-of-1", "failure_posted confirmed=false #2@head-2=squash-2-of-2"}
			switch read {
			case "without train trailers":
				want[1] = "found_done confirmed=true #2@head-2=squash-2-of-2"
			case "read fails":
				// The stop already journaled GitHub's report of #2's auto-merge as observed
				// (recordLayerMerge); the sweep that cannot read the staging confirms nothing.
				want[1] = "merge confirmed=false #2@head-2=squash-2-of-2"
				if !strings.Contains(r.logs.String(), "staging read failed") {
					t.Fatalf("the sweep did not report the staging read error: %s", r.logs.String())
				}
			default:
				actions, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
				if err != nil || len(actions) != 2 {
					t.Fatalf("read the actions after the sweep: %+v %v", actions, err)
				}
				reason := noTrailers
				if read == "staging gone" {
					reason = "for the merge's trailers is missing"
				}
				if !strings.Contains(actions[1].Refused, reason) {
					t.Fatalf("the refusal %q does not name %q", actions[1].Refused, reason)
				}
			}
			if got := journal(t, r); !slices.Equal(got, want) {
				t.Fatalf("journal after the sweep =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}

func TestMergeBotSettlementChecksLaterJournalRowsWhenGitIsMissing(t *testing.T) {
	r, g := newLandingRig(t)
	staging := r.first(t)
	for i, member := range staging.Members[:2] {
		id, err := r.s.IntendMerge(t.Context(), stagingRepo, staging.ID, []mergebot.Member{member}, g.main)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.s.PostedSuccess(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		g.checks[member.Head] = "success"
		if i == 0 {
			g.mergeOutside(member.Number)
		}
	}
	if _, err := r.s.DiscardStaging(t.Context(), stagingRepo, staging.ID, "process stopped before confirmation"); err != nil {
		t.Fatal(err)
	}
	holdNewStagings(r)
	path := os.Getenv("PATH")
	t.Setenv("PATH", t.TempDir())
	r.step(t)
	// GitHub's report of #1's merge is journaled as observed (recordLayerMerge), unconfirmed until
	// the trailers of its squash are read.
	want := []string{"success_posted confirmed=false #1@head-1=squash-1-of-1", "failure_posted confirmed=false #2@head-2="}
	if got := journal(t, r); !slices.Equal(got, want) || g.check("head-1") != "success" || g.check("head-2") != "failure" {
		t.Fatalf("unable to read the first squash prevented the next settlement: journal=%v want=%v calls=%v logs=%s", got, want, g.calls, r.logs.String())
	}
	t.Setenv("PATH", path)
	r.step(t)
	want[0] = "found_done confirmed=true #1@head-1=squash-1-of-1"
	if got := journal(t, r); !slices.Equal(got, want) {
		t.Fatalf("the first squash did not settle after Git returned: journal=%v want=%v calls=%v", got, want, g.calls)
	}
}

func TestMergeBotLandsDirectCountingAStackUnitOnlyInStackOrder(t *testing.T) {
	r, g := newLandingRig(t, 2, 3, 4)
	g.pending = 10
	r.landSteps(t, g, 2)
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

func TestMergeBotLandsDirectCountingTheLastFoundMergeAfterMainMoved(t *testing.T) {
	r, g := newLandingRig(t)
	r.b.BuildTester, _ = mergebot.NewBuildLandingRigForTest(t, r.s, nil, "//pkg:core_test")
	g.lose[4] = true
	r.landSteps(t, g, 1)
	if got := g.merges(); len(got) != len(r.group.Members) || landed(t, r) {
		t.Fatalf("setup: merges=%v staging=%+v", got, r.first(t))
	}
	g.pushMainSameTree()
	r.step(t)
	if !landed(t, r) || landingFailure(t, r) != "" || discarded(t, r) {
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
	r.landSteps(t, g, 2)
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

// The landing path reaches no GitHub call that starts or cancels a run. The one such call on the
// App's client is RerunFailedJobs, the second run of a GitHub-tested group's failed jobs (spec R5):
// only mergebot.StagingReruns reaches it, at a staging's failed push, and no landing interface does.
func TestMergeBotLandsDirectStartsAndCancelsNoRunThroughGitHub(t *testing.T) {
	runCall := regexp.MustCompile(`(?i)cancel|rerun|re_run|restart|dispatch|trigger|start.*run|run.*start`)
	secondRun := map[reflect.Type][]string{reflect.TypeFor[*githubapp.Client](): {"RerunFailedJobs"}}
	for _, typ := range []reflect.Type{
		reflect.TypeFor[mergebot.GitHubReads](), reflect.TypeFor[mergebot.StagingReads](), reflect.TypeFor[mergebot.LandReads](),
		reflect.TypeFor[mergebot.LandWrites](), reflect.TypeFor[mergebot.StagingBuilder](), reflect.TypeFor[mergebot.StagingTokens](),
		reflect.TypeFor[mergebotgithub.Reads](), reflect.TypeFor[mergebotgithub.LandWrites](), reflect.TypeFor[*githubapp.Client](),
	} {
		if typ.NumMethod() == 0 {
			t.Fatalf("%s has no method: the check reads nothing of it", typ)
		}
		for i := range typ.NumMethod() {
			if name := typ.Method(i).Name; runCall.MatchString(name) && !slices.Contains(secondRun[typ], name) {
				t.Errorf("%s has %s, a call that starts or cancels a run", typ, name)
			}
		}
	}
}
