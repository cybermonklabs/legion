package mergewindow

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// Each row catches a change in what may protect another pull request: stale approvals, each
// required check's own result at the head (failed, still running, with no passing run, or
// passed), missing reads, GitHub's conflict answer, and the queue exception are independent
// inputs. The repository requires the window's own check run too, which never counts, and a check
// it does not require holds nothing, failed or running. A ready row's basis names the head where
// an approval at the head stands, whatever its place among the approvals, else the commit of its
// first standing approval, and an approval of an earlier head that the head carries says it
// carries across merges of the base, which BaseRef names, or "the base" where it names none.
func TestReadyPullRequest(t *testing.T) {
	t.Parallel()
	const head, older = "abcdef0123456789", "fedcba9876543210"
	required := []string{"ci-ok", CheckRunName, BotCheckRunName, "pr-title", "CodeQL"}
	// passedBut is every required check but the window's own and name, passed at the head.
	passedBut := func(name string) []string {
		return slices.DeleteFunc([]string{"CodeQL", "ci-ok", "pr-title"}, func(n string) bool { return n == name })
	}
	approved := PullRequest{Number: 7, Head: head, FactsHead: head, BaseRef: "main", ChecksHead: head, PassedChecks: passedBut(""),
		Approvals: []Approval{{Reviewer: "alice", Commit: head, Proof: Readiness{Ready: true}}}}
	rows := []struct {
		name   string
		change func(*PullRequest)
		ready  bool
		unread string
	}{
		{"approved at head", func(*PullRequest) {}, true, ""},
		{"old approval", func(p *PullRequest) { p.Approvals[0].Commit = "old"; p.Approvals[0].Proof = Readiness{} }, false, ""},
		{"required failed", func(p *PullRequest) { p.PassedChecks, p.FailedChecks = passedBut("ci-ok"), []string{"ci-ok"} }, false, ""},
		{"old checks", func(p *PullRequest) { p.ChecksHead = "old" }, false, "the checks of #7 at abcdef0"},
		{"code scanning failed", func(p *PullRequest) { p.PassedChecks, p.FailedChecks = passedBut("CodeQL"), []string{"CodeQL"} }, false, ""},
		{"window does not hold readiness", func(p *PullRequest) { p.FailedChecks = []string{"merge-window"} }, true, ""},
		// The merge bot's check passes on
		// a head only after that head's group passed, so no readiness read before a group counts
		// it. A failed merge-bot at the head leaves the pull request ready, as a failed
		// merge-window does.
		{"the merge bot's check does not hold readiness", func(p *PullRequest) { p.FailedChecks = []string{BotCheckRunName} }, true, ""},
		{"optional failed", func(p *PullRequest) { p.FailedChecks = []string{"Large PR label"} }, true, ""},
		{"required running", func(p *PullRequest) { p.PassedChecks, p.RunningChecks = passedBut("ci-ok"), []string{"ci-ok"} }, false, ""},
		{"required has no run", func(p *PullRequest) { p.PassedChecks = passedBut("ci-ok") }, false, ""},
		{"optional running", func(p *PullRequest) { p.RunningChecks = []string{"Large PR label"} }, true, ""},
		{"queued without approval", func(p *PullRequest) { p.Queued = true; p.Approvals = nil; p.Unread = []string{"reviews", "checks"} }, true, ""},
		{"queued, no required check passed", func(p *PullRequest) {
			p.Queued = true
			p.PassedChecks, p.RunningChecks, p.FailedChecks = nil, []string{"ci-ok"}, []string{"CodeQL"}
		}, true, ""},
		{"forward merge carries", func(p *PullRequest) { p.Approvals[0].Commit = older }, true, ""},
		{"forward merge carries, base not named", func(p *PullRequest) { p.Approvals[0].Commit, p.BaseRef = older, "" }, true, ""},
		{"carried approval with running required check", func(p *PullRequest) {
			p.Approvals[0].Commit = older
			p.PassedChecks, p.RunningChecks = passedBut("ci-ok"), []string{"ci-ok"}
		}, false, ""},
		{"carried approval with missing required check", func(p *PullRequest) {
			p.Approvals[0].Commit = older
			p.PassedChecks = passedBut("ci-ok")
		}, false, ""},
		{"carried approval with old checks", func(p *PullRequest) {
			p.Approvals[0].Commit, p.ChecksHead = older, older
		}, false, "the checks of #7 at abcdef0"},
		{"changes requested replaces approval", func(p *PullRequest) { p.Approvals = nil }, false, ""},
		{"reviews unread", func(p *PullRequest) { p.Unread = []string{"reviews"} }, false, "the reviews of #7"},
		{"no checks fact", func(p *PullRequest) { p.ChecksHead = "" }, false, "the checks of #7 at abcdef0"},
		{"checks unread", func(p *PullRequest) { p.Unread = []string{"checks"} }, false, "the checks of #7 at abcdef0"},
		{"facts at old head", func(p *PullRequest) { p.FactsHead = "old" }, false, "the state of #7 at abcdef0"},
		{"state unread", func(p *PullRequest) { p.Unread = []string{"state"} }, false, "the state of #7 at abcdef0"},
		{"draft", func(p *PullRequest) { p.Draft = true }, false, ""},
		{"queued, its queue place unread, approved", func(p *PullRequest) { p.Queued = true; p.Unread = []string{"queue"} }, true, ""},
		{"queued, its queue place unread, not approved", func(p *PullRequest) { p.Queued = true; p.Approvals = nil; p.Unread = []string{"queue"} }, false, "the queue of #7"},
		{"not queued, its queue place unread, not approved", func(p *PullRequest) { p.Approvals = nil; p.Unread = []string{"queue"} }, false, "the queue of #7"},
		{"queued, draft, its queue place unread", func(p *PullRequest) { p.Queued = true; p.Draft = true; p.Unread = []string{"queue"} }, false, "the queue of #7"},
		{"queued, queue head differs from head, not approved", func(p *PullRequest) { p.Queued = true; p.Approvals = nil; p.QueueHead = "old" }, false, "the queue of #7"},
		{"a refused proof beside a carried approval", func(p *PullRequest) {
			p.Approvals[0].Proof = Readiness{}
			p.Approvals = append(p.Approvals, Approval{Reviewer: "bob", Commit: older, Proof: Readiness{Ready: true}})
		}, true, ""},
		{"carried approval listed before a head approval", func(p *PullRequest) {
			p.Approvals = append([]Approval{{Reviewer: "bob", Commit: older, Proof: Readiness{Ready: true}}}, p.Approvals...)
		}, true, ""},
		{"unread head proof with carried approval", func(p *PullRequest) {
			p.Approvals[0].Proof = Readiness{Unread: "the approval carry of #7"}
			p.Approvals = append(p.Approvals, Approval{Reviewer: "bob", Commit: "old", Proof: Readiness{Ready: true}})
		}, true, ""},
		// GitHub's CONFLICTING answer at the head and base (Mergeable) makes an unqueued pull
		// request not ready, after the head's state and before its reviews; a MERGEABLE answer at
		// the same head clears it. A queue place that was read keeps the queued basis, and one that
		// was not read is unread whatever GitHub answers.
		{"conflicting, not queued", func(p *PullRequest) { p.Mergeable = MergeableConflicting }, false, ""},
		{"conflicting, reviews unread", func(p *PullRequest) {
			p.Mergeable, p.Unread = MergeableConflicting, []string{"reviews"}
		}, false, ""},
		{"conflicting, facts at old head", func(p *PullRequest) {
			p.Mergeable, p.FactsHead = MergeableConflicting, "old"
		}, false, "the state of #7 at abcdef0"},
		{"queued, conflicting", func(p *PullRequest) { p.Queued = true; p.Mergeable = MergeableConflicting }, true, ""},
		{"mergeable", func(p *PullRequest) { p.Mergeable = MergeableYes }, true, ""},
		{"queued, its queue place unread, conflicting", func(p *PullRequest) {
			p.Queued = true
			p.Mergeable = MergeableConflicting
			p.Unread = []string{"queue"}
		}, false, "the queue of #7"},
	}
	// The refusal names the required check and how it stands at the head.
	reasons := map[string]string{
		"required failed":      "the required check ci-ok failed at abcdef0",
		"code scanning failed": "the required check CodeQL failed at abcdef0",
		"required running":     "the required check ci-ok is still running at abcdef0",
		"required has no run":  "the required check ci-ok has no passing run at abcdef0",

		// A carried approval still needs every required check to pass at the new head.
		"carried approval with running required check": "the required check ci-ok is still running at abcdef0",
		"carried approval with missing required check": "the required check ci-ok has no passing run at abcdef0",
	}
	// The exact basis of an approval at the head, of an earlier approval the head carries, with
	// its base named and not, and of a head approval listed after a carried one.
	bases := map[string]string{
		"approved at head":                               "approved at abcdef0",
		"forward merge carries":                          "approved at fedcba9, carried across merges of main",
		"forward merge carries, base not named":          "approved at fedcba9, carried across merges of the base",
		"a refused proof beside a carried approval":      "approved at fedcba9, carried across merges of main",
		"carried approval listed before a head approval": "approved at abcdef0",
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			p := approved
			p.Approvals = append([]Approval(nil), approved.Approvals...)
			row.change(&p)
			got := Ready(p, required, ApprovalCheck{})
			if got.Ready != row.ready || got.Unread != row.unread {
				t.Fatalf("Ready = %+v, want ready=%v unread=%q", got, row.ready, row.unread)
			}
			if want, named := reasons[row.name]; named && got.Reason != want {
				t.Fatalf("Ready = %+v, want the refusal %q", got, want)
			}
			if want, named := bases[row.name]; named && got.Basis != want {
				t.Fatalf("Ready = %+v, want the basis %q", got, want)
			}
			if got.Ready && got.Basis == "" {
				t.Fatal("ready without a basis")
			}
			if !got.Ready && got.Basis != "" || got.Ready && got.Reason != "" {
				t.Fatalf("Ready = %+v: a refusal has a basis or a ready approval has a refusal", got)
			}
			if got.Reason != "" && basisText(got) != "not ready: "+got.Reason {
				t.Fatalf("basisText = %q, want the refusal reason", basisText(got))
			}
			if p.Mergeable == MergeableConflicting && !got.Ready && got.Unread == "" && !strings.Contains(got.Reason, "conflicts with main") {
				t.Fatalf("Ready = %+v: the refusal does not name GitHub's conflict with main", got)
			}
			// A queue place that was not read is never the "queued" basis: a queued pull request
			// whose queue fact is unread is ready by its approval or not at all.
			if p.Queued && QueuePlaceUnread(p) && got.Basis == "queued" {
				t.Fatalf("Ready = %+v: ready on the queued basis with its queue place unread", got)
			}
			// Each refusal on a fact not read names that fact by the name its words give, and
			// each refusal on a required check that did not pass names that check, so a reader
			// that records a code reads no words.
			facts := map[string]string{"the state of": UnreadState, "the reviews of": UnreadReviews,
				"the approval carry of": UnreadCarry, "the checks of": UnreadChecks, "the queue of": UnreadQueue}
			want := ""
			for words, fact := range facts {
				if strings.HasPrefix(got.Unread, words) {
					want = fact
				}
			}
			if got.Fact != want || got.Unread != "" && want == "" {
				t.Fatalf("Ready = %+v: names the fact %q, want %q for its words", got, got.Fact, want)
			}
			failed := map[string]string{
				"required failed":                              "ci-ok",
				"code scanning failed":                         "CodeQL",
				"required running":                             "ci-ok",
				"required has no run":                          "ci-ok",
				"carried approval with running required check": "ci-ok",
				"carried approval with missing required check": "ci-ok",
			}[row.name]
			if got.Failed != failed {
				t.Fatalf("Ready = %+v: names the failed check %q, want %q", got, got.Failed, failed)
			}
		})
	}

	// A ranked pair whose changes conflict, every conflict question answered a conflict: #1 (P1)
	// ranks above #2 (P2) and holds it while #1 is ready. GitHub's CONFLICTING answer at #1's head
	// and base makes #1 not ready, so it holds nothing and #2 is free; the answer cleared, #1 holds
	// #2 again. A queued pull request lands whatever GitHub answers of its merge, so a queued #1
	// flagged conflicting still holds #2, and so does a queued #2 flagged conflicting hold #1,
	// which ranks above it: a queue entry holds at any rank.
	t.Run("a ranked conflicting pair", func(t *testing.T) {
		t.Parallel()
		pull := func(n, priority int, change ...func(*PullRequest)) PullRequest {
			h := fmt.Sprintf("h%d", n)
			p := PullRequest{Number: n, Head: h, FactsHead: h, HeadRef: fmt.Sprintf("b%d", n), BaseRef: "main", ChecksHead: h, PassedChecks: []string{"ci-ok"},
				Approvals: []Approval{{Reviewer: "alice", Commit: h, Proof: Readiness{Ready: true}}},
				Rank:      DeliveryRank{Known: true, HasIssue: true, IssueKey: fmt.Sprintf("ACME-%d", n), Project: "ACME", Priority: &priority, BoardRank: "A"}}
			for _, c := range change {
				c(&p)
			}
			return p
		}
		conflicting := func(p *PullRequest) { p.Mergeable = MergeableConflicting }
		queued := func(p *PullRequest) { p.Queued, p.QueueHead = true, p.Head }
		verdicts := func(prs ...PullRequest) map[string]string {
			s := Snapshot{Repo: "acme/widgets", DefaultBranch: "main", BaseSHA: "base", RequiredChecks: []string{"ci-ok"}, PullRequests: prs}
			answers := Answers{}
			for _, q := range Needed(s) {
				answers[ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] = conflicts.Answer{
					Question: q, Verdict: conflicts.VerdictConflict, Files: []string{"s.txt"}, Method: conflicts.MethodVersion}
			}
			got := map[string]string{}
			for _, v := range Evaluate(s, answers).Heads {
				got[v.Head] = v.Conclusion + " " + v.Title
			}
			return got
		}
		free := func(n int) string {
			return fmt.Sprintf("success No ready pull request of higher delivery rank conflicts with #%d", n)
		}
		for _, step := range []struct {
			name string
			prs  []PullRequest
			want map[string]string
		}{
			{"before the conflict", []PullRequest{pull(1, 1), pull(2, 2)},
				map[string]string{"h1": free(1), "h2": "failure Held by #1"}},
			{"#1 flagged conflicting", []PullRequest{pull(1, 1, conflicting), pull(2, 2)},
				map[string]string{"h1": free(1), "h2": free(2)}},
			{"#1's flag cleared", []PullRequest{pull(1, 1), pull(2, 2)},
				map[string]string{"h1": free(1), "h2": "failure Held by #1"}},
			{"#1 queued and flagged conflicting", []PullRequest{pull(1, 1, queued, conflicting), pull(2, 2)},
				map[string]string{"h1": "success In the merge queue: #1 lands", "h2": "failure Held by #1"}},
			{"#2 queued and flagged conflicting below #1", []PullRequest{pull(1, 1), pull(2, 2, queued, conflicting)},
				map[string]string{"h1": "failure Held by #2", "h2": "success In the merge queue: #2 lands"}},
		} {
			if got := verdicts(step.prs...); !maps.Equal(got, step.want) {
				t.Errorf("%s: the window judges %v, want %v", step.name, got, step.want)
			}
		}
	})
}

// A pull request ready on its approval is ready since the earliest standing approval that makes
// it ready was given: one whose proof the evaluator made ready (Approval.Proof), at its head or
// carried across base merges. A proof that is not ready gives no time, and the queued basis, or
// an approval whose time no record holds, gives no time either.
func TestReadySinceIsWhenTheApprovalThatMakesItReadyWasGiven(t *testing.T) {
	t.Parallel()
	const head = "abcdef0123456789"
	seven, eight, nine := time.Date(2026, 12, 5, 7, 0, 0, 0, time.UTC), time.Date(2026, 12, 5, 8, 0, 0, 0, time.UTC), time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	ready := Readiness{Ready: true}
	refused := Readiness{Reason: "the head of base branch gone is not known"}
	for _, row := range []struct {
		name      string
		approvals []Approval
		queued    bool
		want      time.Time
	}{
		{"one approval at the head", []Approval{{Reviewer: "alice", Commit: head, At: nine, Proof: ready}}, false, nine},
		{"the earlier of two at the head", []Approval{{Reviewer: "alice", Commit: head, At: nine, Proof: ready}, {Reviewer: "bob", Commit: head, At: eight, Proof: ready}}, false, eight},
		{"an earlier one at a commit no merge carries", []Approval{{Reviewer: "alice", Commit: head, At: nine, Proof: ready}, {Reviewer: "bob", Commit: "old", At: seven}}, false, nine},
		{"an earlier one a base merge carries", []Approval{{Reviewer: "alice", Commit: head, At: nine, Proof: ready}, {Reviewer: "bob", Commit: "old", At: seven, Proof: ready}}, false, seven},
		{"an earlier one its proof refuses", []Approval{{Reviewer: "alice", Commit: head, At: nine, Proof: ready}, {Reviewer: "bob", Commit: "old", At: seven, Proof: refused}}, false, nine},
		{"no time recorded", []Approval{{Reviewer: "alice", Commit: head, Proof: ready}}, false, time.Time{}},
		{"a time beside one not recorded", []Approval{{Reviewer: "alice", Commit: head, Proof: ready}, {Reviewer: "bob", Commit: head, At: nine, Proof: ready}}, false, nine},
		{"queued", nil, true, time.Time{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := PullRequest{Number: 7, Head: head, FactsHead: head, ChecksHead: head, Approvals: row.approvals, Queued: row.queued}
			got := Ready(p, nil, ApprovalCheck{})
			if !got.Ready || !got.Since.Equal(row.want) {
				t.Fatalf("Ready = %+v, want ready since %v", got, row.want)
			}
		})
	}
}
