package mergewindow_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

const informationWords = "information only"

// TestMergeWindowDecidesEveryPullRequest holds the cases of c-verdict that R12 names. The window
// decides for each open pull request, ready or not, draft or not, whether it is held. It holds one
// only for a conflict with a ready pull request of higher rank, or with a member of a group in
// test or merging at any rank. A draft holds nobody, from the event that makes it a draft. Any
// other conflict with a pull request of higher rank is shown as information, and holds nothing.
// Each case runs the window as it runs today: one decision pass after the event, with no clock
// moved.
func TestMergeWindowDecidesEveryPullRequest(t *testing.T) {
	t.Parallel()

	t.Run("draft_held", func(t *testing.T) {
		t.Parallel()
		r := newVerdictRig(t)
		r.issue("ACME-1", "ACME", 1, "A")
		r.issue("ACME-2", "ACME", 2, "M")
		r.open(1, "ACME-1", true, "s.txt")
		draft := r.open(2, "ACME-2", true, "s.txt")
		r.h.Draft(2, true)
		r.pass(true)
		requireHeldCheck(t, r, "the pass after #2 became a draft", 2, draft, 1, "s.txt")
		if head, verdict, holders := decisionOf(t, r, 2); head != draft || verdict != "held" || holders != "1" {
			t.Fatalf("the window recorded the decision %s at %s held by %q for draft #2; want held at %s by 1", verdict, head, holders, draft)
		}
	})

	t.Run("draft_holds_nobody", func(t *testing.T) {
		t.Parallel()
		t.Run("of_higher_rank_and_otherwise_ready", func(t *testing.T) {
			t.Parallel()
			r := newVerdictRig(t)
			r.issue("ACME-1", "ACME", 1, "A")
			r.issue("ACME-2", "ACME", 2, "M")
			draft := r.open(1, "ACME-1", true, "s.txt")
			lower := r.open(2, "ACME-2", true, "s.txt")
			r.h.Draft(1, true)
			r.pass(true)
			requireFreeCheck(t, r, "the pass after #1 became a draft", 1, draft)
			requireInformation(t, r, "the pass after #1 became a draft", 2, lower, 1, "s.txt")
		})
		t.Run("member_of_a_group_in_test", func(t *testing.T) {
			t.Parallel()
			r := newVerdictRig(t)
			r.issue("ACME-1", "ACME", 2, "M")
			r.issue("ACME-2", "ACME", 1, "A")
			member := r.open(1, "ACME-1", true, "s.txt")
			higher := r.open(2, "ACME-2", true, "s.txt")
			r.startStaging(t, mergebot.Member{Number: 1, Head: member})
			r.h.Draft(1, true)
			r.pass(true)
			requireFreeCheck(t, r, "the pass after the member #1 became a draft", 2, higher)
		})
	})

	t.Run("becomes_draft_frees_at_once", func(t *testing.T) {
		t.Parallel()
		t.Run("ready_of_higher_rank", func(t *testing.T) {
			t.Parallel()
			r := newVerdictRig(t)
			r.issue("ACME-1", "ACME", 1, "A")
			r.issue("ACME-2", "ACME", 2, "M")
			draft := r.open(1, "ACME-1", true, "s.txt")
			lower := r.open(2, "ACME-2", true, "s.txt")
			r.pass(true)
			requireHeldCheck(t, r, "before #1 becomes a draft", 2, lower, 1, "s.txt")
			r.h.Draft(1, true)
			r.pass(false)
			requireFreeCheck(t, r, "the first decision after the event that made #1 a draft", 1, draft)
			requireInformation(t, r, "the first decision after the event that made #1 a draft", 2, lower, 1, "s.txt")
		})
		t.Run("member_of_a_group_in_test", func(t *testing.T) {
			t.Parallel()
			r := newVerdictRig(t)
			r.issue("ACME-1", "ACME", 2, "M")
			r.issue("ACME-2", "ACME", 1, "A")
			member := r.open(1, "ACME-1", true, "s.txt")
			higher := r.open(2, "ACME-2", true, "s.txt")
			r.startStaging(t, mergebot.Member{Number: 1, Head: member})
			r.pass(true)
			requireHeldCheck(t, r, "before the member #1 becomes a draft", 2, higher, 1, "s.txt")
			r.h.Draft(1, true)
			r.pass(false)
			requireFreeCheck(t, r, "the first decision after the event that made the member #1 a draft", 2, higher)
		})
	})

	t.Run("not_ready_higher_named_as_information", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name     string
			approved bool
			notReady func(r *verdictRig, head string)
		}{
			{name: "no_approving_review"},
			{name: "required_check_failed", approved: true, notReady: func(r *verdictRig, head string) { r.h.Settle(1, head, "ci-ok") }},
			{name: "issue_check_failed", approved: true, notReady: func(r *verdictRig, _ string) { r.results.fail("ACME-1") }},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				r := newVerdictRig(t)
				r.issue("ACME-1", "ACME", 1, "A")
				r.issue("ACME-2", "ACME", 2, "M")
				higher := r.open(1, "ACME-1", row.approved, "s.txt")
				lower := r.open(2, "ACME-2", true, "s.txt")
				if row.notReady != nil {
					row.notReady(r, higher)
				}
				r.pass(true)
				requireInformation(t, r, "the pass", 2, lower, 1, "s.txt")
			})
		}
	})

	t.Run("running_ci_higher_named_as_information", func(t *testing.T) {
		t.Parallel()
		for _, ci := range []struct {
			name string
			run  holderRun
		}{
			{"queued", queuedRun("ci-ok", holderActions)},
			{"running", runningRun("ci-ok", holderActions)},
		} {
			t.Run(ci.name, func(t *testing.T) {
				t.Parallel()
				first := holderRead{runs: []holderRun{completedRun("pr-title", "success", holderActions), ci.run}}
				r := newHolderRig(t, holderOptions{first: &first})
				r.h.Evaluator.RunningHolderLimits = nil
				r.read(2, r.b, holderRead{runs: []holderRun{completedRun("pr-title", "success", holderActions), completedRun("ci-ok", "success", holderActions)}})
				r.pass(false)
				if take := r.wouldTake(); take.Take || !take.Running || take.Unread != "" {
					t.Fatalf("the merge bot answers %+v for #1; want #1 ready at its head but for its required CI, which is %s", take, ci.name)
				}
				requireInformation(t, r.verdictRig, "#1's required CI "+ci.name, 2, r.b, 1, "s.txt")
			})
		}
	})

	t.Run("lower_ready_holds_nothing", func(t *testing.T) {
		t.Parallel()
		r := newVerdictRig(t)
		r.issue("ACME-1", "ACME", 2, "M")
		r.issue("ACME-2", "ACME", 1, "A")
		lower := r.open(1, "ACME-1", true, "s.txt")
		higher := r.open(2, "ACME-2", true, "s.txt")
		r.pass(true)
		requireFreeCheck(t, r, "the pass", 2, higher)
		requireHeldCheck(t, r, "the pass", 1, lower, 2, "s.txt")

		t.Run("moved_to_top_is_no_longer_held_by_a_ready_pull_request", func(t *testing.T) {
			move := moveToTop(t, r, "ACME-1")
			r.pass(false)
			requireFreeCheck(t, r, "the first decision after ACME-1 moved to position 0", 1, lower)
			requireHeldCheck(t, r, "the first decision after ACME-1 moved to position 0", 2, higher, 1, "s.txt")
			requireJournalled(t, r, "rank", fmt.Sprint(move), 1)
		})
	})

	t.Run("group_member_holds_at_any_rank", func(t *testing.T) {
		t.Parallel()
		for _, ci := range []struct {
			name string
			set  func(c *mergewindowtest.CIRecords, head string, names ...string)
		}{
			{"queued", (*mergewindowtest.CIRecords).Queued},
			{"running", (*mergewindowtest.CIRecords).Running},
		} {
			t.Run(ci.name, func(t *testing.T) {
				t.Parallel()
				r := newVerdictRig(t)
				r.issue("ACME-1", "ACME", 2, "M")
				r.issue("ACME-2", "ACME", 1, "A")
				member := r.open(1, "ACME-1", true, "s.txt")
				higher := r.open(2, "ACME-2", true, "s.txt")
				r.startStaging(t, mergebot.Member{Number: 1, Head: member})
				ci.set(r.h.CI, member, "ci-ok")
				r.h.SettleAsRecorded(1, member)
				r.pass(true)
				_, s := r.last(t)
				k := slices.IndexFunc(s.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 1 })
				if k < 0 {
					t.Fatal("the member #1 is not in the pass's snapshot")
				}
				p := s.PullRequests[k]
				if ready := mergewindow.WindowReadiness(p, mergewindow.BaseHeads(s)[p.BaseRef], s.Producer, s.Admission); ready.Ready || ready.Unread != "" {
					t.Fatalf("the window reads the member #1 as %+v; want it not ready, its required ci-ok %s", ready, ci.name)
				}
				requireHeldCheck(t, r, "the member #1's required ci-ok "+ci.name, 2, higher, 1, "s.txt")
			})
		}
	})
}

func requireFreeCheck(t *testing.T, r *verdictRig, step string, n int, head string) {
	t.Helper()
	r.requireFree(t, step, n)
	if run, ok := r.h.GitHub.LatestCheckRun(head); !ok || run.Name != checknames.MergeWindowCheck || run.Conclusion != "success" {
		t.Fatalf("%s: the check run at #%d's head %s is %+v (posted %t); want a %s success", step, n, head, run, ok, checknames.MergeWindowCheck)
	}
}

func requireHeldCheck(t *testing.T, r *verdictRig, step string, n int, head string, holder int, files ...string) {
	t.Helper()
	r.requireHeld(t, step, n, holder)
	run, ok := r.h.GitHub.LatestCheckRun(head)
	if title := fmt.Sprintf("Held by #%d", holder); !ok || run.Name != checknames.MergeWindowCheck || run.Conclusion != "failure" || run.Title != title {
		t.Fatalf("%s: the check run at #%d's head %s is %+v (posted %t); want a %s failure titled %s", step, n, head, run, ok, checknames.MergeWindowCheck, title)
	}
	for _, want := range namedIn(holder, files) {
		if !strings.Contains(run.Summary, want) {
			t.Fatalf("%s: the held check of #%d does not name %s:\n%s", step, n, want, run.Summary)
		}
	}
}

func requireInformation(t *testing.T, r *verdictRig, step string, n int, head string, other int, files ...string) {
	t.Helper()
	requireFreeCheck(t, r, step, n, head)
	v, _ := r.verdict(t, n)
	if !slices.ContainsFunc(v.Information, func(c mergewindow.InformationConflict) bool {
		return c.Number == other && !slices.ContainsFunc(files, func(f string) bool { return !slices.Contains(c.Files, f) })
	}) {
		t.Fatalf("%s: #%d's verdict gives the information conflicts %+v; want #%d in %v", step, n, v.Information, other, files)
	}
	run, _ := r.h.GitHub.LatestCheckRun(head)
	for _, want := range append(namedIn(other, files), informationWords) {
		if !strings.Contains(run.Summary, want) {
			t.Fatalf("%s: the check of #%d does not say %q:\n%s", step, n, want, run.Summary)
		}
	}
}

func namedIn(holder int, files []string) []string {
	named := []string{fmt.Sprintf("#%d (", holder)}
	for _, f := range files {
		named = append(named, "`"+f+"`")
	}
	return named
}

// TestAHeldLineNamesItsHolderThenAtMostFiveConflictsAsInformation: #8 is held by #7, the one
// ready pull request of higher rank, and its change conflicts also with #1 to #6, of higher rank
// and not ready. Its verdict gives all six as information, and neither holds it. Its failed check
// names the holder first, then #1 to #5 as information only, and counts #6 as 1 more conflict, so
// many such conflicts cannot push the lines of its head out of the summary.
func TestAHeldLineNamesItsHolderThenAtMostFiveConflictsAsInformation(t *testing.T) {
	t.Parallel()
	r := newVerdictRig(t)
	for n := 1; n <= 7; n++ {
		key := fmt.Sprintf("ACME-%d", n)
		r.issue(key, "ACME", 1, string(rune('A'+n-1)))
		r.open(n, key, n == 7, "s.txt")
	}
	r.issue("ACME-8", "ACME", 1, "M")
	held := r.open(8, "ACME-8", true, "s.txt")
	r.pass(true)
	requireHeldCheck(t, r, "the pass", 8, held, 7, "s.txt")
	v, _ := r.verdict(t, 8)
	var numbers []int
	for _, c := range v.Information {
		numbers = append(numbers, c.Number)
	}
	if !slices.Equal(numbers, []int{1, 2, 3, 4, 5, 6}) {
		t.Fatalf("#8's verdict gives the information conflicts %+v; want #1 to #6", v.Information)
	}
	run, _ := r.h.GitHub.LatestCheckRun(held)
	for _, text := range []string{run.Summary} {
		holder, information := strings.Index(text, "#7 merges first"), strings.Index(text, informationWords)
		if holder < 0 || information < holder {
			t.Fatalf("the line of #8 names its holder at %d and information at %d; want the holder first:\n%s", holder, information, text)
		}
		for n := 1; n <= 5; n++ {
			if !strings.Contains(text, fmt.Sprintf("#%d does not hold #8", n)) {
				t.Fatalf("the line of #8 does not name #%d as information only:\n%s", n, text)
			}
		}
		if strings.Contains(text, "#6 (") || !strings.Contains(text, "its run would add 1 more conflict to a pull request of higher rank that does not hold #8") {
			t.Fatalf("the line of #8 names #6, or does not count it as 1 more conflict:\n%s", text)
		}
	}
}

// TestInformationWithNoAnswerIsAskedAgainAtAStoredTime: #1 ranks above #2, is not ready, and
// conflicts with it, which #2's check shows as information only. The worker refuses the first
// request about #1, so the first pass cannot show it. That pass stores the time of its next pass,
// within a minute. At that time, with no other change, the next pass asks again, and #2's check
// names #1 as information only.
func TestInformationWithNoAnswerIsAskedAgainAtAStoredTime(t *testing.T) {
	t.Parallel()
	r := newVerdictRig(t)
	r.issue("ACME-1", "ACME", 1, "A")
	r.issue("ACME-2", "ACME", 1, "M")
	higher := r.open(1, "ACME-1", false, "s.txt")
	lower := r.open(2, "ACME-2", true, "s.txt")
	var refusing atomic.Bool
	refusing.Store(true)
	inner := conflicts.NewHandler(t.TempDir(), r.h.Origin.URL(), 4)
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var asked conflicts.Request
		if json.Unmarshal(body, &asked) == nil && refusing.Load() &&
			slices.ContainsFunc(asked.Questions, func(q conflicts.Question) bool { return q.Protected == higher }) {
			http.Error(w, "the test's worker refuses the questions about #1", http.StatusServiceUnavailable)
			return
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
		inner.ServeHTTP(w, req)
	}))
	t.Cleanup(worker.Close)
	r.h.Evaluator.Worker = conflicts.NewClient(worker.URL, worker.Client())
	r.h.Reconcile()
	due := r.h.Pass()
	requireFreeCheck(t, r, "the pass whose information request was refused", 2, lower)
	if v, _ := r.verdict(t, 2); len(v.Information) > 0 {
		t.Fatalf("the refused pass gives #2 the information conflicts %+v; want none, since the worker refused", v.Information)
	}
	if now := r.h.Clock.Now(); !due.After(now) || due.After(now.Add(time.Minute)) {
		t.Fatalf("the pass whose information request was refused at %v asks for its next pass at %v; want a stored time within a minute", now, due)
	}
	refusing.Store(false)
	r.h.Clock.Set(due)
	r.h.Pass()
	requireInformation(t, r, "the pass at the stored time", 2, lower, 1, "s.txt")
}
