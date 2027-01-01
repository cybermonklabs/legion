package mergebot_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const notMergeable = `HTTP 405: {"message":"Pull Request is not mergeable"}`

func (w *waitingLanding) noConflictResult(numbers ...int) {
	for _, number := range numbers {
		w.conflictAtGitHub(number, mergewindow.MergeableUnknown, mergewindow.PullRequestVerdict{
			Number: number, Kind: mergewindow.NotJudged, Unread: []string{fmt.Sprintf("GitHub's conflict result for #%d", number)}})
	}
}

func (w *waitingLanding) conflictAtGitHub(number int, conflict string, verdict mergewindow.PullRequestVerdict) {
	e := &w.readiness.Evaluation
	o := *w.pull(number).GitHubReadiness
	o.Conflict, o.MergeabilityPending, o.MergeCommit, o.MergeChecks = conflict, conflict == mergewindow.MergeableUnknown, "", nil
	w.pull(number).GitHubReadiness = &o
	e.Admissions = slices.DeleteFunc(slices.Clone(e.Admissions), func(a mergewindow.Admission) bool { return a.Number == number })
	e.Heads = append(e.Heads, mergewindow.HeadVerdict{Head: w.pull(number).Head, PullRequests: []mergewindow.PullRequestVerdict{verdict}})
}

func (w *waitingLanding) requireMerges(t *testing.T, when string, want ...string) {
	t.Helper()
	if got := w.g.merges(); !slices.Equal(got, want) {
		t.Fatalf("%s: merge calls = %v, want %v; failure=%q\n%s", when, got, want, landingFailureOf(t, w.stagingRig, w.staging), w.logs.String())
	}
}

// GitHub can give no conflict result for a pull request for hours. The bot does not use GitHub's
// own conflict result (dispatch://INFRA-7964/spec#b-r-ready): git's answer decides, so the landing
// merges each unit in the step in which git merges it cleanly.
func TestALandingMergesWithoutWaitingForAConflictResultGitHubDoesNotGive(t *testing.T) {
	w := newWaitingLanding(t, 2)
	w.noConflictResult(1, 2)
	w.step(t)
	w.requireMerges(t, "in the first step", "merge #1 head-1")
	w.landSteps(t, w.g, 2)
	w.requireMerges(t, "right after the first merge", "merge #1 head-1", "merge #2 head-2")
	if !landed(t, w.stagingRig) {
		t.Fatal("the landing did not end after its last merge")
	}
}

type landingRESTPull struct {
	*landingGitHub
	reads mergebotgithub.Reads
}

func (g landingRESTPull) PullRequest(ctx context.Context, repo string, number int) (mergebot.PullRequestState, error) {
	return g.reads.PullRequest(ctx, repo, number)
}

// The landing waits for git's answer for the tested head, and makes the merge call in the step in
// which git answers cleanly. GitHub's conflict result neither starts nor ends that wait: the live one
// (`mergeable` in GET /repos/{owner}/{repo}/pulls/{number}: null, true, false or absent), which the
// real reader reads from a stand-in GitHub, and the one the merge window stored.
func TestALandingWaitsForGitWhateverGitHubsConflictResultSays(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, mergeable, stored string
	}{
		{"live null", "null", ""},
		{"live null, stored UNKNOWN", "null", mergewindow.MergeableUnknown},
		{"live true, stored UNKNOWN", "true", mergewindow.MergeableUnknown},
		{"live false, stored UNKNOWN", "false", mergewindow.MergeableUnknown},
		{"live false, stored CONFLICTING", "false", mergewindow.MergeableConflicting},
		{"no live answer, stored UNKNOWN", "", mergewindow.MergeableUnknown},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := newWaitingLanding(t, 1)
			switch row.stored {
			case mergewindow.MergeableUnknown:
				w.noConflictResult(1)
			case mergewindow.MergeableConflicting:
				w.conflictAtGitHub(1, mergewindow.MergeableConflicting, mergewindow.PullRequestVerdict{Number: 1, Kind: mergewindow.Free})
			}
			mergeable := ""
			if row.mergeable != "" {
				mergeable = `,"mergeable":` + row.mergeable
			}
			baseURL := githubtest.Server(t, githubtest.Spec{Token: "read-token", Handle: func(rw http.ResponseWriter, req *http.Request) {
				if req.Method != http.MethodGet || req.URL.Path != "/repos/"+stagingRepo+"/pulls/1" {
					githubtest.Unexpected(t, rw, req)
					return
				}
				pull, err := w.g.PullRequest(req.Context(), stagingRepo, 1)
				if err != nil {
					t.Error(err)
					http.Error(rw, "pull request unread", http.StatusNotFound)
					return
				}
				_, _ = fmt.Fprintf(rw, `{"head":{"sha":%q},"base":{"ref":%q,"sha":%q},"merged":%t,"merge_commit_sha":%q%s}`,
					pull.Head, pull.Base, pull.BaseSHA, pull.Merged, pull.MergeCommit, mergeable)
			}})
			client, err := githubapp.NewRepositoryReader(baseURL, func(context.Context, string, string) (string, int64, time.Time, error) {
				return "read-token", 7, time.Now().Add(time.Hour), nil
			})
			if err != nil {
				t.Fatal(err)
			}
			w.b.StagingGitHub = landingRESTPull{w.g, mergebotgithub.New(client)}

			w.builder.changeFails = 1
			w.step(t)
			w.requireMerges(t, "while git has not answered")
			w.requireOpen(t, "while git has not answered")
			w.builder.changeFails = 0
			w.stepAfter(t, time.Second)
			w.requireMerges(t, "in the step in which git answered", "merge #1 head-1")
		})
	}
}

// Only the unit that merges next needs git's answer: that of a later member can change with each
// merge before it. Neither git's silence nor GitHub's on a later member holds an earlier unit.
func TestALandingMergesWhileALaterMemberHasNoAnswer(t *testing.T) {
	for name, hold := range map[string]func(*waitingLanding){
		"GitHub gives no conflict result for #2": func(w *waitingLanding) { w.noConflictResult(2) },
		"git has not answered for #2":            func(w *waitingLanding) { w.builder.changeFails = 2 },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWaitingLanding(t, 2)
			hold(w)
			w.step(t)
			w.requireMerges(t, "while the later member has no answer", "merge #1 head-1")
		})
	}
}

// GitHub's first refusal of a merge call ends nothing while main stands: the bot takes its success
// back and calls again a minute later. With or without a conflict result, the first call goes out in
// the first step.
func TestALandingCallsAgainAfterGitHubRefusesItsMerge(t *testing.T) {
	for _, row := range []struct {
		name     string
		noResult bool
		refusal  string
	}{
		{"with no conflict result", true, notMergeable},
		{"with a conflict result", false, `HTTP 405: {"message":"Repository rule violations found"}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWaitingLanding(t, 2)
			if row.noResult {
				w.noConflictResult(1)
			}
			w.g.refuse[1] = row.refusal
			w.step(t)
			w.requireMerges(t, "at the first call", "merge #1 head-1")
			w.requireOpen(t, "after a refusal")
			if w.g.check("head-1") != "failure" || !strings.Contains(w.g.text("head-1"), row.refusal) {
				t.Fatalf("the head keeps a success, or does not show GitHub's words: %q %q", w.g.check("head-1"), w.g.text("head-1"))
			}
			w.stepAfter(t, mergebot.MergeCallWait-time.Second)
			w.requireMerges(t, "in the minute after the refusal", "merge #1 head-1")
			delete(w.g.refuse, 1)
			w.stepAfter(t, time.Second)
			w.requireMerges(t, "a minute after the refusal", "merge #1 head-1", "merge #1 head-1")
			w.landSteps(t, w.g, 1)
			if !landed(t, w.stagingRig) || len(w.all(t)) != 1 {
				t.Fatalf("the landing did not go on after GitHub accepted the merge: %v", w.g.calls)
			}
		})
	}
}

// A member that GitHub refuses twice, a minute apart, leaves alone in GitHub's words. The members
// before and after it merge, and nothing is staged again (dispatch://INFRA-7964/spec#b-r-land).
func TestAMemberThatGitHubRefusesTwiceLeavesAndTheOthersMerge(t *testing.T) {
	for number := 1; number <= 3; number++ {
		t.Run(fmt.Sprintf("#%d of 3", number), func(t *testing.T) {
			t.Parallel()
			w := newWaitingLanding(t, 3)
			w.g.refuse[number] = notMergeable
			w.landSteps(t, w.g, number)
			head := fmt.Sprintf("head-%d", number)
			call, want := fmt.Sprintf("merge #%d %s", number, head), []string{}
			for before := 1; before < number; before++ {
				want = append(want, fmt.Sprintf("merge #%d head-%d", before, before))
			}
			want = append(want, call)
			w.requireMerges(t, "at the first refusal", want...)
			w.requireOpen(t, "after one refusal")
			w.stepAfter(t, mergebot.MergeCallWait)
			want = append(want, call)
			w.requireMerges(t, "at the second refusal", want...)
			w.requireOpen(t, "before GitHub shows again that it did not merge the pull request,")
			w.step(t)
			if number < 3 {
				want = append(want, fmt.Sprintf("merge #%d head-%d", number+1, number+1))
			}
			w.requireMerges(t, "in the step after the second refusal", want...)
			w.requireLeft(t, number, fmt.Sprintf("GitHub refused the merge of #%d: %s", number, notMergeable))
			if w.g.check(head) != "failure" || !strings.Contains(w.g.text(head), notMergeable) {
				t.Fatalf("%s shows %q %q, want failure in GitHub's words", head, w.g.check(head), w.g.text(head))
			}
			if len(logLines(w.logs.String(), "level=WARN", "a member leaves its landing", "number="+fmt.Sprint(number), "not mergeable")) != 1 || w.warnings("") != 0 {
				t.Fatalf("the log does not name the departure once, or says that the landing stands still:\n%s", w.logs.String())
			}
			waits, err := w.s.StagingMemberCooldowns(t.Context(), stagingRepo, w.first(t).Members)
			if err != nil || len(waits) != 1 || !waits[number].Active {
				t.Fatalf("waits = %+v (%v); want one before #%d is tested again at that head, and none of the others", waits, err, number)
			}
		})
	}
}

// A landing whose members all left merged nothing, so its staging does not stand for them: they can be
// tested again at the same heads on the same base. After GitHub's refusals they wait first, since the
// merge window still reads them ready.
func TestALandingThatMergedNothingLetsItsMembersBeTestedAgain(t *testing.T) {
	for _, row := range []struct {
		name          string
		leave, comes  func(*testing.T, *waitingLanding)
		verdict       mergebot.StagingVerdict
		waitsCooldown bool
	}{
		{"GitHub refused it twice", func(t *testing.T, w *waitingLanding) {
			w.g.refuse[1] = notMergeable
			w.step(t)
			w.stepAfter(t, mergebot.MergeCallWait)
			w.step(t)
		}, func(_ *testing.T, w *waitingLanding) { delete(w.g.refuse, 1) }, mergebot.StagingNotReady, true},
		{"it was not ready", func(t *testing.T, w *waitingLanding) {
			w.pull(1).Draft = true
			w.step(t)
		}, func(_ *testing.T, w *waitingLanding) { w.pull(1).Draft = false }, mergebot.StagingNotReady, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWaitingLanding(t, 1)
			row.leave(t, w)
			first := w.first(t)
			if left := departures(t, w.stagingRig, w.staging); len(left) != 1 || first.EndedAt.IsZero() || first.Verdict != row.verdict || landed(t, w.stagingRig) {
				t.Fatalf("left %+v, staging %+v; want #1 out and the staging ended %s\n%s", left, first, row.verdict, w.logs.String())
			}
			row.comes(t, w)
			w.step(t)
			if row.waitsCooldown {
				if n := len(w.all(t)); n != 1 {
					t.Fatalf("%d stagings before the cooldown ended, want 1", n)
				}
				if _, err := w.p.Exec(t.Context(), `update merge_bot_stagings set ended_at=ended_at-interval '31 minutes' where repo=$1`, stagingRepo); err != nil {
					t.Fatal(err)
				}
				w.step(t)
			}
			if again := w.all(t); len(again) != 2 || again[1].BaseSHA != first.BaseSHA || len(again[1].Members) != 1 || again[1].Members[0].Head != "head-1" {
				t.Fatalf("stagings = %+v; want #1 tested again at the same head on the same base\n%s", again, w.logs.String())
			}
		})
	}
}

// A merge call that never reaches GitHub says nothing of the member, so the member stays, also where
// the next group goes without it.
func TestAMemberDoesNotLeaveForACallThatDidNotReachGitHub(t *testing.T) {
	w := newWaitingLanding(t, 2)
	writes := w.b.Writes
	w.b.Writes = unsentMerges{landingGitHub: w.g}
	w.step(t)
	w.nextGroup(t, 2)
	w.stepAfter(t, mergebot.LandingWaitLimit)
	w.requireOpen(t, "after the limit, with no call that reached GitHub,")
	if w.warnings("the merge call of #1 did not reach GitHub") != 1 || len(w.g.merges()) != 0 {
		t.Fatalf("calls=%v, and the log does not say once what the landing waits for:\n%s", w.g.calls, w.logs.String())
	}
	w.b.Writes = writes
	w.now = w.now.Add(mergebot.MergeCallWait)
	w.landSteps(t, w.g, 2)
	if !landed(t, w.stagingRig) || len(w.all(t)) != 1 {
		t.Fatalf("the landing did not go on: calls=%v\n%s", w.g.calls, w.logs.String())
	}
}

type unsentMerges struct{ *landingGitHub }

func (unsentMerges) SquashMerge(context.Context, string, int, string, string, bool) (string, error) {
	return "", &mergebot.MergeNotSent{Reason: "no route to the proxy"}
}

// A stack that GitHub refuses twice leaves whole, and the pull request after it merges.
func TestAStackThatGitHubRefusesTwiceLeavesWithItsLayers(t *testing.T) {
	w := newWaitingLanding(t, 3, 1, 2)
	delete(w.g.stacks, 2)
	w.step(t)
	w.stepAfter(t, mergebot.MergeCallWait)
	w.step(t)
	w.requireMerges(t, "in the step after the second refusal", "merge-async #2 head-2", "merge-async #2 head-2", "merge #3 head-3")
	left := departures(t, w.stagingRig, w.staging)
	if len(left) != 2 || left[1].reason != mergebot.LeftNotReady || !strings.HasPrefix(left[1].test, "GitHub refused the merge of #2: ") || left[2].reason != mergebot.LeftLayerBelow {
		t.Fatalf("left %+v; want #1 in GitHub's words and the layer above it", left)
	}
	if !landed(t, w.stagingRig) || len(w.all(t)) != 1 {
		t.Fatalf("the landing did not end after its last merge: stagings=%d\n%s", len(w.all(t)), w.logs.String())
	}
}

// GitHub's own conflict result decides nothing: git merges the tested head cleanly, so the merge call
// goes out at once. The merge window reads such a pull request not ready and admits it nowhere.
func TestALandingMergesWhereGitHubAloneFindsAConflict(t *testing.T) {
	for name, kind := range map[string]mergewindow.VerdictKind{"held by nothing": mergewindow.Free, "in conflict with the base": mergewindow.ConflictsWithBase} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWaitingLanding(t, 2)
			for number := 1; number <= 2; number++ {
				w.conflictAtGitHub(number, mergewindow.MergeableConflicting, mergewindow.PullRequestVerdict{Number: number, Kind: kind})
			}
			w.step(t)
			w.requireMerges(t, "in the first step", "merge #1 head-1")
			w.landSteps(t, w.g, 2)
			w.requireMerges(t, "right after the first merge", "merge #1 head-1", "merge #2 head-2")
			if left := departures(t, w.stagingRig, w.staging); !landed(t, w.stagingRig) || len(left) != 0 {
				t.Fatalf("left %+v; want both merged\n%s", left, w.logs.String())
			}
		})
	}
}

// GitHub can refuse the call for the conflict that it alone finds. That is a refusal as any other: one
// more call a minute later, and then the member leaves in GitHub's words.
func TestAMemberThatGitHubAloneFindsInConflictLeavesAtTheSecondRefusal(t *testing.T) {
	const call = "merge #1 head-1"
	w := newWaitingLanding(t, 2)
	w.conflictAtGitHub(1, mergewindow.MergeableConflicting, mergewindow.PullRequestVerdict{Number: 1, Kind: mergewindow.Free})
	w.g.refuse[1] = notMergeable
	w.step(t)
	w.requireOpen(t, "after one refusal")
	w.stepAfter(t, mergebot.MergeCallWait-time.Second)
	w.requireMerges(t, "in the minute after the refusal", call)
	w.stepAfter(t, time.Second)
	w.step(t)
	w.requireMerges(t, "in the step after the second refusal", call, call, "merge #2 head-2")
	w.requireLeft(t, 1, "GitHub refused the merge of #1: "+notMergeable)
}

// Just before each merge git merges the tested head into the default branch as it stands. A member
// that git finds in conflict leaves with the files as its reason, and no merge call goes out for it,
// also where GitHub finds no conflict (dispatch://INFRA-7964/spec#b-r-land).
func TestAMemberThatGitFindsInConflictLeavesBeforeItsMergeCall(t *testing.T) {
	for number := 1; number <= 3; number++ {
		t.Run(fmt.Sprintf("#%d of 3", number), func(t *testing.T) {
			t.Parallel()
			w := newWaitingLanding(t, 3)
			w.builder.landConflict = &conflicts.StageConflict{Number: number, Files: []string{"pkg/x.go", "pkg/y.go"}}
			w.landSteps(t, w.g, 4)
			var want []string
			for other := 1; other <= 3; other++ {
				if other != number {
					want = append(want, fmt.Sprintf("merge #%d head-%d", other, other))
				}
			}
			w.requireMerges(t, "after the conflict", want...)
			left := departures(t, w.stagingRig, w.staging)
			if len(left) != 1 || left[number].reason != mergebot.LeftConflict || left[number].test != "pkg/x.go, pkg/y.go" {
				t.Fatalf("left %+v; want #%d alone, with the files in conflict\n%s", left, number, w.logs.String())
			}
			if w.g.check(fmt.Sprintf("head-%d", number)) == "success" || !landed(t, w.stagingRig) || len(w.all(t)) != 1 {
				t.Fatalf("the member in conflict shows a success, or the landing did not end after its last merge: stagings=%d\n%s", len(w.all(t)), w.logs.String())
			}
		})
	}
}

// A layer that git finds in conflict takes the layers above it out, and never the ones below it.
func TestALayerThatGitFindsInConflictLeavesWithTheLayersAboveIt(t *testing.T) {
	for _, row := range []struct {
		number int
		left   map[int]string
		merges []string
	}{
		{1, map[int]string{1: mergebot.LeftConflict, 2: mergebot.LeftLayerBelow}, []string{"merge #3 head-3"}},
		{2, map[int]string{2: mergebot.LeftConflict}, []string{"merge-async #1 head-1", "merge #3 head-3"}},
	} {
		t.Run(fmt.Sprintf("layer #%d of 2", row.number), func(t *testing.T) {
			t.Parallel()
			w := newWaitingLanding(t, 3, 1, 2)
			w.g.stacks[1] = []int{1}
			w.builder.landConflict = &conflicts.StageConflict{Number: row.number, Files: []string{"pkg/x.go"}}
			w.landSteps(t, w.g, 5)
			w.requireMerges(t, "after the conflict", row.merges...)
			got := map[int]string{}
			for number, left := range departures(t, w.stagingRig, w.staging) {
				got[number] = left.reason
			}
			if !maps.Equal(got, row.left) || !landed(t, w.stagingRig) {
				t.Fatalf("left %v, want %v; landed=%t\n%s", got, row.left, landed(t, w.stagingRig), w.logs.String())
			}
		})
	}
}

// A git worker that does not answer says nothing of the member, so the landing sends no merge call,
// waits, and goes on once the worker answers.
func TestALandingWaitsForTheGitWorkerBeforeAMerge(t *testing.T) {
	w := newWaitingLanding(t, 2)
	w.builder.changeFails = 1
	w.step(t)
	w.stepAfter(t, mergebot.LandingWaitLimit)
	w.requireMerges(t, "with no answer of git")
	w.requireOpen(t, "with no answer of git")
	if w.warnings("git has not merged the tested head of #1 into main") != 1 {
		t.Fatalf("the log does not say once what the landing waits for:\n%s", w.logs.String())
	}
	w.builder.changeFails = 0
	w.landSteps(t, w.g, 2)
	w.requireMerges(t, "after the answer", "merge #1 head-1", "merge #2 head-2")
}

type landingWorkerHook struct {
	mergebot.StagingBuilder
	answer func(context.Context, conflicts.StageRequest) (conflicts.StageAnswer, error)
}

func (w landingWorkerHook) Stage(ctx context.Context, req conflicts.StageRequest) (conflicts.StageAnswer, error) {
	if !req.Push {
		return w.answer(ctx, req)
	}
	return w.StagingBuilder.Stage(ctx, req)
}

func TestALandingIgnoresConflictOnAStaleBase(t *testing.T) {
	w := newWaitingLanding(t, 1)
	builder := w.b.Builder
	w.b.Builder = landingWorkerHook{builder, func(ctx context.Context, req conflicts.StageRequest) (conflicts.StageAnswer, error) {
		if req.Base == "base" {
			w.g.pushMain()
			return conflicts.StageAnswer{Conflict: &conflicts.StageConflict{Number: 1, Files: []string{"old-conflict"}}}, nil
		}
		return builder.Stage(ctx, req)
	}}
	w.step(t)
	w.requireOpen(t, "after git found a conflict on the previous main")
	w.requireMerges(t, "before the window judges the new main")
	w.landSteps(t, w.g, 1)
	w.requireMerges(t, "after git checked the new main", "merge #1 head-1")
	if !landed(t, w.stagingRig) || len(w.all(t)) != 1 {
		t.Fatal("the original staging did not finish")
	}
}

func TestALandingChecksGitAgainAfterA405(t *testing.T) {
	w := newWaitingLanding(t, 2)
	w.g.refuse[1] = notMergeable
	w.step(t)
	w.requireMerges(t, "first merge call", "merge #1 head-1")
	delete(w.g.refuse, 1)
	w.builder.landConflict = &conflicts.StageConflict{Number: 1, Files: []string{"changed-conflict"}}
	w.stepAfter(t, time.Minute)
	w.requireMerges(t, "after the fresh Git check", "merge #1 head-1", "merge #2 head-2")
	if left := departures(t, w.stagingRig, w.staging); len(left) != 1 || left[1].reason != mergebot.LeftConflict || left[1].test != "changed-conflict" {
		t.Fatalf("departures = %+v, want the conflict reported on the second attempt", left)
	}
}

func TestALandingWaitsForAValidGitWorkerAnswer(t *testing.T) {
	for name, answer := range map[string]conflicts.StageAnswer{
		"empty tree":         {},
		"unrelated conflict": {Conflict: &conflicts.StageConflict{Number: 99, Files: []string{"another-member"}}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWaitingLanding(t, 1)
			builder := w.b.Builder
			w.b.Builder = landingWorkerHook{builder, func(context.Context, conflicts.StageRequest) (conflicts.StageAnswer, error) {
				return answer, nil
			}}
			w.step(t)
			w.requireMerges(t, "after the malformed response")
			w.requireOpen(t, "after the malformed response")
			if got := w.g.posts(); len(got) != 0 {
				t.Fatalf("posted %v after a malformed Git worker response", got)
			}
			w.b.Builder = builder
			w.step(t)
			w.requireMerges(t, "after a valid response", "merge #1 head-1")
			if !landed(t, w.stagingRig) || len(w.all(t)) != 1 {
				t.Fatal("the original staging did not finish")
			}
		})
	}
}

func TestALandingReadsStackChangedFilesOnceBeforePreflight(t *testing.T) {
	w := newWaitingLanding(t, 2, 1, 2)
	var mu sync.Mutex
	reads := map[int]int{}
	w.b.StagingGitHub = changeHook{landingGitHub: w.g, onChanges: func(number int) error {
		mu.Lock()
		defer mu.Unlock()
		reads[number]++
		return nil
	}}
	builder := w.b.Builder
	w.b.Builder = landingWorkerHook{builder, func(ctx context.Context, req conflicts.StageRequest) (conflicts.StageAnswer, error) {
		if !maps.Equal(reads, map[int]int{1: 1, 2: 1}) {
			t.Errorf("changed-files reads before the worker = %v, want one per layer", reads)
		}
		return builder.Stage(ctx, req)
	}}
	w.step(t)
	w.requireMerges(t, "after the preflight", "merge-async #2 head-2")
}

type landingReadBudget struct {
	context.Context
	spent *atomic.Int64
}

func (c landingReadBudget) Deadline() (time.Time, bool) {
	deadline, ok := c.Context.Deadline()
	return deadline.Add(-time.Duration(c.spent.Load())), ok
}

type ordinaryStackFiles struct {
	*landingGitHub
	spent *atomic.Int64
}

func (r ordinaryStackFiles) Changes(_ context.Context, _ string, number int, _ string) (mergebot.MemberChange, error) {
	r.spent.Add(int64(450 * time.Millisecond))
	return mergebot.MemberChange{Number: number, Files: []string{"pkg/member.go"}}, nil
}

func TestALandingKeepsTimeToSendAThirtyLayerStack(t *testing.T) {
	const depth = 30
	r := newStagingRig(t)
	r.group.Members = nil
	r.group.Size = depth
	var layers []int
	for number := 1; number <= depth; number++ {
		r.group.Members = append(r.group.Members, mergebot.Member{Number: number, Head: fmt.Sprintf("head-%d", number)})
		layers = append(layers, number)
	}
	r.recordGroup(t)
	_, g := startLandingRig(t, r, layers...)
	w := waitingLandingOn(t, r, g)
	var spent atomic.Int64
	g.onPullRead = func(int) { spent.Add(int64(150 * time.Millisecond)) }
	w.b.StagingGitHub = ordinaryStackFiles{g, &spent}
	worker := w.b.Builder
	w.b.Builder = landingWorkerHook{worker, func(ctx context.Context, req conflicts.StageRequest) (conflicts.StageAnswer, error) {
		spent.Add(int64(3 * time.Second))
		return worker.Stage(ctx, req)
	}}
	lease := w.b.WindowLease
	w.b.WindowLease = func(ctx context.Context, pass func(context.Context) error) (bool, error) {
		return lease(ctx, func(ctx context.Context) error {
			ctx, cancel := context.WithTimeout(ctx, time.Minute)
			defer cancel()
			return pass(landingReadBudget{ctx, &spent})
		})
	}
	w.step(t)
	w.requireMerges(t, "after the 30-layer preflight", "merge-async #30 head-30")
}

func TestALandingIgnoresAConflictAfterTheWindowInputChanges(t *testing.T) {
	w := newWaitingLanding(t, 1)
	builder := w.b.Builder
	w.b.Builder = landingWorkerHook{builder, func(ctx context.Context, _ conflicts.StageRequest) (conflicts.StageAnswer, error) {
		if _, err := w.p.Exec(ctx, `update merge_window_passes set completed='new-judgment' where repo=$1`, stagingRepo); err != nil {
			return conflicts.StageAnswer{}, err
		}
		return conflicts.StageAnswer{Conflict: &conflicts.StageConflict{Number: 1, Files: []string{"stale-conflict"}}}, nil
	}}
	w.step(t)
	w.requireOpen(t, "after the window input changed during the Git check")
	w.requireMerges(t, "without a new check against the current judgment")
	w.b.Builder = builder
	w.readiness.Evaluation.InputFingerprint = "new-judgment"
	w.stagingRig.nextGroup(t)
	w.step(t)
	w.requireMerges(t, "after the worker checks the current judgment", "merge #1 head-1")
}

// The journal holds the refusals with their times, so a bot that restarts after one calls again a
// minute after that refusal, and counts the call as the second.
func TestALandingCountsARefusalAcrossARestart(t *testing.T) {
	const call = "merge #1 head-1"
	w := newWaitingLanding(t, 2)
	w.g.refuse[1] = notMergeable
	w.step(t)
	mergebot.RestartForTest(w.b)
	w.stepAfter(t, mergebot.MergeCallWait/2)
	w.stepAfter(t, mergebot.MergeCallWait/3)
	w.requireMerges(t, "in the minute after the refusal", call)
	w.stepAfter(t, mergebot.MergeCallWait/2)
	w.requireMerges(t, "a minute after the refusal", call, call)
	mergebot.RestartForTest(w.b)
	w.step(t)
	w.requireMerges(t, "in the step after the second refusal", call, call, "merge #2 head-2")
	w.requireLeft(t, 1, "GitHub refused the merge of #1: "+notMergeable)
}

// A required check can stand on GitHub's test merge alone, which comes with the conflict result. With
// no result the head cannot show whether it passed, so the landing sends no merge call for it.
func TestALandingWaitsForARequiredCheckThatOnlyTheTestMergeShows(t *testing.T) {
	const check = "merge-ref-check"
	w := newWaitingLanding(t, 2)
	for _, number := range []int{1, 2} {
		o := w.pull(number).GitHubReadiness
		o.Rules.Required = append(slices.Clone(o.Rules.Required), check)
		o.Rules.Checks.CheckApps[check] = []int64{mergewindowtest.RequiredCheckApp}
		o.MergeChecks.Contexts = append(o.MergeChecks.Contexts, mergewindow.GitHubCheckEvidence{Name: check, Run: 9, App: mergewindowtest.RequiredCheckApp, State: "COMPLETED", Conclusion: "SUCCESS"})
	}
	w.noConflictResult(1)
	w.step(t)
	w.nextGroup(t, 2)
	w.stepAfter(t, mergebot.LandingWaitLimit-time.Second)
	w.requireOpen(t, "before the limit")
	w.stepAfter(t, time.Second)
	w.requireMerges(t, "at the limit", "merge #2 head-2")
	w.requireLeft(t, 1, "no merge for 10 minutes: the head of #1 does not show the required check "+check)
}

// GitHub can give the test merge of a pull request while its conflict result is late. The required
// check that this merge shows then counts, and the landing does not wait for the conflict result.
func TestALandingTakesARequiredCheckFromTheTestMergeThatGitHubGave(t *testing.T) {
	const check = "merge-ref-check"
	for _, row := range []struct {
		conclusion string
		merges     []string
	}{
		{"SUCCESS", []string{"merge #1 head-1"}},
		{"FAILURE", []string{"merge #2 head-2"}},
	} {
		t.Run(row.conclusion, func(t *testing.T) {
			t.Parallel()
			w := newWaitingLanding(t, 2)
			for _, number := range []int{1, 2} {
				o := w.pull(number).GitHubReadiness
				o.Rules.Required = append(slices.Clone(o.Rules.Required), check)
				o.Rules.Checks.CheckApps[check] = []int64{mergewindowtest.RequiredCheckApp}
				o.MergeChecks.Contexts = append(o.MergeChecks.Contexts, mergewindow.GitHubCheckEvidence{Name: check, Run: 9, App: mergewindowtest.RequiredCheckApp, State: "COMPLETED", Conclusion: "SUCCESS"})
			}
			shown := *w.pull(1).GitHubReadiness.MergeChecks
			shown.Contexts = slices.Clone(shown.Contexts)
			shown.Contexts[len(shown.Contexts)-1].Conclusion = row.conclusion
			w.noConflictResult(1)
			o := w.pull(1).GitHubReadiness
			o.MergeCommit, o.MergeChecks = "test-merge-1", &shown
			w.step(t)
			w.step(t)
			w.requireMerges(t, "in the second step", row.merges...)
		})
	}
}

// GitHub can name a test merge whose checks the bot has not read yet. They are unread and not absent, so the
// landing sends no merge call until it read them.
func TestALandingWaitsForTheChecksOfATestMergeThatItHasNotRead(t *testing.T) {
	w := newWaitingLanding(t, 2)
	shown := w.pull(1).GitHubReadiness.MergeChecks
	w.noConflictResult(1)
	w.pull(1).GitHubReadiness.MergeCommit = "test-merge-1"
	w.step(t)
	w.stepAfter(t, mergebot.MergeCallWait)
	w.requireMerges(t, "with unread checks of the test merge")
	w.requireOpen(t, "with unread checks of the test merge")
	w.pull(1).GitHubReadiness.MergeChecks = shown
	w.stepAfter(t, mergebot.MergeCallWait)
	w.requireMerges(t, "once the checks are read", "merge #1 head-1")
}

type unreadAfterRefusal struct {
	*landingGitHub
	kept map[int]*landingPull
}

func (u *unreadAfterRefusal) hide(number int, err error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if err != nil {
		u.kept[number] = u.pulls[number]
		delete(u.pulls, number)
	}
}

func (u *unreadAfterRefusal) answer() {
	u.mu.Lock()
	defer u.mu.Unlock()
	maps.Copy(u.pulls, u.kept)
	clear(u.kept)
}

func (u *unreadAfterRefusal) SquashMerge(ctx context.Context, repo string, number int, head, message string, workflows bool) (string, error) {
	commit, err := u.landingGitHub.SquashMerge(ctx, repo, number, head, message, workflows)
	u.hide(number, err)
	return commit, err
}

func (u *unreadAfterRefusal) MergeStack(ctx context.Context, repo string, top int, head, message string, workflows bool) (string, error) {
	request, err := u.landingGitHub.MergeStack(ctx, repo, top, head, message, workflows)
	u.hide(top, err)
	return request, err
}

// GitHub can refuse a merge and then not answer the read of the pull request. The refusal counts all
// the same: the next call goes out a minute after GitHub answers, and the second refusal takes the unit
// out once GitHub answers again.
func TestARefusalCountsWhereGitHubDoesNotAnswerTheReadAfterIt(t *testing.T) {
	for _, row := range []struct {
		name   string
		size   int
		layers []int
		refuse func(*landingGitHub)
		call   string
		left   map[int]string
		others []string
	}{
		{"one pull request", 2, nil, func(g *landingGitHub) { g.refuse[1] = notMergeable }, "merge #1 head-1",
			map[int]string{1: mergebot.LeftNotReady}, []string{"merge #2 head-2"}},
		{"a stack", 3, []int{1, 2}, func(g *landingGitHub) { delete(g.stacks, 2) }, "merge-async #2 head-2",
			map[int]string{1: mergebot.LeftNotReady, 2: mergebot.LeftLayerBelow}, []string{"merge #3 head-3"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWaitingLanding(t, row.size, row.layers...)
			row.refuse(w.g)
			unread := &unreadAfterRefusal{landingGitHub: w.g, kept: map[int]*landingPull{}}
			w.b.Writes = unread
			w.step(t)
			unread.answer()
			w.stepAfter(t, mergebot.MergeCallWait-time.Second)
			w.requireMerges(t, "in the minute after the refusal", row.call)
			w.stepAfter(t, mergebot.MergeCallWait)
			w.step(t)
			w.requireOpen(t, "while GitHub does not answer the read after the second refusal")
			unread.answer()
			w.step(t)
			w.requireMerges(t, "after the second refusal and the answer to the read after it,", append([]string{row.call, row.call}, row.others...)...)
			got := map[int]string{}
			for number, left := range departures(t, w.stagingRig, w.staging) {
				got[number] = left.reason
			}
			if failure := landingFailureOf(t, w.stagingRig, w.staging); !maps.Equal(got, row.left) || failure != "" || !landed(t, w.stagingRig) {
				t.Fatalf("left %v, want %v; failure=%q landed=%t\n%s", got, row.left, failure, landed(t, w.stagingRig), w.logs.String())
			}
		})
	}
}

// Where GitHub refuses a merge once and then never answers for the pull request, its success is taken
// back all the same, since a refused call merged nothing. It leaves after the limit, and the others merge.
func TestAMemberThatGitHubRefusesAndThenNeverAnswersForLeaves(t *testing.T) {
	w := newWaitingLanding(t, 3)
	w.g.refuse[1] = notMergeable
	w.b.Writes = &unreadAfterRefusal{landingGitHub: w.g, kept: map[int]*landingPull{}}
	w.step(t)
	w.step(t)
	w.requireMerges(t, "with no answer after the refusal", "merge #1 head-1")
	if got := w.g.check("head-1"); got != "failure" {
		t.Fatalf("merge-bot on the refused head is %q, want failure; calls=%v", got, w.g.calls)
	}
	w.nextGroup(t, 2, 3)
	w.stepAfter(t, mergebot.LandingWaitLimit)
	w.requireLeft(t, 1, "no merge for 10 minutes: GitHub does not answer the merge bot's read of #1")
}

// GitHub can also stop to answer for a pull request after it refused its merge twice. Its head shows the
// failure at once, and it leaves after the limit, as each other one that GitHub does not answer for.
func TestAMemberThatGitHubRefusesTwiceAndThenNeverAnswersForLeaves(t *testing.T) {
	const call = "merge #1 head-1"
	w := newWaitingLanding(t, 2)
	w.g.refuse[1] = notMergeable
	unread := &unreadAfterRefusal{landingGitHub: w.g, kept: map[int]*landingPull{}}
	w.b.Writes = unread
	w.step(t)
	unread.answer()
	w.stepAfter(t, time.Second)
	w.stepAfter(t, mergebot.MergeCallWait)
	w.requireMerges(t, "at the second refusal", call, call)
	if got := w.g.check("head-1"); got != "failure" {
		t.Fatalf("merge-bot on the refused head is %q, want failure; calls=%v", got, w.g.calls)
	}
	w.nextGroup(t, 2)
	w.step(t)
	w.stepAfter(t, mergebot.LandingWaitLimit-time.Second)
	w.requireOpen(t, "before the limit")
	w.stepAfter(t, time.Second)
	w.requireLeft(t, 1, "no merge for 10 minutes: GitHub does not answer the merge bot's read of #1")
}

// A refused call merged nothing, but GitHub can still merge the pull request for the success that the bot
// posted, until the bot has taken it back. The landing then counts that merge, and nobody leaves.
func TestAMergeThatShowsDuringTheSecondRefusalCounts(t *testing.T) {
	const call = "merge #1 head-1"
	for at := 1; at <= 3; at++ {
		t.Run(fmt.Sprintf("at read %d after the refusal", at), func(t *testing.T) {
			t.Parallel()
			w := newWaitingLanding(t, 2)
			w.g.refuse[1] = notMergeable
			w.step(t)
			reads := 0
			w.g.onPullRead = func(number int) {
				if number != 1 || strings.Count(strings.Join(w.g.calls, "\n"), call) < 2 {
					return
				}
				if reads++; reads == at {
					w.g.record("auto-merge #1")
					w.g.apply(1)
				}
			}
			w.stepAfter(t, mergebot.MergeCallWait)
			w.landSteps(t, w.g, 3)
			w.requireMerges(t, "after the merge that GitHub made", call, call, "merge #2 head-2")
			failure, left := landingFailureOf(t, w.stagingRig, w.staging), departures(t, w.stagingRig, w.staging)
			if failure != "" || len(left) != 0 || !landed(t, w.stagingRig) || !slices.Equal(w.g.applied, []int{1, 2}) {
				t.Fatalf("failure=%q left=%+v merged=%v; want both merged and nobody out\ncalls=%v\n%s", failure, left, w.g.applied, w.g.calls, w.logs.String())
			}
		})
	}
}

// mergedAtRefusal refuses the merge call, then merges the pull request for the success that the bot
// posted (as anyone or auto-merge can), and then does not answer the read of that pull request until
// answer.
type mergedAtRefusal struct {
	*unreadAfterRefusal
}

func (m mergedAtRefusal) SquashMerge(ctx context.Context, repo string, number int, head, message string, workflows bool) (string, error) {
	commit, err := m.landingGitHub.SquashMerge(ctx, repo, number, head, message, workflows)
	if err != nil {
		m.mu.Lock()
		m.record("auto-merge #%d", number)
		m.apply(number)
		m.mu.Unlock()
		m.hide(number, err)
	}
	return commit, err
}

// GitHub can refuse the bot's merge call and then merge the pull request for the success that still
// stands, while the read after the refusal fails. The bot counts that read as not merged and takes its
// success back with a failure, which is wrong for a head that merged. Once GitHub answers again, the
// landing finds the merge and records it, the pull request does not leave, and the others merge.
func TestAMergeThatGitHubMakesAfterARefusalWhoseReadFailsIsFound(t *testing.T) {
	w := newWaitingLanding(t, 2)
	w.g.refuse[1] = notMergeable
	unread := &unreadAfterRefusal{landingGitHub: w.g, kept: map[int]*landingPull{}}
	w.b.Writes = mergedAtRefusal{unread}
	w.step(t)
	w.requireMerges(t, "at the refusal", "merge #1 head-1")
	if got := w.g.check("head-1"); got != "failure" || !slices.Equal(w.g.applied, []int{1}) {
		t.Fatalf("setup: merge-bot on head-1 is %q after the failed read, want failure; merged %v; calls=%v", got, w.g.applied, w.g.calls)
	}
	w.g.mu.Lock()
	commit := unread.kept[1].mergeCommit
	w.g.mu.Unlock()
	unread.answer()
	w.landSteps(t, w.g, 3)
	w.requireMerges(t, "after GitHub answers again", "merge #1 head-1", "merge #2 head-2")
	rows, err := w.s.Merges(t.Context(), stagingRepo, w.staging)
	if err != nil {
		t.Fatal(err)
	}
	found := slices.ContainsFunc(rows, func(a mergebot.MergeAction) bool {
		return a.Action == mergebot.MergeFoundDone && !a.ConfirmedAt.IsZero() && len(a.Layers) == 1 &&
			a.Layers[0].Number == 1 && a.Layers[0].Head == "head-1" && a.Layers[0].Commit == commit
	})
	failure, left := landingFailureOf(t, w.stagingRig, w.staging), departures(t, w.stagingRig, w.staging)
	if !found || failure != "" || len(left) != 0 || !landed(t, w.stagingRig) || !slices.Equal(w.g.applied, []int{1, 2}) {
		t.Fatalf("found #1's merge %s at head-1: %t; failure=%q left=%+v landed=%t merged=%v; want it found, nobody out and both merged\nrows=%+v\ncalls=%v\n%s",
			commit, found, failure, left, landed(t, w.stagingRig), w.g.applied, rows, w.g.calls, w.logs.String())
	}
}

// While GitHub does not say whether a call of unknown outcome merged, no other merge starts and nobody
// leaves. Where it says that it did not merge, the bot calls again after a minute, then after 2, 4 and
// 8 minutes.
func TestALandingWaitsLongerAfterEachMergeCallThatGitHubDoesNotAnswer(t *testing.T) {
	w := newWaitingLanding(t, 2)
	for i, wait := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 8 * time.Minute} {
		w.g.fail[1] = true
		w.step(t)
		rows, err := w.s.Merges(t.Context(), stagingRepo, w.staging)
		if err != nil || len(rows) != i+1 || len(w.g.merges()) != i+1 {
			t.Fatalf("setup: %d rows and %d calls after %d faults: %v\n%s", len(rows), len(w.g.merges()), i+1, err, w.logs.String())
		}
		w.stepAfter(t, wait-time.Second)
		if got := len(w.g.merges()); got != i+1 {
			t.Fatalf("the bot called again less than %s after fault %d:\n%s", wait, i+1, w.logs.String())
		}
		w.now = w.now.Add(time.Second)
	}
	w.landSteps(t, w.g, 3)
	if !landed(t, w.stagingRig) || len(w.g.applied) != 2 || len(departures(t, w.stagingRig, w.staging)) != 0 {
		t.Fatalf("the landing did not go on once GitHub answered: %v\n%s", w.g.calls, w.logs.String())
	}
}

// A call of unknown outcome holds the landing while GitHub does not answer the read of its pull request,
// also past the limit: until it answers, the bot does not know what main holds.
func TestALandingWaitsWhileGitHubDoesNotSayWhetherItMerged(t *testing.T) {
	w := newWaitingLanding(t, 3)
	w.g.fail[1] = true
	unread := &unreadAfterRefusal{landingGitHub: w.g, kept: map[int]*landingPull{}}
	w.b.Writes = unread
	w.step(t)
	w.stepAfter(t, mergebot.LandingWaitLimit)
	w.stepAfter(t, mergebot.LandingWaitLimit)
	w.requireOpen(t, "with a merge of unknown outcome")
	w.requireMerges(t, "with a merge of unknown outcome", "merge #1 head-1")
	if w.warnings("GitHub does not say whether it merged #1") != 2 {
		t.Fatalf("the bot did not warn of the unknown outcome at each limit:\n%s", w.logs.String())
	}
	unread.answer()
	w.landSteps(t, w.g, 4)
	if !landed(t, w.stagingRig) || len(w.g.applied) != 3 {
		t.Fatalf("the landing did not go on once GitHub answered: %v\n%s", w.g.calls, w.logs.String())
	}
}

type slowWorker struct {
	mergebot.StagingBuilder
	hangs  bool
	limits []time.Duration
}

func (s *slowWorker) Stage(ctx context.Context, req conflicts.StageRequest) (conflicts.StageAnswer, error) {
	if req.Push {
		return s.StagingBuilder.Stage(ctx, req)
	}
	limit := time.Duration(-1)
	if at, bound := ctx.Deadline(); bound {
		limit = time.Until(at)
	}
	s.limits = append(s.limits, limit)
	if s.hangs {
		<-ctx.Done()
		return conflicts.StageAnswer{}, ctx.Err()
	}
	return s.StagingBuilder.Stage(ctx, req)
}

// A git worker that hangs uses up the lease of each pass. The bot still says what the landing waits
// for, though every pass ends with its lease.
func TestALandingSaysThatItWaitsWhereEachPassEndsWithItsLease(t *testing.T) {
	w := newWaitingLanding(t, 2)
	w.b.Builder = &slowWorker{StagingBuilder: w.b.Builder, hangs: true}
	lease := w.b.WindowLease
	w.b.WindowLease = func(ctx context.Context, pass func(context.Context) error) (bool, error) {
		return lease(ctx, func(ctx context.Context) error {
			ctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
			defer cancel()
			return pass(ctx)
		})
	}
	w.step(t)
	w.stepAfter(t, mergebot.LandingWaitLimit)
	w.requireMerges(t, "with no answer of git")
	w.requireOpen(t, "with no answer of git")
	if wait := w.first(t).LandingWait; w.warnings("") != 1 || wait == nil {
		t.Fatalf("%d warnings and the wait %+v, want one of each:\n%s", w.warnings(""), wait, w.logs.String())
	}
}

func TestALandingBoundsEachMergeOfTheGitWorker(t *testing.T) {
	w := newWaitingLanding(t, 2)
	worker := &slowWorker{StagingBuilder: w.b.Builder}
	w.b.Builder = worker
	w.landSteps(t, w.g, 2)
	if !landed(t, w.stagingRig) || len(worker.limits) < 2 {
		t.Fatalf("setup: landed=%t with %d merges of git\n%s", landed(t, w.stagingRig), len(worker.limits), w.logs.String())
	}
	for _, limit := range worker.limits {
		if limit < 0 || limit > mergebot.GitMergeLimit {
			t.Fatalf("the limits of git's merges are %v, want at most %s each", worker.limits, mergebot.GitMergeLimit)
		}
	}
}
