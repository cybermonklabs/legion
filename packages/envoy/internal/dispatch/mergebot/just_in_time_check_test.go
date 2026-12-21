package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// The bot's merge-bot check passes on a head only in the moment before the bot merges that head,
// and no success stands after: the bot journals each success before it posts it, posts failure on
// each head it posted success on and did not merge, and sweeps at each start.

// holdNewStagings keeps every staging the rig starts after its first one from passing, so that a
// test can step past a stop without the group's next staging landing it again.
func holdNewStagings(r *stagingRig) {
	r.g.mu.Lock()
	defer r.g.mu.Unlock()
	for run := int64(200); run <= 3000; run += 100 {
		r.g.jobs[run] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, HeadSHA: "sha", Status: "in_progress"}}
	}
}

// The bot posts merge-bot success on a head only right before it merges that head, after it read
// main where the merge before left it, never when the group is built: GitHub accepts a success
// posted before main moved (merge-queue-spike, arm d).
func TestMergeBotJustInTimeCheckPostsOnlyOnTheHeadAboutToMerge(t *testing.T) {
	r, g := newLandingRig(t)
	r.step(t)
	var want []string
	for _, m := range r.group.Members {
		want = append(want, "read main", fmt.Sprintf("post #%d %s success", m.Number, m.Head), fmt.Sprintf("merge #%d %s", m.Number, m.Head))
	}
	want = append(want, "read main")
	if !slices.Equal(g.calls, want) {
		t.Fatalf("calls =\n%s\nwant\n%s", strings.Join(g.calls, "\n"), strings.Join(want, "\n"))
	}
}

// The bot posts merge-bot only on a head its group tested. Here GitHub shows a new head on #2 after
// the group passed, which the window's read does not show yet: the bot posts no check on the new
// head, posts no success on #2's tested head, does not merge #2, and stops the group.
func TestMergeBotJustInTimeCheckPostsOnNoHeadTheGroupDidNotTest(t *testing.T) {
	r, g := newLandingRig(t)
	g.mu.Lock()
	g.pulls[2].head = "pushed-after-the-test"
	g.mu.Unlock()
	r.step(t)
	if c := g.check("pushed-after-the-test"); c != "" {
		t.Fatalf("the bot posted merge-bot %s on a head its group did not test; calls=%v", c, g.calls)
	}
	if c := g.check("head-2"); c == "success" {
		t.Fatalf("head-2 holds merge-bot success though its pull request moved; calls=%v", g.calls)
	}
	if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) || landed(t, r) || landingFailure(t, r) == "" {
		t.Fatalf("merges=%v staging=%+v failure=%q", got, r.first(t), landingFailure(t, r))
	}
}

// Each success the bot posts is in its journal, for that pull request and head, before GitHub
// takes the post, for a pull request alone and for each layer of a stack, on a row that names the
// commit main stands at as the bot posts.
func TestMergeBotJustInTimeCheckJournalsEachSuccessBeforeItsPost(t *testing.T) {
	r, g := newLandingRig(t, 3, 4)
	var unjournalled []string
	g.onPost = func(post githubapp.CheckRunPost) {
		if post.Conclusion != "success" {
			return
		}
		var rows int
		if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_merges a where repo=$1 and action='merge' and confirmed_at is null and main_before=$3
			and exists (select 1 from jsonb_array_elements(a.layers) l where l->>'head'=$2 and l->>'commit'='')`,
			stagingRepo, post.HeadSHA, g.main).Scan(&rows); err != nil || rows != 1 {
			unjournalled = append(unjournalled, fmt.Sprintf("%s on main %s (%d rows, %v)", post.HeadSHA, g.main, rows, err))
		}
	}
	for range 3 {
		r.step(t)
	}
	if !landed(t, r) || len(unjournalled) != 0 {
		t.Fatalf("successes posted with no open journal row: %v; staging=%+v calls=%v", unjournalled, r.first(t), g.calls)
	}
}

// A merge GitHub refuses, a check post or merge whose outcome is unknown, and any other stop after
// a success was posted leave merge-bot failure, never success, on each head the bot posted success
// on and did not merge. A merge whose outcome is unknown is tried again at the next step, and the
// group still lands.
func TestMergeBotJustInTimeCheckResetsEachHeadItPostedAndDidNotMerge(t *testing.T) {
	t.Run("refused", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.refuse[2] = "Pull Request is not mergeable"
		r.step(t)
		if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge #2 head-2"}) || landed(t, r) || landingFailure(t, r) == "" {
			t.Fatalf("refusal: merges=%v staging=%+v failure=%q", got, r.first(t), landingFailure(t, r))
		}
		if c := g.check("head-2"); c != "failure" {
			t.Fatalf("refused head-2 merge-bot = %q, want failure", c)
		}
		holdNewStagings(r)
		r.step(t)
		if got := g.merges(); len(got) != 2 {
			t.Fatalf("the bot merged another member after it stopped the group: %v", got)
		}
	})
	t.Run("unknown outcome, not applied", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.fail[2] = true
		r.step(t)
		if c := g.check("head-2"); c != "failure" || len(g.merges()) != 2 {
			t.Fatalf("after an unknown outcome: head-2 merge-bot = %q merges=%v", c, g.merges())
		}
		r.step(t)
		want := []string{"merge #1 head-1", "merge #2 head-2", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}
		if got := g.merges(); !slices.Equal(got, want) || !landed(t, r) {
			t.Fatalf("retry: merges=%v want %v staging=%+v logs=%s", got, want, r.first(t), r.logs.String())
		}
	})
	t.Run("check post outcome unknown", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.failPostFor["success"] = true
		r.step(t)
		if c := g.check("head-1"); c != "failure" || len(g.merges()) != 0 {
			t.Fatalf("after a check post of unknown outcome: head-1 merge-bot = %q merges=%v logs=%s", c, g.merges(), r.logs.String())
		}
		g.mu.Lock()
		delete(g.failPostFor, "success")
		g.mu.Unlock()
		r.step(t)
		if !landed(t, r) {
			t.Fatalf("retry after a check post of unknown outcome: merges=%v staging=%+v logs=%s", g.merges(), r.first(t), r.logs.String())
		}
	})
	t.Run("a stack layer's post outcome unknown", func(t *testing.T) {
		r, g := newLandingRig(t, 2, 3)
		g.failPostAt["head-3"] = true
		r.step(t)
		if c := g.check("head-2"); c != "failure" || slices.Contains(g.merges(), "merge-async #3 head-3") {
			t.Fatalf("after a layer's post of unknown outcome: head-2 merge-bot = %q merges=%v", c, g.merges())
		}
	})
}

// A stack merge call whose outcome GitHub leaves unknown, by its answer of a 5xx, leaves no recorded
// request: the bot posts failure on each layer and stops the group. The call goes through the App
// client, which words GitHub's answer with its body as GitHub sent it, cut at 512 runes. In each form
// the body takes, the landing's failure and the staging's discard store it with each lone carriage
// return a line feed.
func TestMergeBotJustInTimeCheckStopsWhenAStackOutcomeIsUnknown(t *testing.T) {
	cut := strings.Repeat("a", 511) + "\r\nb"
	bodies := append(gitHubTexts(0), gitHubText{"CRLF split by the cut", cut, fmt.Sprintf("%s\n… (%d bytes)", strings.Repeat("a", 511), len(cut))})
	for _, body := range bodies {
		t.Run(body.name, func(t *testing.T) {
			r, g, h := newStackLandRig(t)
			g.failStack = errors.New(body.text)
			holdNewStagings(r)
			r.step(t)
			for _, head := range []string{"head-2", "head-3"} {
				if c := g.check(head); c != "failure" {
					t.Fatalf("after a stack merge of unknown outcome: layer %s merge-bot = %q calls=%v logs=%s", head, c, g.calls, r.logs.String())
				}
			}
			r.step(t)
			if landed(t, r) || landingFailure(t, r) == "" || !discarded(t, r) ||
				!slices.Equal(g.merges(), []string{"merge #1 head-1", "merge-async #3 head-3"}) {
				t.Fatalf("unknown stack outcome: merges=%v staging=%+v failure=%q", g.merges(), r.first(t), landingFailure(t, r))
			}
			failure := fmt.Sprintf("the stack merge of #3 has no recorded request: PUT %s/repos/%s/pulls/3/merge-async: status 502: %s", h.base, stagingRepo, body.stored)
			if got := landingFailure(t, r); got != failure {
				t.Errorf("landing_failure = %q, want %q", got, failure)
			}
			if got := discardReason(t, r); got != failure {
				t.Errorf("discard_reason = %q, want %q", got, failure)
			}
		})
	}
}

// A head that merged keeps its success: the bot posts no failure on it, after a whole landing, after
// a stop of its group, or after GitHub fails a stack merge whose lower layer another token merged
// while the call was pending.
func TestMergeBotJustInTimeCheckLeavesEachMergedHeadItsSuccess(t *testing.T) {
	failedOn := func(g *landingGitHub, heads ...string) []string {
		var out []string
		for _, p := range g.posts() {
			for _, head := range heads {
				if strings.HasSuffix(p, " "+head+" failure") {
					out = append(out, p)
				}
			}
		}
		return out
	}
	t.Run("a whole landing", func(t *testing.T) {
		r, g := newLandingRig(t)
		r.step(t)
		r.step(t)
		for _, m := range r.group.Members {
			if c := g.check(m.Head); c != "success" {
				t.Fatalf("merged head %s merge-bot = %q", m.Head, c)
			}
		}
		if got := failedOn(g, "head-1", "head-2", "head-3", "head-4"); !landed(t, r) || len(got) != 0 {
			t.Fatalf("landed=%t failures on merged heads: %v", landed(t, r), got)
		}
	})
	t.Run("a stop of its group", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.refuse[3] = "Pull Request is not mergeable"
		r.step(t)
		holdNewStagings(r)
		r.step(t)
		r.step(t)
		if got := failedOn(g, "head-1", "head-2"); len(got) != 0 || g.check("head-3") != "failure" || g.check("head-4") != "" {
			t.Fatalf("failures on merged heads %v; head-3 %q head-4 %q", got, g.check("head-3"), g.check("head-4"))
		}
		var merged int
		if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_merges where repo=$1 and staging=$2 and (layers->0->>'number')::integer in (1,2) and confirmed_at is not null`,
			stagingRepo, r.first(t).ID).Scan(&merged); err != nil || merged != 2 {
			t.Fatalf("the journal holds %d confirmed merges of #1 and #2 after the stop (%v)", merged, err)
		}
	})
	t.Run("a lower layer merged by another token while the stack call was pending", func(t *testing.T) {
		r, g := newLandingRig(t, 2, 3)
		g.pending = 5
		r.step(t)
		g.mergeOutside(2)
		g.mu.Lock()
		for _, req := range g.requests {
			req.status, req.reason = mergebot.StackMergeFailed, "Merge conflict"
		}
		g.mu.Unlock()
		r.step(t)
		holdNewStagings(r)
		r.step(t)
		if got := failedOn(g, "head-1", "head-2"); len(got) != 0 || g.check("head-3") != "failure" || landed(t, r) {
			t.Fatalf("failures on merged heads %v; head-3 %q; staging=%+v", got, g.check("head-3"), r.first(t))
		}
	})
	t.Run("a stack call that resolves merged", func(t *testing.T) {
		r, g := newLandingRig(t, 2, 3)
		g.pending = 1
		for range 3 {
			r.step(t)
		}
		if got := failedOn(g, "head-2", "head-3"); !landed(t, r) || len(got) != 0 {
			t.Fatalf("landed=%t failures on merged layers: %v", landed(t, r), got)
		}
	})
}

type lostStackAnswer struct {
	*landingGitHub
	afterLower func()
}

func (g lostStackAnswer) MergeStack(ctx context.Context, repo string, top int, head string, workflows bool) (string, error) {
	if _, err := g.landingGitHub.MergeStack(ctx, repo, top, head, workflows); err != nil {
		return "", err
	}
	g.mergeOutside(2)
	if g.afterLower != nil {
		g.afterLower()
	}
	return "", fmt.Errorf("merge-async's 202 answer was lost")
}

type refusedStackAnswer struct{ *landingGitHub }

func (g refusedStackAnswer) MergeStack(_ context.Context, _ string, top int, head string, _ bool) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.record("merge-async #%d %s", top, head)
	return "", &mergebot.MergeRefusal{Reason: "stack is no longer mergeable"}
}

// GitHub refuses a stack's merge-async call after its lower layer merged at its tested head on the
// commit the bot read (auto-merge on the bot's post): that layer is the bot's merge and keeps its
// success, no layer of it leaves the group, and the layer above gets failure and goes back with the
// stopped group (spec "A merge found done", R6). The same merge on another parent is none of the
// bot's: the landing stops on it as on any merge the bot did not make.
func TestMergeBotJustInTimeCheckCountsTheLowerLayerWhenAStackCallIsRefused(t *testing.T) {
	for _, moved := range []bool{false, true} {
		t.Run(fmt.Sprintf("main moved before the merge %t", moved), func(t *testing.T) {
			r, g := newLandingRig(t, 2, 3)
			g.autoMerge[2] = true
			if moved {
				g.onPost = func(post githubapp.CheckRunPost) {
					if post.HeadSHA == "head-2" && post.Conclusion == "success" {
						g.commitN++
						sha := fmt.Sprintf("outside-%d", g.commitN)
						g.commits[sha] = mergebot.Commit{Tree: "outside", Parents: []string{g.main}}
						g.main = sha
					}
				}
			}
			r.b.Writes = refusedStackAnswer{g}
			r.step(t)
			rows, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
			if err != nil || len(rows) != 2 {
				t.Fatalf("journal = %+v, err=%v", rows, err)
			}
			var lowerDepartures int
			if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_staging_left where repo=$1 and staging=$2 and number=2`, stagingRepo, r.first(t).ID).Scan(&lowerDepartures); err != nil {
				t.Fatal(err)
			}
			if moved {
				if lowerDepartures != 1 || rows[1].RefusedKind == mergebot.RefusedByGitHub || !strings.Contains(landingFailure(t, r), "is not one commit on") {
					t.Fatalf("a lower layer merged on another parent counted as the bot's: lower departures=%d row=%+v failure=%q", lowerDepartures, rows[1], landingFailure(t, r))
				}
				return
			}
			if lowerDepartures != 0 || rows[1].RefusedKind != mergebot.RefusedByGitHub ||
				rows[1].Action != mergebot.MergeFailurePosted || rows[1].Layers[0].Commit != "squash-2-of-2" ||
				g.check("head-2") != "success" || g.check("head-3") != "failure" || landingFailure(t, r) == "" {
				t.Fatalf("refused partial stack: lower departures=%d row=%+v lower=%q upper=%q failure=%q",
					lowerDepartures, rows[1], g.check("head-2"), g.check("head-3"), landingFailure(t, r))
			}
		})
	}
}

func TestMergeBotJustInTimeCheckCountsAStackPrefixWhenThe202IsLost(t *testing.T) {
	r, g := newLandingRig(t, 2, 3)
	r.b.Writes = lostStackAnswer{landingGitHub: g}
	r.step(t)
	rows, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
	if err != nil || len(rows) != 2 || rows[1].Request != "" || rows[1].Main != "squash-1-of-1" ||
		len(rows[1].Layers) != 2 || rows[1].Layers[0].Commit != "squash-2-of-2" || rows[1].Layers[1].Commit != "" {
		t.Fatalf("setup journal = %+v, err=%v", rows, err)
	}
	if g.check("head-2") != "success" || g.check("head-3") != "failure" {
		t.Fatalf("after lost 202: lower=%q upper=%q calls=%v", g.check("head-2"), g.check("head-3"), g.calls)
	}
	holdNewStagings(r)
	r.step(t)
	var lowerDepartures int
	if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_staging_left where repo=$1 and staging=$2 and number=2`, stagingRepo, r.first(t).ID).Scan(&lowerDepartures); err != nil {
		t.Fatal(err)
	}
	if lowerDepartures != 0 || landingFailure(t, r) == "" || landed(t, r) ||
		g.check("head-2") != "success" || g.check("head-3") != "failure" ||
		!slices.Equal(g.merges(), []string{"merge #1 head-1", "merge-async #3 head-3"}) {
		t.Fatalf("lost 202: lower departures=%d failure=%q lower=%q upper=%q merges=%v journal=%v",
			lowerDepartures, landingFailure(t, r), g.check("head-2"), g.check("head-3"), g.merges(), journal(t, r))
	}
}

// GitHub can finish a request whose reply was lost before the bot settles the group.
// Continue from that merge only if the whole unit merged at the tested heads on the expected commits.
func TestMergeBotJustInTimeCheckFindsAStackDoneWhenThe202IsLost(t *testing.T) {
	for _, change := range []string{"none", "parent", "head"} {
		t.Run(change, func(t *testing.T) {
			r, g := newLandingRig(t, 2, 3)
			holdNewStagings(r)
			r.b.Writes = lostStackAnswer{landingGitHub: g, afterLower: func() {
				switch change {
				case "parent":
					g.pushMain()
				case "head":
					g.mu.Lock()
					g.pulls[3].head = "new-head-3"
					g.mu.Unlock()
				}
				g.mergeOutside(3)
			}}
			r.step(t)
			rows, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
			if err != nil || len(rows) < 2 || rows[1].Main != "squash-1-of-1" || rows[1].Request != "" {
				t.Fatalf("journal = %+v, err=%v", rows, err)
			}
			a := rows[1]
			got := a.Action == mergebot.MergeFoundDone && !a.ConfirmedAt.IsZero()
			if got != (change == "none") {
				t.Fatalf("found done = %t, journal row = %+v", got, a)
			}
			if change == "none" {
				if a.Layers[0].Commit != "squash-2-of-2" || a.Layers[1].Commit != "squash-3-of-3" ||
					g.check("head-2") != "success" || g.check("head-3") != "success" {
					t.Fatalf("valid merge changed its check or commit: row=%+v lower=%q upper=%q", a, g.check("head-2"), g.check("head-3"))
				}
				if !landed(t, r) || !slices.Contains(g.merges(), "merge #4 head-4") {
					t.Fatalf("landing did not continue after finding the stack merged: calls=%v staging=%+v", g.calls, r.first(t))
				}
				return
			}
			if change == "head" && g.check("head-3") != "failure" {
				t.Fatalf("success stands on the tested but unmerged head: %q", g.check("head-3"))
			}
			if !discarded(t, r) || slices.Contains(g.merges(), "merge #4 head-4") {
				t.Fatalf("lost reply did not stop the group: calls=%v staging=%+v", g.calls, r.first(t))
			}
		})
	}
}

type notSentStackAnswer struct{ *landingGitHub }

func (g notSentStackAnswer) MergeStack(_ context.Context, _ string, top int, head string, _ bool) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.record("merge-async #%d %s", top, head)
	return "", &mergebot.MergeNotSent{Reason: "Proxy Authentication Required: the grant this tunnel was opened with has ended"}
}

// A stack call that never reached GitHub stops the group and clears unmerged checks.
// The public failure does not repeat connection details from the internal error.
func TestMergeBotJustInTimeCheckTakesAStackCallNeverSentAsFailed(t *testing.T) {
	r, g := newLandingRig(t, 2, 3)
	r.b.Writes = notSentStackAnswer{g}
	r.step(t)
	rows, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
	if err != nil || len(rows) != 2 {
		t.Fatalf("journal = %+v, err=%v", rows, err)
	}
	pending, err := r.s.UnsettledMerges(t.Context(), stagingRepo)
	if err != nil {
		t.Fatal(err)
	}
	const detail = "the grant this tunnel was opened with has ended"
	if g.check("head-2") != "failure" || g.check("head-3") != "failure" || !strings.Contains(landingFailure(t, r), detail) ||
		strings.Contains(g.text("head-2"), detail) || strings.Contains(g.text("head-3"), detail) ||
		rows[1].Action != mergebot.MergeFailurePosted ||
		slices.ContainsFunc(pending, func(a mergebot.MergeAction) bool { return a.ID == rows[1].ID }) {
		t.Fatalf("a stack call never sent: head-2 %q head-3 %q (%q) failure=%q row=%+v unsettled=%v",
			g.check("head-2"), g.check("head-3"), g.text("head-3"), landingFailure(t, r), rows[1], pending)
	}
}

// While a stack's merge-async call reads pending, its layers keep their successes and the bot
// merges nothing after them; once GitHub fails it, every layer that did not merge gets failure.
func TestMergeBotJustInTimeCheckWaitsForAPendingStackCall(t *testing.T) {
	r, g := newLandingRig(t, 2, 3)
	g.pending = 3
	r.step(t)
	r.step(t)
	if g.check("head-2") != "success" || g.check("head-3") != "success" || slices.Contains(g.merges(), "merge #4 head-4") || !r.first(t).EndedAt.IsZero() {
		t.Fatalf("while the call was pending: head-2 %q head-3 %q merges=%v staging=%+v", g.check("head-2"), g.check("head-3"), g.merges(), r.first(t))
	}
	g.mu.Lock()
	for _, req := range g.requests {
		req.status, req.reason = mergebot.StackMergeFailed, "Merge conflict"
	}
	g.mu.Unlock()
	r.step(t)
	if landed(t, r) || landingFailure(t, r) == "" || g.check("head-2") != "failure" || g.check("head-3") != "failure" {
		t.Fatalf("failed stack merge: staging=%+v failure=%q head-2 %q head-3 %q", r.first(t), landingFailure(t, r), g.check("head-2"), g.check("head-3"))
	}
}

// In print and stage mode the bot posts no merge-bot check of any conclusion, even where its
// journal holds a success from an earlier land mode and a head holds a success it does not journal.
func TestMergeBotJustInTimeCheckPostsNothingInPrintOrStage(t *testing.T) {
	for _, mode := range []string{mergebot.ModePrint, mergebot.ModeStage} {
		t.Run(mode, func(t *testing.T) {
			r, g := newLandingRig(t)
			if _, err := r.s.IntendMerge(t.Context(), stagingRepo, r.first(t).ID, []mergebot.Member{{Number: 1, Head: "head-1"}}, "base"); err != nil {
				t.Fatal(err)
			}
			g.checks["head-1"], g.checks["head-3"] = "success", "success"
			r.b.Modes[stagingRepo] = mode
			r.step(t)
			r.step(t)
			if posts := g.posts(); len(posts) != 0 || len(g.merges()) != 0 {
				t.Fatalf("%s posted %v and merged %v", mode, posts, g.merges())
			}
		})
	}
}

// At each start, before its first merge, the bot resolves the merge its journal shows in flight,
// posts failure on each head where its journal holds a success with no merge and no later failure,
// whatever the state of that pull request now, reads the merge-bot check at the current head of
// each open pull request, the window's subjects or not, and posts failure on each success there
// that did not merge. The list of open pull requests carries each head's check runs, so the bot
// reads a head alone only where the list's page did not hold its check runs whole, and a list it
// cannot read merges nothing. A head whose journal row records the failure posted is not read
// again. The sweep keeps what it read across steps: a step that cannot read a head, or whose lease
// is about to end, stops there, and the next step reads only what is left, so the sweep ends
// however many open pull requests there are.
func TestMergeBotJustInTimeCheckSweepsAtEachStart(t *testing.T) {
	before := func(t *testing.T, g *landingGitHub, post, merge string) {
		t.Helper()
		i, j := slices.Index(g.calls, post), slices.Index(g.calls, merge)
		if i < 0 || j >= 0 && j < i {
			t.Fatalf("want %q before %q; calls=\n%s", post, merge, strings.Join(g.calls, "\n"))
		}
	}
	// checkReads is each read of one head's check runs alone (MergeBotCheck) so far.
	checkReads := func(g *landingGitHub) []string {
		g.mu.Lock()
		defer g.mu.Unlock()
		return slices.Clone(g.checkReads)
	}
	// unpageAll leaves the list's page of each open pull request with no whole read of its check
	// runs, so the sweep reads each head alone.
	unpageAll := func(g *landingGitHub) {
		g.mu.Lock()
		defer g.mu.Unlock()
		for _, p := range g.pulls {
			g.unpaged[p.head] = true
		}
	}
	t.Run("a success its journal does not hold", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.checks["head-3"] = "success"
		r.step(t)
		before(t, g, "post #3 head-3 failure", "merge #1 head-1")
		if reads := checkReads(g); len(reads) != 0 {
			t.Errorf("the list's pages read every open head's check runs whole, yet the sweep read %v alone", reads)
		}
		if !landed(t, r) {
			t.Fatalf("the group did not land after the sweep: staging=%+v calls=%v", r.first(t), g.calls)
		}
	})
	t.Run("a head whose page of check runs is not whole is read alone", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.unpaged["head-3"] = true
		g.checks["head-3"] = "success"
		r.step(t)
		before(t, g, "post #3 head-3 failure", "merge #1 head-1")
		if reads := checkReads(g); !slices.Equal(reads, []string{"head-3 success"}) {
			t.Errorf("the sweep read %v alone, want head-3 once: every other head's page was whole", reads)
		}
		if !landed(t, r) {
			t.Fatalf("the group did not land after the sweep: staging=%+v calls=%v", r.first(t), g.calls)
		}
	})
	t.Run("a list that cannot be read merges nothing", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.listFail = true
		r.step(t)
		if len(g.merges()) != 0 || len(g.posts()) != 0 {
			t.Fatalf("with the open pull request list unreadable the bot merged %v and posted %v", g.merges(), g.posts())
		}
		g.mu.Lock()
		g.listFail = false
		g.mu.Unlock()
		r.step(t)
		if !landed(t, r) {
			t.Fatalf("after the list came back: staging=%+v calls=%v", r.first(t), g.calls)
		}
	})
	t.Run("a journalled success on a closed pull request or an earlier head", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.pulls[9] = &landingPull{head: "head-9", base: botBranch, closed: true}
		for _, row := range []struct {
			number int
			head   string
		}{{3, "old-head-3"}, {9, "head-9"}} {
			if _, err := r.p.Exec(t.Context(), `insert into merge_bot_merges(repo,staging,action,main_before,layers)
				values ($1,$2,'success_posted','base',jsonb_build_array(jsonb_build_object('number',$3::integer,'head',$4::text,'commit','')))`,
				stagingRepo, r.first(t).ID, row.number, row.head); err != nil {
				t.Fatal(err)
			}
			g.checks[row.head] = "success"
		}
		if _, err := r.s.DiscardStaging(t.Context(), stagingRepo, r.first(t).ID, "stopped before the restart"); err != nil {
			t.Fatal(err)
		}
		r.step(t)
		before(t, g, "post #0 old-head-3 failure", "merge #1 head-1")
		before(t, g, "post #9 head-9 failure", "merge #1 head-1")
	})
	t.Run("a journal head whose row records the failure posted", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.pulls[9] = &landingPull{head: "head-9", base: botBranch, closed: true}
		for _, row := range []struct {
			number int
			head   string
		}{{3, "old-head-3"}, {9, "head-9"}} {
			if _, err := r.p.Exec(t.Context(), `insert into merge_bot_merges(repo,staging,action,main_before,posted_at,layers)
				values ($1,$2,'failure_posted','base',now(),jsonb_build_array(jsonb_build_object('number',$3::integer,'head',$4::text,'commit','')))`,
				stagingRepo, r.first(t).ID, row.number, row.head); err != nil {
				t.Fatal(err)
			}
			g.checks[row.head] = "failure"
		}
		r.step(t)
		g.mu.Lock()
		reads := slices.Clone(g.checkReads)
		g.mu.Unlock()
		if slices.ContainsFunc(reads, func(read string) bool {
			return strings.HasPrefix(read, "old-head-3 ") || strings.HasPrefix(read, "head-9 ")
		}) {
			t.Fatalf("the sweep read a head whose failure the journal records: reads=%v", reads)
		}
		if !landed(t, r) {
			t.Fatalf("the group did not land after the sweep: staging=%+v calls=%v", r.first(t), g.calls)
		}
	})
	t.Run("an open pull request the window holds no read of", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.pulls[7] = &landingPull{head: "head-7", base: botBranch}
		g.checks["head-7"] = "success"
		r.step(t)
		before(t, g, "post #7 head-7 failure", "merge #1 head-1")
		if !landed(t, r) {
			t.Fatalf("the group did not land after the sweep: staging=%+v calls=%v", r.first(t), g.calls)
		}
	})
	t.Run("a merge its journal shows done at the tested head", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.onMerge = func() {
			if len(g.applied) == 1 {
				g.fail[2] = true
			}
		}
		r.step(t)
		if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge #2 head-2"}) {
			t.Fatalf("setup merges = %v", got)
		}
		mergebot.RestartForTest(r.b)
		g.mu.Lock()
		g.onMerge = nil
		g.mu.Unlock()
		r.step(t)
		if slices.Contains(g.calls, "post #1 head-1 failure") || !landed(t, r) {
			t.Fatalf("after a restart: calls=%v staging=%+v", g.calls, r.first(t))
		}
	})
	t.Run("an in-flight stack call resolves first", func(t *testing.T) {
		r, g := newLandingRig(t, 1, 2)
		id, err := r.s.IntendMerge(t.Context(), stagingRepo, r.first(t).ID, []mergebot.Member{{Number: 1, Head: "head-1"}, {Number: 2, Head: "head-2"}}, "base")
		if err != nil {
			t.Fatal(err)
		}
		if err := r.s.RecordStackMerge(t.Context(), id, "request-before-the-stop"); err != nil {
			t.Fatal(err)
		}
		g.checks["head-1"], g.checks["head-2"] = "success", "success"
		g.requests["request-before-the-stop"] = &stackRequest{top: 2, status: mergebot.StackMergePending}
		g.checks["head-4"] = "success"
		// Each step reads the call twice, once in the sweep and once in the landing.
		g.pending = 4
		r.step(t)
		r.step(t)
		if posts := g.posts(); len(posts) != 0 || len(g.merges()) != 0 {
			t.Fatalf("while the call was pending the bot posted %v and merged %v", posts, g.merges())
		}
		for range 3 {
			r.step(t)
		}
		before(t, g, "post #4 head-4 failure", "merge #3 head-3")
		if slices.Contains(g.calls, "post #1 head-1 failure") || slices.Contains(g.calls, "post #2 head-2 failure") || !landed(t, r) {
			t.Fatalf("after the call merged: calls=%v staging=%+v failure=%q", g.calls, r.first(t), landingFailure(t, r))
		}
	})
	t.Run("an unreadable check run merges nothing", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.unpaged["head-2"], g.checkReadFail["head-2"] = true, true
		r.step(t)
		if len(g.merges()) != 0 || len(g.posts()) != 0 {
			t.Fatalf("with a check run unreadable the bot merged %v and posted %v", g.merges(), g.posts())
		}
		g.mu.Lock()
		delete(g.checkReadFail, "head-2")
		g.mu.Unlock()
		r.step(t)
		if !landed(t, r) {
			t.Fatalf("after the read came back: staging=%+v calls=%v", r.first(t), g.calls)
		}
	})
	t.Run("a step that cannot read every head keeps what it read", func(t *testing.T) {
		r, g := newLandingRig(t)
		unpageAll(g)
		g.checkReadFail["head-3"] = true
		r.step(t)
		g.mu.Lock()
		first := slices.Clone(g.checkReads)
		delete(g.checkReadFail, "head-3")
		from := len(g.checkReads)
		g.mu.Unlock()
		if len(g.merges()) != 0 || !slices.Contains(first, "head-3 unreadable") {
			t.Fatalf("setup: with head-3 unreadable the bot read %v and merged %v", first, g.merges())
		}
		r.step(t)
		g.mu.Lock()
		again := slices.Clone(g.checkReads[from:])
		g.mu.Unlock()
		for _, read := range first {
			head, answer, _ := strings.Cut(read, " ")
			if answer != "unreadable" && slices.ContainsFunc(again, func(r string) bool { return strings.HasPrefix(r, head+" ") }) {
				t.Errorf("the next step read %s again, which the step before read: reads %v, then %v", head, first, again)
			}
		}
		if !slices.Contains(again, "head-3 ") || !landed(t, r) {
			t.Fatalf("after the read came back: reads=%v staging=%+v calls=%v", again, r.first(t), g.calls)
		}
	})
	t.Run("a head that moved after a step read it is read again", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.pulls[7] = &landingPull{head: "head-7", base: botBranch}
		g.pulls[8] = &landingPull{head: "head-8", base: botBranch}
		unpageAll(g)
		g.checkReadFail["head-8"] = true
		r.step(t)
		g.mu.Lock()
		read := slices.Contains(g.checkReads, "head-7 ")
		delete(g.checkReadFail, "head-8")
		g.pulls[7].head = "head-7b"
		g.checks["head-7b"] = "success"
		g.mu.Unlock()
		if !read || len(g.merges()) != 0 {
			t.Fatalf("setup: the first step read %v and merged %v", g.checkReads, g.merges())
		}
		r.step(t)
		before(t, g, "post #7 head-7b failure", "merge #1 head-1")
		if !landed(t, r) {
			t.Fatalf("the group did not land after the sweep: staging=%+v calls=%v", r.first(t), g.calls)
		}
	})
	t.Run("a lease about to end reads no more heads", func(t *testing.T) {
		r, g := newLandingRig(t)
		unpageAll(g)
		lease := r.b.WindowLease
		r.b.WindowLease = func(ctx context.Context, fn func(context.Context) error) (bool, error) {
			return lease(ctx, func(ctx context.Context) error {
				ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				return fn(ctx)
			})
		}
		r.step(t)
		g.mu.Lock()
		reads := slices.Clone(g.checkReads)
		g.mu.Unlock()
		if len(reads) != 0 || len(g.posts()) != 0 || len(g.merges()) != 0 || strings.Contains(r.logs.String(), "sweep cannot read") {
			t.Fatalf("with 5 s of its lease left the bot read %v, posted %v and merged %v; logs:\n%s", reads, g.posts(), g.merges(), r.logs.String())
		}
		r.b.WindowLease = lease
		r.step(t)
		if !landed(t, r) {
			t.Fatalf("with the whole lease: staging=%+v calls=%v", r.first(t), g.calls)
		}
	})
}
