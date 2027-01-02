package mergebot_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/githubtest"
)

type directRefusalWrites struct {
	*landingGitHub
	adapter mergebotgithub.LandWrites
}

func (w directRefusalWrites) SquashMerge(ctx context.Context, repo string, number int, head, message string, workflows bool) (string, error) {
	if number == 2 {
		return w.adapter.SquashMerge(ctx, repo, number, head, message, workflows)
	}
	return w.landingGitHub.SquashMerge(ctx, repo, number, head, message, workflows)
}

func TestMergeBotCountsAnAutoMergeAfterADefiniteDirectRefusal(t *testing.T) {
	for _, tc := range []struct {
		name, body, forwarded string
		status                int
	}{
		{"proxy_407", `{"code":"GRANT_NOT_LIVE","message":"the grant this tunnel was opened with has ended"}`, "false", http.StatusProxyAuthRequired},
		{"proxy_407_outcome_unknown", `{"code":"GRANT_NOT_LIVE","message":"the grant expired while the proxy carried this call"}`, "unknown", http.StatusProxyAuthRequired},
		{"github_405", `{"message":"Pull Request is not mergeable"}`, "", http.StatusMethodNotAllowed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, g := newLandingRig(t)
			g.autoMerge[2] = true
			var directCalls atomic.Int32
			base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
				if req.Method != http.MethodPut || req.URL.Path != "/repos/"+stagingRepo+"/pulls/2/merge" {
					githubtest.Unexpected(t, w, req)
					return
				}
				directCalls.Add(1)
				if tc.status == http.StatusProxyAuthRequired {
					w.Header().Set("Cipher-Proxy-Code", "GRANT_NOT_LIVE")
					w.Header().Set("Cipher-Proxy-Forwarded", tc.forwarded)
				}
				http.Error(w, tc.body, tc.status)
			}})
			_, pem := githubtest.Key(t)
			client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.direct", ID: mergewindow.MergeBotApp, PEM: pem}, base)
			if err != nil {
				t.Fatal(err)
			}
			r.b.Writes = directRefusalWrites{g, mergebotgithub.NewLandWrites(client, r.p, stackGrants{})}
			r.landSteps(t, g, 2)
			if got := directCalls.Load(); got != 1 || !slices.Contains(g.calls, "auto-merge #2") {
				t.Fatalf("fixture made %d direct requests or missed the auto-merge: calls=%v", got, g.calls)
			}
			rows, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
			if tc.forwarded == "unknown" {
				if err != nil || len(rows) != 2 || rows[1].Action != mergebot.MergeSuccessPosted ||
					!rows[1].ConfirmedAt.IsZero() || !rows[1].Layers[0].DirectPending || !slices.Equal(g.applied, []int{1, 2}) {
					t.Fatalf("an ambiguous proxy response lost its pending attempt: rows=%+v err=%v calls=%v", rows, err, g.calls)
				}
				r.step(t)
				rows, err = r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
				if err != nil || len(rows) != 2 || !rows[1].ConfirmedAt.IsZero() ||
					rows[1].RefusedKind != mergebot.RefusedMergedOutside || !strings.Contains(landingFailure(t, r), noTrailers) ||
					!slices.Equal(g.applied, []int{1, 2}) {
					t.Fatalf("an ambiguous proxy response allowed a footerless squash to count: rows=%+v err=%v calls=%v", rows, err, g.calls)
				}
				return
			}
			r.landSteps(t, g, 3)
			rows, err = r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
			if err != nil || len(rows) != 4 || rows[1].Action != mergebot.MergeFoundDone ||
				rows[1].ConfirmedAt.IsZero() || rows[1].Layers[0].Commit != g.pulls[2].mergeCommit ||
				rows[1].Layers[0].DirectPending || !landed(t, r) || landingFailure(t, r) != "" {
				t.Fatalf("auto-merge did not count as found done and let the tested group land: rows=%+v err=%v failure=%q calls=%v",
					rows, err, landingFailure(t, r), g.calls)
			}
		})
	}
}

func TestMergeBotLandsDirectJournalsNoMergeOutsideTheLandingAsItsOwn(t *testing.T) {
	t.Run("a squash on another parent without the unit's trailers", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.lose[1] = true
		r.step(t)
		g.mu.Lock()
		g.commits["squash-1-of-1"] = mergebot.Commit{Tree: g.commits["squash-1-of-1"].Tree, Parents: []string{"another-parent"}}
		g.mu.Unlock()
		r.step(t)
		if landingFailure(t, r) == "" {
			t.Fatalf("setup: the landing did not stop; journal=\n%s", strings.Join(journal(t, r), "\n"))
		}
		want := []string{"failure_posted confirmed=false #1@head-1=squash-1-of-1"}
		if got := journal(t, r); !slices.Equal(got, want) {
			t.Fatalf("journal =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	})
	t.Run("a stack merged out of stack order", func(t *testing.T) {
		r, g := newLandingRig(t, 2, 3, 4)
		g.pending = 10
		r.landSteps(t, g, 2)
		g.mergeOutside(3)
		g.mergeOutside(2)
		g.mergeOutside(4)
		g.mu.Lock()
		for _, req := range g.requests {
			req.status, req.commit = mergebot.StackMergeMerged, g.main
		}
		g.mu.Unlock()
		r.step(t)
		if landingFailure(t, r) == "" {
			t.Fatalf("setup: the landing did not stop; journal=\n%s", strings.Join(journal(t, r), "\n"))
		}
		for _, row := range journal(t, r) {
			if strings.Contains(row, "#2@head-2") && !strings.HasPrefix(row, "failure_posted confirmed=false ") {
				t.Fatalf("a stack merged out of order is journalled as %q, want its failure and no confirmation:\n%s", row, strings.Join(journal(t, r), "\n"))
			}
		}
	})
}

func TestMergeBotLandsDirectRequiresTrailersOutsideFoundMergeRecovery(t *testing.T) {
	t.Run("direct squash reply", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.onMerge = func() {
			squash := g.commits[g.main]
			squash.Message = "Squash with no footer"
			g.commits[g.main] = squash
		}
		r.step(t)
		rows, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
		if err != nil || len(rows) != 1 || !rows[0].ConfirmedAt.IsZero() || rows[0].RefusedKind != mergebot.RefusedMergedOutside ||
			!strings.Contains(landingFailure(t, r), noTrailers) || !g.pulls[1].merged || g.pulls[2].merged {
			t.Fatalf("a direct reply without trailers was not durably refused: rows=%+v err=%v failure=%q calls=%v", rows, err, landingFailure(t, r), g.calls)
		}
	})
	t.Run("direct squash reply when Git returns", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.onMerge = func() {
			squash := g.commits[g.main]
			squash.Message = "Squash with no footer"
			g.commits[g.main] = squash
		}
		path := os.Getenv("PATH")
		t.Setenv("PATH", t.TempDir())
		r.step(t)
		id := r.first(t).ID
		rows, err := r.s.Merges(t.Context(), stagingRepo, id)
		if err != nil || len(rows) != 1 || rows[0].Action != mergebot.MergeSuccessPosted ||
			!rows[0].ConfirmedAt.IsZero() || rows[0].Refused != "" || landingFailure(t, r) != "" ||
			!slices.Equal(g.merges(), []string{"merge #1 head-1"}) || !g.pulls[1].merged {
			t.Fatalf("the missing Git read did not leave the direct reply pending: rows=%+v err=%v failure=%q calls=%v", rows, err, landingFailure(t, r), g.calls)
		}
		t.Setenv("PATH", path)
		r.step(t)
		rows, err = r.s.Merges(t.Context(), stagingRepo, id)
		if err != nil || len(rows) != 1 || !rows[0].ConfirmedAt.IsZero() || rows[0].RefusedKind != mergebot.RefusedMergedOutside ||
			!strings.Contains(landingFailure(t, r), noTrailers) || !slices.Equal(g.merges(), []string{"merge #1 head-1"}) {
			t.Fatalf("a footerless direct reply was not refused after Git returned: rows=%+v err=%v failure=%q calls=%v", rows, err, landingFailure(t, r), g.calls)
		}
	})
	t.Run("found before the bot posted", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.mergeOutside(1)
		r.step(t)
		rows, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
		if err != nil || !strings.Contains(landingFailure(t, r), noTrailers) ||
			slices.ContainsFunc(rows, func(a mergebot.MergeAction) bool { return !a.ConfirmedAt.IsZero() }) || len(g.merges()) != 0 {
			t.Fatalf("a squash without trailers or a prior journal intent counted as found done: rows=%+v err=%v failure=%q calls=%v",
				rows, err, landingFailure(t, r), g.calls)
		}
	})
}

func TestMergeBotRecoveryWhenTheDirectReplyWasNotSaved(t *testing.T) {
	r, g := newLandingRig(t)
	g.onMerge = func() {
		if g.main == "squash-1-of-1" {
			squash := g.commits[g.main]
			squash.Message = "Squash with no footer"
			g.commits[g.main] = squash
		}
	}
	ctx := t.Context()
	if _, err := r.p.Exec(ctx, `create function reject_direct_reply() returns trigger language plpgsql as $$
		begin
			if coalesce(new.layers->0->>'direct_reply','')<>'' then
				raise exception 'planted direct reply write error';
			end if;
			return new;
		end $$;
		create trigger reject_direct_reply before update of layers on merge_bot_merges
			for each row execute function reject_direct_reply()`); err != nil {
		t.Fatal(err)
	}
	r.step(t)
	id := r.first(t).ID
	rows, err := r.s.Merges(ctx, stagingRepo, id)
	if err != nil || len(rows) != 1 || rows[0].Action != mergebot.MergeSuccessPosted ||
		len(rows[0].Layers) != 1 || rows[0].Layers[0].DirectReply != "" || !rows[0].ConfirmedAt.IsZero() ||
		!rows[0].Layers[0].DirectPending || g.pulls[1].mergeCommit == "" || !strings.Contains(r.logs.String(), "planted direct reply write error") {
		t.Fatalf("fixture did not lose a returned direct reply at the journal: rows=%+v err=%v calls=%v logs=%s", rows, err, g.calls, r.logs.String())
	}
	if _, err := r.p.Exec(ctx, `drop trigger reject_direct_reply on merge_bot_merges`); err != nil {
		t.Fatal(err)
	}
	r.step(t)
	rows, err = r.s.Merges(ctx, stagingRepo, id)
	if err != nil || len(rows) != 1 || !rows[0].ConfirmedAt.IsZero() || rows[0].RefusedKind != mergebot.RefusedMergedOutside ||
		!strings.Contains(landingFailure(t, r), noTrailers) || !slices.Equal(g.merges(), []string{"merge #1 head-1"}) {
		t.Fatalf("the unsaved direct reply let a footerless squash count on retry: rows=%+v err=%v failure=%q calls=%v", rows, err, landingFailure(t, r), g.calls)
	}
}

func TestMergeBotKeepsUnresolvedDirectAttemptAcrossJournalRows(t *testing.T) {
	r, g := newLandingRig(t)
	g.fail[1] = true
	r.step(t)
	id := r.first(t).ID
	rows, err := r.s.Merges(t.Context(), stagingRepo, id)
	if err != nil || len(rows) != 1 || rows[0].Action != mergebot.MergeFailurePosted ||
		len(rows[0].Layers) != 1 || !rows[0].Layers[0].DirectPending || g.pulls[1].merged {
		t.Fatalf("fixture did not settle an unanswered direct attempt while GitHub reported it unmerged: rows=%+v err=%v calls=%v", rows, err, g.calls)
	}
	g.onPost = func(post githubapp.CheckRunPost) {
		if post.HeadSHA == "head-1" && post.Conclusion == "success" && !g.pulls[1].merged {
			sha := g.apply(1)
			squash := g.commits[sha]
			squash.Message = "Squash from the unanswered first request"
			g.commits[sha] = squash
		}
	}
	r.later(mergebot.MergeCallWait)
	r.step(t)
	r.step(t)
	rows, err = r.s.Merges(t.Context(), stagingRepo, id)
	if err != nil || len(rows) != 2 || !rows[1].ConfirmedAt.IsZero() || rows[1].RefusedKind != mergebot.RefusedMergedOutside ||
		!strings.Contains(landingFailure(t, r), noTrailers) || !slices.Equal(g.merges(), []string{"merge #1 head-1", "merge #1 head-1"}) {
		t.Fatalf("refusing the later request erased the earlier unanswered attempt: rows=%+v err=%v failure=%q calls=%v", rows, err, landingFailure(t, r), g.calls)
	}
}

// TestMergeBotSendsNoSecondMergeCallWhileTheFirstMayStillLand proves that the landing sends no new
// merge call of a head while its earlier direct call, which got no answer, may still land: until the
// call's budget of 30 seconds, GitHub's 10 seconds to apply a write and the clock allowance have
// passed since the success post. It proves that the landing finds a first merge that lands before
// that cutoff, and that it sends the merge again once the first call can no longer land and the
// landing's wait after a call with no answer (MergeCallWait from the call's intent) has passed.
func TestMergeBotSendsNoSecondMergeCallWhileTheFirstMayStillLand(t *testing.T) {
	unanswered := func(t *testing.T) (*stagingRig, *landingGitHub, mergebot.MergeAction, time.Time) {
		t.Helper()
		r, g := newLandingRig(t)
		g.fail[1] = true
		r.step(t)
		rows, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
		if err != nil || len(rows) != 1 || rows[0].PostedAt.IsZero() || !rows[0].Layers[0].DirectPending {
			t.Fatalf("setup: the journal does not hold one unanswered direct call: rows=%+v err=%v", rows, err)
		}
		return r, g, rows[0], rows[0].PostedAt.Add(30*time.Second + 10*time.Second + mergewindow.GitHubClockSkew)
	}
	t.Run("the first call lands late", func(t *testing.T) {
		r, g, _, _ := unanswered(t)
		r.step(t)
		if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) ||
			!strings.Contains(r.logs.String(), "dispatch: merge bot: waiting until a merge call with no answer can no longer land") {
			t.Fatalf("the landing sent a second merge call of #1 while the first, with no answer, may still land: merges=%v logs=%s", got, r.logs.String())
		}
		g.applyLostSquash(1, g.messages[0])
		r.landSteps(t, g, 3)
		if got := g.merges(); !landed(t, r) || callsOf(got, "merge #1 head-1") != 1 {
			t.Fatalf("the late first merge did not land the group on its own: merges=%v failure=%q journal=\n%s",
				got, landingFailure(t, r), strings.Join(journal(t, r), "\n"))
		}
	})
	t.Run("the first call lands just before the cutoff", func(t *testing.T) {
		r, g, _, cutoff := unanswered(t)
		var read, merged atomic.Bool
		g.onPullRead = func(number int) {
			if number == 1 {
				read.Store(true)
			}
		}
		r.b.Now = func() time.Time {
			if !read.Load() {
				return cutoff.Add(-time.Millisecond)
			}
			if merged.CompareAndSwap(false, true) {
				g.applyLostSquash(1, g.messages[0])
			}
			return cutoff
		}
		r.landSteps(t, g, 5)
		if got := g.merges(); !landed(t, r) || callsOf(got, "merge #1 head-1") != 1 {
			t.Fatalf("a first merge that landed before the cutoff, after the landing read #1, did not land the group on its own: merges=%v failure=%q journal=\n%s",
				got, landingFailure(t, r), strings.Join(journal(t, r), "\n"))
		}
	})
	t.Run("the first call can no longer land", func(t *testing.T) {
		r, g, first, cutoff := unanswered(t)
		now := cutoff.Add(-time.Millisecond)
		r.b.Now = func() time.Time { return now }
		setLandingDBClock(r, func() time.Duration { return time.Until(now) })
		r.step(t)
		if got := callsOf(g.merges(), "merge #1 head-1"); got != 1 {
			t.Fatalf("a millisecond before the cutoff the landing sent %d merge calls of #1, want the first alone", got)
		}
		now = cutoff
		r.step(t)
		if got := callsOf(g.merges(), "merge #1 head-1"); got != 1 {
			t.Fatalf("at the cutoff, before MergeCallWait passed since the first call's intent, the landing sent %d merge calls of #1, want the first alone", got)
		}
		now = first.IntendedAt.Add(mergebot.MergeCallWait + time.Second)
		if now.Before(cutoff) {
			now = cutoff
		}
		r.landSteps(t, g, 4)
		if got := g.merges(); !landed(t, r) || callsOf(got, "merge #1 head-1") != 2 {
			logs := r.logs.String()
			t.Fatalf("the landing did not send its merge again once the first call could no longer land and MergeCallWait passed: merges=%v failure=%q wait=%+v journal=\n%s\nlogs=\n%s",
				got, landingFailure(t, r), r.first(t).LandingWait, strings.Join(journal(t, r), "\n"), logs[max(0, len(logs)-6000):])
		}
	})
	t.Run("the row of the first call still stands at the success post", func(t *testing.T) {
		r, g, first, _ := unanswered(t)
		if _, err := r.p.Exec(t.Context(), `update merge_bot_merges set action='success_posted',failure_posted_at=null where id=$1`, first.ID); err != nil {
			t.Fatal(err)
		}
		r.step(t)
		if got := callsOf(g.merges(), "merge #1 head-1"); got != 1 {
			t.Fatalf("the landing sent %d merge calls of #1 while the first, whose row stands at the success post with no answer, may still land", got)
		}
	})
}

func callsOf(calls []string, call string) int {
	return len(slices.DeleteFunc(slices.Clone(calls), func(c string) bool { return c != call }))
}

func TestMergeBotLandsDirectJournalsAFoundFirstMergeOnTheCommitItRead(t *testing.T) {
	for _, tc := range []string{"a refused merge another token made", "a merge GitHub applied after the bot read it unmerged"} {
		t.Run(tc, func(t *testing.T) {
			r, g := newLandingRig(t)
			g.commits["same-tree"] = mergebot.Commit{Tree: "base-tree", Parents: []string{"base"}}
			g.main = "same-tree"
			refused := tc == "a refused merge another token made"
			now := time.Now()
			if refused {
				r.b.Now = func() time.Time { return now }
				g.refuse[1] = "Base branch was modified. Review and try the merge again."
				g.failPostFor["failure"] = true
			} else {
				g.fail[1] = true
			}
			r.landSteps(t, g, 1)
			if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) || g.pulls[1].merged || landingFailure(t, r) != "" {
				t.Fatalf("setup: merges=%v merged=%t failure=%q", got, g.pulls[1].merged, landingFailure(t, r))
			}
			delete(g.refuse, 1)
			delete(g.failPostFor, "failure")
			g.applyLostSquash(1, g.messages[0])
			if refused {
				posts := len(g.posts())
				r.step(t)
				if landed(t, r) || len(g.posts()) != posts {
					t.Fatalf("an ambiguous check post must hold landing during observation: posts=%v journal=\n%s",
						g.posts(), strings.Join(journal(t, r), "\n"))
				}
				now = now.Add(mergewindow.CheckCreateSettledAfter)
			}
			r.landSteps(t, g, 3)
			if !landed(t, r) {
				t.Fatalf("setup: the group did not land: failure=%q journal=\n%s", landingFailure(t, r), strings.Join(journal(t, r), "\n"))
			}
			rows, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(rows, func(a mergebot.MergeAction) bool {
				return !a.ConfirmedAt.IsZero() && len(a.Layers) > 0 && a.Layers[0].Number == 1
			})
			if i < 0 {
				t.Fatalf("no confirmed row of #1: journal=\n%s", strings.Join(journal(t, r), "\n"))
			}
			commit := g.commits[rows[i].Layers[0].Commit]
			if rows[i].Main != "same-tree" || len(commit.Parents) != 1 || commit.Parents[0] != rows[i].Main {
				t.Fatalf("#1's confirmed row names main_before %q, want same-tree, the parent %v of its merge %s", rows[i].Main, commit.Parents, rows[i].Layers[0].Commit)
			}
		})
	}
}

func TestMergeBotLandsDirectCountingItsOwnMergeOnAnotherCommit(t *testing.T) {
	r, g := newLandingRig(t)
	moved := false
	g.onPost = func(post githubapp.CheckRunPost) {
		if !moved && post.HeadSHA == "head-1" && post.Conclusion == "success" {
			moved = true
			g.commitN++
			sha := fmt.Sprintf("bypass-%d", g.commitN)
			g.commits[sha] = mergebot.Commit{Tree: "bypass", Parents: []string{g.main}}
			g.main = sha
		}
	}
	r.step(t)
	if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) || landingFailure(t, r) != "" {
		t.Fatalf("before the window judged the main under #1's merge, the bot merged %v with failure %q; want #1 alone and a wait", got, landingFailure(t, r))
	}
	if lines := logLines(r.logs.String(), "main moved under a squash", "number=1"); len(lines) != 1 {
		t.Fatalf("log lines on the move under #1's merge = %q, want one\n%s", lines, r.logs.String())
	}
	r.landSteps(t, g, 3)
	if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}) || !landed(t, r) || landingFailure(t, r) != "" {
		t.Fatalf("after its merge of #1 landed on a commit it did not read, the bot merged %v; staging=%+v failure=%q", got, r.first(t), landingFailure(t, r))
	}
	if got := journal(t, r); len(got) != 4 || got[0] != "success_posted confirmed=true #1@head-1=squash-2-of-1" {
		t.Fatalf("journal =\n%s\nwant #1's merge on the moved main confirmed first", strings.Join(got, "\n"))
	}
}

func TestMergeBotLandsDirectNoStackOfAnUnprovenRepository(t *testing.T) {
	r, g := newLandingRig(t, 2, 3)
	r.b.Stacks = nil
	r.landSteps(t, g, 2)
	if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge #4 head-4"}) || slices.Contains(g.posts(), "post #2 head-2 success") ||
		slices.Contains(g.posts(), "post #3 head-3 success") || !landed(t, r) {
		t.Fatalf("in a repository whose stack route is not proven the bot merged %v and posted %v; staging=%+v", got, g.posts(), r.first(t))
	}
	left := departures(t, r, r.first(t).ID)
	if left[2].reason != mergebot.LeftNotReady || !strings.Contains(left[2].test, string(mergebot.LeftOutStackNotProven)) || left[3].reason != mergebot.LeftLayerBelow {
		t.Fatalf("departures = %+v; want the stack's lowest layer gone naming %s, and the layer above it with it", left, mergebot.LeftOutStackNotProven)
	}
}

func TestMergeBotLandsDirectStartsNoStagingFromAnotherModesGroup(t *testing.T) {
	r := newStagingRig(t)
	wireLandingGitHub(r)
	r.b.Modes[stagingRepo] = mergebot.ModeLand
	r.b.GroupSizes = mergebot.GroupSizes{stagingRepo: 2}
	r.evaluate(t, r.b)
	mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
	if all := r.all(t); len(all) != 0 {
		t.Fatalf("land started a staging from the group stage recorded: %+v", all)
	}
	r.step(t)
	if all := r.all(t); len(all) != 1 || all[0].StartedMode != mergebot.ModeLand {
		t.Fatalf("once the land group is recorded: stagings %+v, want one land started", all)
	}
}

func TestMergeBotJustInTimeCheckFailureSaysWhatThePullRequestWaitsFor(t *testing.T) {
	const next = "tested again in a later group"
	t.Run("a refused merge", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.editTitle(2)
		r.landSteps(t, g, 2)
		text := g.text("head-2")
		if !strings.Contains(text, "GitHub refused the merge") || !strings.Contains(text, `"pr-title" is failing`) || !strings.Contains(text, next) {
			t.Fatalf("head-2's failure says %q, want GitHub's refusal and %q", text, next)
		}
	})
	t.Run("a success the sweep finds", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.pulls[7] = &landingPull{head: "head-7", base: botBranch}
		g.checks["head-7"] = "success"
		r.step(t)
		text := g.text("head-7")
		if !strings.Contains(text, "no merge of the merge bot holds this success") || !strings.Contains(text, next) {
			t.Fatalf("head-7's failure says %q, want the sweep's reason and %q", text, next)
		}
	})
}
