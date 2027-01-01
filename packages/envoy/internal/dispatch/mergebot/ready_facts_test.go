package mergebot_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMergeBotReadyFromFacts is the bot's part of c-ready (INFRA-7964's Verification). A pull
// request is ready only where every fact of R1 holds, and each case changes one fact of
// every_fact_holds: of #7 of one pass as the bot reads it (factsInput), or of the harness's #1,
// which the window's pass over the real worker and repository hands the bot, where the fact lives in
// what the window reads. The git cases give GitHub's conflict result and the answer of Dispatch's git
// worker for the current main apart: the conflict is the git worker's answer, and GitHub's answer
// changes nothing ("Readiness facts" in spec v190). A case that changes a fact to one that still
// holds takes the pull request; its control changes it to one that does not.
func TestMergeBotReadyFromFacts(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	t.Run("every_fact_holds", func(t *testing.T) {
		t.Parallel()
		requireFactsTaken(t, func(*mergewindow.PullRequest, *mergebot.Input) {})
		w := newGitFactsWindow(t, map[string]string{"m.txt": "main\n"})
		g, pr, s := w.judge(t, mergewindow.MergeableYes)
		if r := readyAtPass(pr, s); !r.Ready {
			t.Fatalf("the bot's readiness of the harness's #1 is %+v; want ready", r)
		}
		if !slices.Equal(botMembers(g), []int{1}) || len(g.LeftOut) != 0 {
			t.Fatalf("the group holds %v and leaves out\n%s\nwant #1", botMembers(g), leftOutText(g.LeftOut))
		}
	})
	t.Run("closed_or_draft", func(t *testing.T) {
		t.Parallel()
		requireFactsLeftOut(t, func(p *mergewindow.PullRequest, _ *mergebot.Input) { p.Draft = true }, mergebot.LeftOut{Reason: mergebot.LeftOutDraft})
		w := newGitFactsWindow(t, map[string]string{"m.txt": "main\n"})
		w.h.Reconcile()
		w.h.Exec(`update pull_request_heads set state = 'closed' where lower(repo) = lower($1) and number = 1`, mergewindowtest.Repo)
		w.h.Pass()
		w.bot.Step(t.Context())
		w.mu.Lock()
		judged := w.snapshot
		w.mu.Unlock()
		if judged == nil {
			t.Fatal("the window handed the bot no pass")
		}
		if slices.ContainsFunc(judged.PullRequests, func(pr mergewindow.PullRequest) bool { return pr.Number == 1 }) {
			t.Fatalf("the pass's snapshot holds closed #1: %+v", judged.PullRequests)
		}
		for _, g := range w.groups(t) {
			if slices.Contains(botMembers(g), 1) {
				t.Fatalf("a group holds closed #1: %+v", g)
			}
		}
	})
	t.Run("review_required", func(t *testing.T) {
		t.Parallel()
		requireFactsLeftOut(t, func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.GitHubReadiness.Review = "REVIEW_REQUIRED"
		}, mergebot.LeftOut{Reason: mergebot.LeftOutNotApproved})
	})
	t.Run("changes_requested", func(t *testing.T) {
		t.Parallel()
		requireFactsLeftOut(t, func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.GitHubReadiness.Review = "CHANGES_REQUESTED"
		}, mergebot.LeftOut{Reason: mergebot.LeftOutNotApproved})
	})
	t.Run("review_empty_no_rule", func(t *testing.T) {
		t.Parallel()
		requireFactsTaken(t, func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.GitHubReadiness.Review = "NONE"
			p.GitHubReadiness.Rules.Reviews = mergewindow.ReviewRules{}
		})
	})
	t.Run("review_empty_with_rule", func(t *testing.T) {
		t.Parallel()
		requireFactsLeftOut(t, func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.GitHubReadiness.Review = "NONE"
			p.GitHubReadiness.Rules.Reviews = mergewindow.ReviewRules{Approvals: 1}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactReviews})
	})
	t.Run("no_review_rows_read", func(t *testing.T) {
		t.Parallel()
		w := newGitFactsWindow(t, map[string]string{"m.txt": "main\n"}, func(w *botWindow) { w.h.RequireCodeOwnerReview() })
		w.h.GitHub.Edit(1, func(p *mergewindowtest.Pull) { p.Approvals, p.ReviewDecision = nil, "APPROVED" })
		g, pr, s := w.judge(t, mergewindow.MergeableYes)
		if o := pr.GitHubReadiness; o == nil || o.Review != "APPROVED" || o.Rules == nil || !o.Rules.Reviews.CodeOwners {
			t.Fatalf("setup: GitHub's facts of #1 are %+v; want GitHub's approval under a code-owner rule", o)
		}
		if r := readyAtPass(pr, s); !r.Ready || !slices.Equal(botMembers(g), []int{1}) {
			t.Fatalf("the bot's readiness of #1 is %+v and the group holds %v, leaving out\n%s\nwant #1 on GitHub's decision alone",
				r, botMembers(g), leftOutText(g.LeftOut))
		}
		reader := delivery.NewWindowReconcile(w.h.Store.Pool, w.h.GitHubClient(), w.h.CI, []string{mergewindowtest.Repo}, nil).
			WithGitHubReadiness([]string{mergewindowtest.Repo})
		asksForAReview := func(request string) string {
			for _, asked := range []string{"latestOpinionatedReviews", "latestReviews", "reviews(", "/reviews", "PullRequestReview",
				"requestedReviewer", "requested_reviewers", "CODEOWNERS", "codeowners", "teams", "Team"} {
				if strings.Contains(request, asked) {
					return asked
				}
			}
			return ""
		}
		for _, planted := range []string{`query{repository(owner:"acme",name:"widgets"){pullRequest(number:1){reviews(first:1){nodes{state}}}}}`,
			"GET /repos/acme/widgets/contents/.github/CODEOWNERS", "GET /orgs/acme/teams/owners/members"} {
			if asksForAReview(planted) == "" {
				t.Fatalf("control: the scan names no review read in %s", planted)
			}
		}
		queries, rest := len(w.h.GitHub.GraphQLQueries()), len(w.h.GitHub.RESTRequests())
		if err := sweepGitHubReadiness(t, reader); err != nil {
			t.Logf("the readiness sweep over the fake GitHub: %v", err)
		}
		reads := 0
		for _, query := range w.h.GitHub.GraphQLQueries()[queries:] {
			if strings.Contains(query, "readinessHead") {
				reads++
			}
			if asked := asksForAReview(query); asked != "" {
				t.Fatalf("the readiness sweep asks GitHub for %s: %s", asked, query)
			}
		}
		calls := w.h.GitHub.RESTRequests()[rest:]
		for _, call := range calls {
			if asked := asksForAReview(call); asked != "" {
				t.Fatalf("the readiness sweep asks GitHub for %s: %s", asked, call)
			}
		}
		if reads == 0 || len(calls) == 0 {
			t.Fatalf("UNKNOWN: the sweep sent %d reads of #1's facts and %d REST calls to the fake GitHub, so no read of each kind was checked", reads, len(calls))
		}
	})
	t.Run("required_missing_running_or_failed", func(t *testing.T) {
		t.Parallel()
		out := mergebot.LeftOut{Reason: mergebot.LeftOutCheckNotPassed, Check: "legion-verdict"}
		requireFactsLeftOut(t, func(p *mergewindow.PullRequest, _ *mergebot.Input) { removeObservedCheck(p, "legion-verdict") }, out)
		requireFactsLeftOut(t, func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			check := observedCheck(p, "legion-verdict")
			check.State, check.Conclusion = "IN_PROGRESS", ""
		}, out)
		requireFactsLeftOut(t, func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			observedCheck(p, "legion-verdict").Conclusion = "FAILURE"
		}, out)
	})
	t.Run("required_stopped_at_limit", func(t *testing.T) {
		t.Parallel()
		requireFactsLeftOut(t, func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			observedCheck(p, "legion-verdict").Conclusion = "TIMED_OUT"
		}, mergebot.LeftOut{Reason: mergebot.LeftOutCheckNotPassed, Check: "legion-verdict"})
	})
	t.Run("required_unread", func(t *testing.T) {
		t.Parallel()
		checks := mergebot.LeftOut{Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactChecks}
		requireFactsLeftOut(t, func(p *mergewindow.PullRequest, _ *mergebot.Input) { p.GitHubReadiness.HeadChecks = nil }, checks)
		requireFactsLeftOut(t, func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.GitHubReadiness.HeadChecks.Commit = botHead(99)
		}, checks)
		requireFactsLeftOut(t, func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.GitHubReadiness.Rules.Checks.Read = false
		}, mergebot.LeftOut{Reason: mergebot.LeftOutFactNotRead, Fact: mergewindow.UnreadReviewRules})
	})
	t.Run("required_other_app", func(t *testing.T) {
		t.Parallel()
		out := mergebot.LeftOut{Reason: mergebot.LeftOutCheckNotPassed, Check: "legion-verdict"}
		requireFactsLeftOut(t, func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			observedCheck(p, "legion-verdict").App = factsOtherApp
		}, out)
		requireFactsLeftOut(t, func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			observedCheck(p, "legion-verdict").Conclusion = "FAILURE"
			p.GitHubReadiness.HeadChecks.Contexts = append(p.GitHubReadiness.HeadChecks.Contexts, mergewindow.GitHubCheckEvidence{
				Name: "legion-verdict", App: factsOtherApp, Run: 30, State: "COMPLETED", Conclusion: "SUCCESS"})
		}, out)
	})
	t.Run("merge_bot_and_window_left_out", func(t *testing.T) {
		t.Parallel()
		own := func(p *mergewindow.PullRequest) {
			o := p.GitHubReadiness
			o.Rules.Required = append(o.Rules.Required, checknames.MergeBotCheck, checknames.MergeWindowCheck, checknames.MergeOrderCheck)
			o.Rules.Checks.CheckApps[checknames.MergeBotCheck] = []int64{mergewindow.MergeBotApp}
			o.Rules.Checks.CheckApps[checknames.MergeWindowCheck] = []int64{factsDispatchApp}
			o.Rules.Checks.CheckApps[checknames.MergeOrderCheck] = []int64{factsDispatchApp}
		}
		requireFactsTaken(t, func(p *mergewindow.PullRequest, _ *mergebot.Input) { own(p) })
		requireFactsTaken(t, func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			own(p)
			for name, app := range map[string]int64{checknames.MergeBotCheck: mergewindow.MergeBotApp,
				checknames.MergeWindowCheck: factsDispatchApp, checknames.MergeOrderCheck: factsDispatchApp} {
				p.GitHubReadiness.HeadChecks.Contexts = append(p.GitHubReadiness.HeadChecks.Contexts, mergewindow.GitHubCheckEvidence{
					Name: name, App: app, Run: 40, State: "COMPLETED", Conclusion: "FAILURE"})
			}
		})
		requireFactsLeftOut(t, func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			own(p)
			p.GitHubReadiness.Rules.Checks.CheckApps[checknames.MergeWindowCheck] = []int64{factsOtherApp}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutCheckNotPassed, Check: checknames.MergeWindowCheck})
	})
	t.Run("dispatch_verification_required", func(t *testing.T) {
		t.Parallel()
		verification := func(p *mergewindow.PullRequest, app int64, conclusion string) {
			o := p.GitHubReadiness
			o.Rules.Required = append(o.Rules.Required, checknames.DispatchVerificationCheck)
			o.HeadChecks.Contexts = append(o.HeadChecks.Contexts, mergewindow.GitHubCheckEvidence{
				Name: checknames.DispatchVerificationCheck, App: app, Run: 50, State: "COMPLETED", Conclusion: conclusion})
		}
		out := mergebot.LeftOut{Reason: mergebot.LeftOutCheckNotPassed, Check: checknames.DispatchVerificationCheck}
		requireFactsTaken(t, func(p *mergewindow.PullRequest, _ *mergebot.Input) { verification(p, factsDispatchApp, "SUCCESS") })
		requireFactsLeftOut(t, func(p *mergewindow.PullRequest, _ *mergebot.Input) { verification(p, factsDispatchApp, "FAILURE") }, out)
		requireFactsLeftOut(t, func(p *mergewindow.PullRequest, _ *mergebot.Input) { verification(p, factsOtherApp, "SUCCESS") }, out)
		requireFactsLeftOut(t, func(p *mergewindow.PullRequest, in *mergebot.Input) {
			verification(p, factsDispatchApp, "SUCCESS")
			in.Snapshot.Producer.DispatchApp = 0
		}, out)
	})
	t.Run("neutral_and_skipped_pass", func(t *testing.T) {
		t.Parallel()
		for _, conclusion := range []string{"NEUTRAL", "SKIPPED"} {
			requireFactsTaken(t, func(p *mergewindow.PullRequest, _ *mergebot.Input) {
				observedCheck(p, "legion-verdict").Conclusion = conclusion
			})
		}
	})
	t.Run("stack_layer_main_rules", func(t *testing.T) {
		t.Parallel()
		layers := func(ref string) (mergebot.Group, mergebot.Input) {
			lower := stackBottom(readyPull(7, 1))
			upper := stackedOn(readyPull(8, 2), lower)
			upper.GitHubReadiness.Rules.Ref = ref
			in := botInput([]mergewindow.PullRequest{lower, upper}, 50)
			in.Snapshot.Producer.DispatchApp = factsDispatchApp
			return mergebot.Build(in), in
		}
		if g, _ := layers(botBranch); !slices.Equal(botMembers(g), []int{7, 8}) || len(g.LeftOut) != 0 {
			t.Fatalf("the group holds %v and leaves out\n%s\nwant #7 and its upper layer #8, under main's rules", botMembers(g), leftOutText(g.LeftOut))
		}
		g, in := layers(readyPull(7, 1).HeadRef)
		upper := in.Snapshot.PullRequests[1]
		want := []mergebot.LeftOut{{Number: 8, Head: upper.Head, Rank: upper.Rank, Reason: mergebot.LeftOutFactNotRead, Fact: mergewindow.UnreadReviewRules}}
		if !slices.Equal(botMembers(g), []int{7}) || !leftOutEqual(g.LeftOut, want) {
			t.Fatalf("control: #8 read under its base branch's rules: the group holds %v and leaves out\n%s\nwant #7, with\n%s",
				botMembers(g), leftOutText(g.LeftOut), leftOutText(want))
		}
	})
	t.Run("window_holds", func(t *testing.T) {
		t.Parallel()
		requireFactsLeftOut(t, func(_ *mergewindow.PullRequest, in *mergebot.Input) {
			in.Evaluation.Admissions[0].Kind = mergewindow.Held
		}, mergebot.LeftOut{Reason: mergebot.LeftOutHeld})
	})
	t.Run("issue_check_failed", func(t *testing.T) {
		t.Parallel()
		requireFactsLeftOut(t, func(_ *mergewindow.PullRequest, in *mergebot.Input) {
			in.Results[7] = acceptedIssueResults("c-ready")
		}, mergebot.LeftOut{Reason: mergebot.LeftOutIssueResultsNotPassed})
	})
	t.Run("issue_not_accepted", func(t *testing.T) {
		t.Parallel()
		requireFactsLeftOut(t, func(_ *mergewindow.PullRequest, in *mergebot.Input) {
			in.Results[7] = mergebot.IssueResults{Read: true, AcceptanceRequired: true}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutIssueAcceptanceNotPassed})
	})
	t.Run("legion_branch_design_closed", func(t *testing.T) {
		t.Parallel()
		requireFactsLeftOut(t, func(p *mergewindow.PullRequest, in *mergebot.Input) {
			p.HeadRef, p.StoredHeadRef = "legion/INFRA-7", "legion/INFRA-7"
			results := acceptedIssueResults()
			results.DesignGateNotOpen = true
			in.Results[7] = results
		}, mergebot.LeftOut{Reason: mergebot.LeftOutDesignGateNotOpen})
	})
	t.Run("no_issue", func(t *testing.T) {
		t.Parallel()
		requireFactsTaken(t, func(p *mergewindow.PullRequest, in *mergebot.Input) {
			p.Rank = mergewindow.DeliveryRank{Known: true}
			in.Results[7] = mergebot.IssueResults{Read: true}
		})
		requireFactsLeftOut(t, func(_ *mergewindow.PullRequest, in *mergebot.Input) {
			in.Results[7] = mergebot.IssueResults{Read: true}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutIssueAcceptanceNotPassed})
	})
	t.Run("issue_unreadable_waits", func(t *testing.T) {
		t.Parallel()
		requireFactsLeftOut(t, func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.Rank = mergewindow.DeliveryRank{Unread: "the Dispatch issue of #7"}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactRank})
		requireFactsLeftOut(t, func(_ *mergewindow.PullRequest, in *mergebot.Input) {
			in.Results[7] = mergebot.IssueResults{}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactIssueResults})
	})
	t.Run("group_provable_check_not_kept_out", func(t *testing.T) {
		t.Parallel()
		in := scopeInput(mergebot.ModeLand, readyPull(7, 1))
		results := acceptedIssueResults()
		results.GroupTargets = []mergebot.GroupTargetCheck{{ID: "c-group-only", Target: "//pkg:x_test"}}
		in.Results[7] = results
		if g := mergebot.Build(in); !slices.Equal(botMembers(g), []int{7}) || len(g.LeftOut) != 0 {
			t.Fatalf("the group holds %v and leaves out\n%s\nwant #7", botMembers(g), leftOutText(g.LeftOut))
		}
		results.Failing = []string{"c-group-only"}
		in.Results[7] = results
		if g := mergebot.Build(in); len(g.Members) != 0 || len(g.LeftOut) != 1 || g.LeftOut[0].Reason != mergebot.LeftOutIssueResultsNotPassed {
			t.Fatalf("control: the group holds %v and leaves out\n%s\nwant #7 left out as %s",
				botMembers(g), leftOutText(g.LeftOut), mergebot.LeftOutIssueResultsNotPassed)
		}
	})
	t.Run("link_before_line", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			link  bool
			issue string
		}{{"link", true, "ACME-1"}, {"line_alone", false, "ACME-2"}} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				w, asked := newClaimsBotWindow(t, tc.link)
				w.h.Pass()
				w.bot.Step(t.Context())
				groups := w.groups(t)
				if len(groups) != 1 {
					t.Fatalf("the bot recorded %+v; want one group", groups)
				}
				w.mu.Lock()
				issues := slices.Clone(*asked)
				w.mu.Unlock()
				if len(issues) == 0 || slices.ContainsFunc(issues, func(issue string) bool { return issue != tc.issue }) {
					t.Fatalf("the bot read the results of %v; want %s alone", issues, tc.issue)
				}
				g := groups[0]
				if tc.link {
					if !slices.Equal(botMembers(g), []int{1}) || len(g.LeftOut) != 0 {
						t.Fatalf("the group holds %v and leaves out\n%s\nwant #1 on ACME-1's results", botMembers(g), leftOutText(g.LeftOut))
					}
					return
				}
				if len(g.Members) != 0 || len(g.LeftOut) != 1 || g.LeftOut[0].Reason != mergebot.LeftOutIssueResultsNotPassed {
					t.Fatalf("control: the group holds %v and leaves out\n%s\nwant #1 left out on ACME-2's failing results",
						botMembers(g), leftOutText(g.LeftOut))
				}
			})
		}
	})
	t.Run("unbranched_check_no_result", func(t *testing.T) {
		t.Parallel()
		requireFactsTaken(t, func(_ *mergewindow.PullRequest, in *mergebot.Input) {
			results := acceptedIssueResults("c-unbranched")
			results.NoBranchNoResult = []string{"c-unbranched"}
			in.Results[7] = results
		})
		requireFactsLeftOut(t, func(_ *mergewindow.PullRequest, in *mergebot.Input) {
			in.Results[7] = acceptedIssueResults("c-unbranched")
		}, mergebot.LeftOut{Reason: mergebot.LeftOutIssueResultsNotPassed})
	})
	t.Run("ready_comment_alone", func(t *testing.T) {
		t.Parallel()
		w := newGitFactsWindow(t, map[string]string{"m.txt": "main\n"})
		w.h.GitHub.Edit(1, func(p *mergewindowtest.Pull) { p.Approvals, p.ReviewDecision = nil, "REVIEW_REQUIRED" })
		w.h.Deliver(map[string]any{"kind": "comment", "action": "created", "number": "1", "body": "READY", "author": "alice"})
		g, pr, s := w.judge(t, mergewindow.MergeableYes)
		if o := pr.GitHubReadiness; o == nil || o.Review != "REVIEW_REQUIRED" {
			t.Fatalf("setup: GitHub's facts of #1 are %+v; want GitHub's decision REVIEW_REQUIRED", o)
		}
		if r := readyAtPass(pr, s); r.Ready || r.Reason != mergebot.LeftOutNotApproved || len(g.Members) != 0 {
			t.Fatalf("the bot's readiness of #1 is %+v and the group holds %v; want #1 left out as %s", r, botMembers(g), mergebot.LeftOutNotApproved)
		}
	})
	t.Run("git_clean_github_conflicting", func(t *testing.T) {
		t.Parallel()
		for _, answer := range []string{mergewindow.MergeableConflicting, "UNKNOWN"} {
			t.Run(answer, func(t *testing.T) {
				t.Parallel()
				w := newGitFactsWindow(t, map[string]string{"m.txt": "main\n"}, requireOwnChecks)
				g, pr, s := w.judge(t, answer)
				if o := pr.GitHubReadiness; o == nil || o.Conflict != answer {
					t.Fatalf("setup: GitHub's facts of #1 are %+v; want its conflict result %s", o, answer)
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
	t.Run("git_conflict", func(t *testing.T) {
		t.Parallel()
		w := newGitFactsWindow(t, map[string]string{"p.txt": "main\n"})
		g, pr, s := w.judge(t, mergewindow.MergeableYes)
		if o := pr.GitHubReadiness; o == nil || o.Conflict != mergewindow.MergeableYes {
			t.Fatalf("setup: GitHub's facts of #1 are %+v; want MERGEABLE", o)
		}
		if len(g.Members) != 0 {
			t.Fatalf("the group on main %.12s holds %v; want no member, since #1 conflicts with main in p.txt", w.main, botMembers(g))
		}
		if r := readyAtPass(pr, s); r.Reason != mergebot.LeftOutNotMergeable {
			t.Fatalf("the bot's readiness of #1 is %+v; want %s", r, mergebot.LeftOutNotMergeable)
		}
	})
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
// does not, and the bot's readiness of #2 names the conflict. The window frees no pull request that
// conflicts with main, so the group's list of left-out pull requests does not name #2.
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
	i := slices.IndexFunc(s.PullRequests, func(pr mergewindow.PullRequest) bool { return pr.Number == 2 })
	if i < 0 {
		t.Fatalf("setup: the pass's snapshot holds no #2: %+v", s.PullRequests)
	}
	if o := s.PullRequests[i].GitHubReadiness; o == nil || o.Conflict != mergewindow.MergeableYes {
		t.Fatalf("setup: GitHub's facts of #2 are %+v; want MERGEABLE", o)
	}
	if !slices.Equal(botMembers(g), []int{1}) {
		t.Fatalf("the group on main %.12s holds %v and leaves out\n%s\nwant #1 alone", w.main, botMembers(g), leftOutText(g.LeftOut))
	}
	if r := readyAtPass(s.PullRequests[i], s); r.Reason != mergebot.LeftOutNotMergeable {
		t.Fatalf("the bot's readiness of #2 is %+v; want %s: git answers that it conflicts with main in q.txt", r, mergebot.LeftOutNotMergeable)
	}
}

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

func readyAtPass(pr mergewindow.PullRequest, s mergewindow.Snapshot) mergebot.Readiness {
	admission := mergewindow.Admission{Number: pr.Number, Head: pr.Head, Kind: mergewindow.Free}
	return mergebot.Ready(pr, admission, acceptedIssueResults(), s.DefaultBranch, s.BaseSHA, s.Producer.DispatchApp)
}

const factsDispatchApp, factsOtherApp = 555, 777

func factsInput(change func(*mergewindow.PullRequest, *mergebot.Input)) mergebot.Input {
	in := botInput([]mergewindow.PullRequest{readyPull(7, 1)}, 50)
	in.Snapshot.Producer.DispatchApp = factsDispatchApp
	change(&in.Snapshot.PullRequests[0], &in)
	return in
}

func requireFactsTaken(t *testing.T, change func(*mergewindow.PullRequest, *mergebot.Input)) {
	t.Helper()
	if g := mergebot.Build(factsInput(change)); !slices.Equal(botMembers(g), []int{7}) || len(g.LeftOut) != 0 {
		t.Fatalf("the group holds %v and leaves out\n%s\nwant #7", botMembers(g), leftOutText(g.LeftOut))
	}
}

func requireFactsLeftOut(t *testing.T, change func(*mergewindow.PullRequest, *mergebot.Input), want mergebot.LeftOut) {
	t.Helper()
	in := factsInput(change)
	p := in.Snapshot.PullRequests[0]
	want.Number, want.Head, want.Rank = 7, p.Head, p.Rank
	requireLeftOut(t, mergebot.Build(in), want)
}

func newClaimsBotWindow(t *testing.T, link bool) (*botWindow, *[]string) {
	t.Helper()
	database := storetest.Open(t)
	h := mergewindowtest.NewHarness(t, database, mergewindowtest.ReadsHeads(true))
	h.GitHub.ServePullReads()
	w := &botWindow{h: h, store: mergebotstore.New(database.Pool), gh: newFakeReads(t)}
	w.head = h.Commit(h.Origin.SHA("main"), "p edits p", map[string]string{"p.txt": "p\n"})
	for _, key := range []string{"ACME-1", "ACME-2"} {
		h.Issue(key, "ACME", 2, "M")
		h.Exec(`insert into design_gate_publications (issue, published_at, open, open_present) values ($1, now(), true, true)`, key)
	}
	h.Open(1, "", w.head, "b1", "main")
	h.GitHub.Edit(1, func(p *mergewindowtest.Pull) {
		p.Title, p.Body, p.Mergeable = "feat: pull request 1", "Make the change.\n\nDispatch: ACME-2", mergewindow.MergeableYes
	})
	if link {
		h.Exec(`insert into issue_external_links (issue_key, url, kind) values ('ACME-1', $1, 'url')`,
			fmt.Sprintf("https://github.com/%s/pull/1", mergewindowtest.Repo))
	}
	if err := h.Attributor.RefreshPullRequestHead(t.Context(), h.Store.Pool, h.GitHubClient(), nil, nil, mergewindowtest.Repo, 1, time.Now()); err != nil {
		t.Fatalf("the read of #1: %v", err)
	}
	h.Approve(1, w.head)
	h.Settle(1, w.head)
	h.Reconcile()
	asked := new([]string)
	w.bot = &mergebot.Bot{Modes: mergebot.Modes{mergewindowtest.Repo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{mergewindowtest.Repo: 4},
		Store: w.store, GitHub: w.gh, Now: h.Clock.Now, Rules: h.Rules,
		Results: func(_ context.Context, issue, _, _, _ string, _ int) (mergebot.IssueResults, error) {
			w.mu.Lock()
			defer w.mu.Unlock()
			*asked = append(*asked, issue)
			if issue == "ACME-1" {
				return acceptedIssueResults(), nil
			}
			return acceptedIssueResults("c-ready"), nil
		}}
	h.Evaluator.OnPass = w.bot.OnPass
	h.Evaluator.WantsJudgement = w.bot.WantsJudgement
	h.Evaluator.OnEvaluation = w.bot.OnEvaluation
	return w, asked
}
