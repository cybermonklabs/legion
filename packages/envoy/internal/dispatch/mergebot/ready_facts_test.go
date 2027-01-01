package mergebot_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// TestMergeBotReadyFromFacts is the bot's part of c-ready (INFRA-7964's Verification). A pull
// request is ready only where every fact of R1 holds, and each case changes one fact. The git cases
// give GitHub's conflict result and the answer of Dispatch's git worker for the current main apart,
// over the harness's real worker and repository, and the window's pass hands the bot its facts: the
// conflict is the git worker's answer, and GitHub's answer changes nothing ("Readiness facts" in
// spec v190).
func TestMergeBotReadyFromFacts(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	// GitHub keeps its answer on the main that a sibling's squash merge replaced, with no test merge
	// commit at this head and main: CONFLICTING, or UNKNOWN as the collector reads a test merge commit
	// left on the old main (live run 20270101T061747Z-7961306c2fcb-e838). The head merges clean with
	// the new main. Its required checks passed at the head, and the rules also require merge-bot and
	// Legion merge order, the bot's and the window's own checks, neither with a run at the head; the
	// window posts from Dispatch's App, here the harness's App 1.
	t.Run("git_clean_github_conflicting", func(t *testing.T) {
		t.Parallel()
		for _, answer := range []string{mergewindow.MergeableConflicting, "UNKNOWN"} {
			t.Run(answer, func(t *testing.T) {
				t.Parallel()
				w := newGitFactsWindow(t, map[string]string{"m.txt": "main\n"}, requireOwnChecks)
				g, pr, s := w.judge(t, answer)
				if o := pr.GitHubReadiness; o == nil || o.Conflict != answer || o.MergeChecks != nil {
					t.Fatalf("setup: GitHub's facts of #1 are %+v; want its conflict result %s with no test merge commit", o, answer)
				}
				for _, name := range []string{checknames.MergeBotCheck, checknames.MergeOrderCheck} {
					o := pr.GitHubReadiness
					if !slices.Contains(o.Rules.Required, name) || o.HeadChecks == nil ||
						slices.ContainsFunc(o.HeadChecks.Contexts, func(c mergewindow.GitHubCheckEvidence) bool { return c.Name == name }) {
						t.Fatalf("setup: #1's rules %+v and head checks %+v; want %s required with no run", o.Rules, o.HeadChecks, name)
					}
				}
				if r := readyAtPass(pr, s); !r.Ready {
					t.Fatalf("the bot's readiness of #1 is %+v; want ready", r)
				}
				if !slices.Equal(botMembers(g), []int{1}) || len(g.LeftOut) != 0 {
					t.Fatalf("the group on main %.12s holds %v and leaves out\n%s\nwant #1, which merges clean with it",
						w.main, botMembers(g), leftOutText(g.LeftOut))
				}
			})
		}
	})
	// The head conflicts with the new main in git, where GitHub still answers MERGEABLE with a test
	// merge commit at this head and main.
	t.Run("git_conflict", func(t *testing.T) {
		t.Parallel()
		w := newGitFactsWindow(t, map[string]string{"p.txt": "main\n"})
		g, pr, s := w.judge(t, mergewindow.MergeableYes)
		if o := pr.GitHubReadiness; o == nil || o.Conflict != mergewindow.MergeableYes || o.MergeChecks == nil {
			t.Fatalf("setup: GitHub's facts of #1 are %+v; want MERGEABLE with a test merge commit", o)
		}
		if len(g.Members) != 0 {
			t.Fatalf("the group on main %.12s holds %v; want no member, since #1 conflicts with main in p.txt", w.main, botMembers(g))
		}
		if r := readyAtPass(pr, s); r.Reason != mergebot.LeftOutNotMergeable {
			t.Fatalf("the bot's readiness of #1 is %+v; want %s", r, mergebot.LeftOutNotMergeable)
		}
	})
	// The git worker gives no answer. An unknown answer is not clean, and the pull request waits.
	t.Run("git_unknown", func(t *testing.T) {
		t.Parallel()
		w := newGitFactsWindow(t, map[string]string{"m.txt": "main\n"})
		down := httptest.NewServer(http.NotFoundHandler())
		down.Close()
		w.h.Evaluator.Worker = conflicts.NewClient(down.URL, nil)
		g, pr, s := w.judge(t, mergewindow.MergeableYes)
		if len(g.Members) != 0 {
			t.Fatalf("the group holds %v with no answer of the git worker; want no member", botMembers(g))
		}
		if r := readyAtPass(pr, s); r.Reason != mergebot.LeftOutFactNotRead || r.Fact != mergebot.LeftOutFactMergeable {
			t.Fatalf("the bot's readiness of #1 is %+v; want the fact %s not read", r, mergebot.LeftOutFactMergeable)
		}
	})
}

// A group where GitHub's answers and the git worker's answers differ takes each head by the git
// worker's answer against the current main: #1, which GitHub answers CONFLICTING and which merges
// clean with main, joins it, and #2, which GitHub answers MERGEABLE and which conflicts with main,
// does not.
func TestMergeBotGroupTakesEachHeadByTheGitWorkersAnswer(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	w := newGitFactsWindow(t, map[string]string{"q.txt": "main\n"}, func(w *botWindow) {
		head := w.h.Commit(w.h.Origin.SHA("main"), "q edits q", map[string]string{"q.txt": "q\n"})
		w.h.Issue("ACME-2", "ACME", 2, "N")
		w.h.Exec(`insert into design_gate_publications (issue, published_at, open, open_present) values ('ACME-2', now(), true, true)`)
		w.h.OpenLinked(2, "ACME-2", head, "b2", "main")
		w.h.GitHub.Edit(2, func(p *mergewindowtest.Pull) { p.Mergeable = mergewindow.MergeableYes })
		w.h.Approve(2, head)
		w.h.Settle(2, head)
	})
	g, _, s := w.judge(t, mergewindow.MergeableConflicting)
	for _, pr := range s.PullRequests {
		if o := pr.GitHubReadiness; pr.Number == 2 && (o == nil || o.Conflict != mergewindow.MergeableYes) {
			t.Fatalf("setup: GitHub's facts of #2 are %+v; want MERGEABLE", o)
		}
	}
	if !slices.Equal(botMembers(g), []int{1}) {
		t.Fatalf("the group on main %.12s holds %v and leaves out\n%s\nwant #1 alone", w.main, botMembers(g), leftOutText(g.LeftOut))
	}
}

// requireOwnChecks has the rules require merge-bot from the bot's App and Legion merge order from
// the window's, beside ci-ok, and has the window post from Dispatch's App, the harness's App 1.
func requireOwnChecks(w *botWindow) {
	w.h.RequireChecks("ci-ok", checknames.MergeBotCheck, checknames.MergeOrderCheck)
	w.h.PinChecks(mergewindow.MergeBotApp, checknames.MergeBotCheck)
	w.h.PinChecks(1, checknames.MergeOrderCheck)
	load := w.h.Evaluator.Load
	w.h.Evaluator.Load = func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
		s, err := load(ctx, repo, now)
		s.Producer.DispatchApp = s.Producer.App
		return s, err
	}
}

// gitFactsWindow is newBotWindow's pull request #1, with an open design gate, on a main that a
// sibling's squash merge moved after GitHub made #1's test merge commit.
type gitFactsWindow struct {
	*botWindow
	main     string
	snapshot *mergewindow.Snapshot
}

func newGitFactsWindow(t *testing.T, files map[string]string, more ...func(*botWindow)) *gitFactsWindow {
	t.Helper()
	w := &gitFactsWindow{botWindow: newBotWindow(t, mergebot.ModePrint)}
	for _, f := range more {
		f(w.botWindow)
	}
	base := w.h.Origin.SHA("main")
	w.main = w.h.Commit(base, "a sibling's squash merge", files)
	w.h.PushMain(base, w.main)
	hook := w.h.Evaluator.OnEvaluation
	w.h.Evaluator.OnEvaluation = func(ctx context.Context, repo string, s mergewindow.Snapshot, e mergewindow.Evaluation) {
		w.mu.Lock()
		w.snapshot = &s
		w.mu.Unlock()
		hook(ctx, repo, s, e)
	}
	return w
}

// judge has GitHub answer mergeable for #1, reads GitHub's facts at the current main, runs one
// pass of the window and a step of the bot, and answers the one group the bot recorded, with #1 as
// the pass's snapshot holds it and that snapshot.
func (w *gitFactsWindow) judge(t *testing.T, mergeable string) (mergebot.Group, mergewindow.PullRequest, mergewindow.Snapshot) {
	t.Helper()
	w.h.GitHub.Edit(1, func(p *mergewindowtest.Pull) { p.Mergeable = mergeable })
	w.h.Reconcile()
	w.h.Pass()
	w.bot.Step(t.Context())
	w.mu.Lock()
	judged := w.snapshot
	w.mu.Unlock()
	if judged == nil {
		t.Fatal("the window handed the bot no pass")
	}
	s := *judged
	if s.BaseSHA != w.main {
		t.Fatalf("setup: the pass judged main at %.12s; want the sibling's merge %.12s", s.BaseSHA, w.main)
	}
	groups := w.groups(t)
	if len(groups) != 1 || groups[0].BaseSHA != w.main {
		t.Fatalf("the bot recorded %+v; want one group on main %.12s", groups, w.main)
	}
	i := slices.IndexFunc(s.PullRequests, func(pr mergewindow.PullRequest) bool { return pr.Number == 1 })
	if i < 0 || s.PullRequests[i].Head != w.head {
		t.Fatalf("setup: the pass's snapshot holds no #1 at %.12s: %+v", w.head, s.PullRequests)
	}
	return groups[0], s.PullRequests[i], s
}

// readyAtPass is the bot's readiness of pr in the pass whose snapshot is s, as the window would
// free it, with its issue's results accepted.
func readyAtPass(pr mergewindow.PullRequest, s mergewindow.Snapshot) mergebot.Readiness {
	admission := mergewindow.Admission{Number: pr.Number, Head: pr.Head, Kind: mergewindow.Free}
	return mergebot.Ready(pr, admission, acceptedIssueResults(), s.DefaultBranch, s.BaseSHA, s.Producer.DispatchApp)
}
