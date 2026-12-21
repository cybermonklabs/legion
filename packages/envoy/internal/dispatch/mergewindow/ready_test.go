package mergewindow

import (
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

func observedPull(n int, head string) PullRequest {
	return PullRequest{Number: n, Head: head, BaseRef: "main", StackKnown: true,
		GitHubReadiness: &GitHubReadiness{Head: head, BaseRef: "main", Base: "base", Review: "APPROVED", Conflict: MergeableYes,
			Rules: &GitHubReadinessRules{Ref: "main", Reviews: ReviewRules{Approvals: 1},
				Checks: BranchRules{Read: true, CheckApps: map[string][]int64{}}},
			HeadChecks: &GitHubReadinessChecks{Commit: head}, MergeChecks: &GitHubReadinessChecks{Commit: "test-merge"}}}
}

func observedRun(name string, app, id int64, conclusion string) GitHubCheckEvidence {
	return GitHubCheckEvidence{Name: name, App: app, Run: id, State: "COMPLETED", Conclusion: conclusion}
}

// The window must distinguish a settled refusal from a fact it could not read, while
// retaining confirmed queue entries. Raw reviews and old check facts cannot decide either.
func TestReadyPullRequest(t *testing.T) {
	t.Parallel()
	const head, older = "abcdef0123456789", "fedcba9876543210"
	const ownApp = 7
	pass := Readiness{Ready: true, Basis: "GitHub approved"}
	queuedBasis := Readiness{Ready: true, Basis: "queued"}
	unread := func(fact, text string) Readiness { return Readiness{Fact: fact, Unread: text} }
	unknownChecks := unread(UnreadChecks, "the required checks of #7")
	unknownState := unread(UnreadState, "the GitHub facts of #7 at its current head and base")
	unknownQueue := unread(UnreadQueue, "the queue of #7")
	changeRequest := Readiness{Reason: "GitHub reports changes requested"}
	conflict := Readiness{Reason: "GitHub answers that #7 conflicts with main"}
	failure := func(name, why string) Readiness {
		return Readiness{Failed: name, Reason: "the required check " + name + " " + why}
	}
	setReview := func(review string) func(*PullRequest) {
		return func(p *PullRequest) { p.GitHubReadiness.Review = review }
	}
	setCheck := func(name, state, conclusion string) func(*PullRequest) {
		return func(p *PullRequest) {
			h := p.GitHubReadiness.HeadChecks
			h.Contexts = slices.DeleteFunc(h.Contexts, func(c GitHubCheckEvidence) bool { return c.Name == name })
			if state != "" {
				run := observedRun(name, 99, 9, conclusion)
				run.State = state
				h.Contexts = append(h.Contexts, run)
			}
		}
	}
	oldVote := func(p *PullRequest) { p.Approvals[0].Commit = older }
	queued := func(p *PullRequest) { p.Queued, p.QueueHead = true, p.Head }
	queueUnread := func(p *PullRequest) { p.Unread = append(p.Unread, UnreadQueue) }
	conflicting := func(p *PullRequest) { p.GitHubReadiness.Conflict = MergeableConflicting }
	oldHead := func(p *PullRequest) { p.GitHubReadiness.Head = older }
	oldChecks := func(p *PullRequest) { p.GitHubReadiness.HeadChecks.Commit = older }
	noChecks := func(p *PullRequest) { p.GitHubReadiness.HeadChecks = nil }
	draft := func(p *PullRequest) { p.Draft = true }
	failed := setCheck("ci-ok", "COMPLETED", "FAILURE")
	running := setCheck("ci-ok", "IN_PROGRESS", "")
	missing := setCheck("ci-ok", "", "")
	for _, row := range []struct {
		name   string
		want   Readiness
		change []func(*PullRequest)
	}{
		{"approved at head", pass, nil},
		{"an approval of an earlier head", pass, []func(*PullRequest){oldVote}},
		{"a request for changes beside an approval", changeRequest, []func(*PullRequest){setReview("CHANGES_REQUESTED")}},
		{"a request for changes beside an earlier head's approval", changeRequest, []func(*PullRequest){oldVote, setReview("CHANGES_REQUESTED")}},
		{"required failed", failure("ci-ok", "has no passing run"), []func(*PullRequest){failed}},
		{"old checks", unknownChecks, []func(*PullRequest){oldChecks}},
		{"code scanning failed", failure("CodeQL", "has no passing run"), []func(*PullRequest){setCheck("CodeQL", "COMPLETED", "FAILURE")}},
		{"window does not hold readiness", pass, []func(*PullRequest){setCheck(CheckRunName, "COMPLETED", "FAILURE")}},
		{"the merge bot's check does not hold readiness", pass, []func(*PullRequest){setCheck(BotCheckRunName, "COMPLETED", "FAILURE")}},
		{"optional failed", pass, []func(*PullRequest){setCheck("Large PR label", "COMPLETED", "FAILURE")}},
		{"required running", failure("ci-ok", "is still running"), []func(*PullRequest){running}},
		{"required has no run", failure("ci-ok", "has no passing result"), []func(*PullRequest){missing}},
		{"optional running", pass, []func(*PullRequest){setCheck("Large PR label", "IN_PROGRESS", "")}},
		{"queued without approval", queuedBasis, []func(*PullRequest){queued, setReview("REVIEW_REQUIRED"), noChecks}},
		{"queued, no required check passed", queuedBasis, []func(*PullRequest){queued, running, setCheck("CodeQL", "COMPLETED", "FAILURE")}},
		{"an earlier head's approval with running required check", failure("ci-ok", "is still running"), []func(*PullRequest){oldVote, running}},
		{"an earlier head's approval with missing required check", failure("ci-ok", "has no passing result"), []func(*PullRequest){oldVote, missing}},
		{"an earlier head's approval with failed required check", failure("ci-ok", "has no passing run"), []func(*PullRequest){oldVote, failed}},
		{"an earlier head's approval with old checks", unknownChecks, []func(*PullRequest){oldVote, oldChecks}},
		{"changes requested replaces approval", changeRequest, []func(*PullRequest){setReview("CHANGES_REQUESTED"), func(p *PullRequest) { p.Approvals = nil }}},
		{"reviews unread", unread(UnreadReviews, "GitHub's review decision for #7"), []func(*PullRequest){setReview("")}},
		{"no checks fact", unknownChecks, []func(*PullRequest){noChecks}},
		{"checks unread", unknownChecks, []func(*PullRequest){func(p *PullRequest) { p.GitHubReadiness.MergeChecks = nil }}},
		{"facts at old head", unknownState, []func(*PullRequest){oldHead}},
		{"state unread", unknownState, []func(*PullRequest){func(p *PullRequest) { p.Unread = []string{UnreadState} }}},
		{"draft", Readiness{Reason: "a draft pull request"}, []func(*PullRequest){draft}},
		{"queued, its queue place unread, approved", pass, []func(*PullRequest){queued, queueUnread}},
		{"queued, its queue place unread, not approved", unknownQueue, []func(*PullRequest){queued, queueUnread, setReview("REVIEW_REQUIRED")}},
		{"not queued, its queue place unread, not approved", unknownQueue, []func(*PullRequest){queueUnread, setReview("REVIEW_REQUIRED")}},
		{"queued, draft, its queue place unread", unknownQueue, []func(*PullRequest){queued, draft, queueUnread}},
		{"queued, queue head differs from head, not approved", unknownQueue, []func(*PullRequest){queued, setReview("REVIEW_REQUIRED"), func(p *PullRequest) { p.QueueHead = older }}},
		{"an earlier head's approval listed before a head approval", pass, []func(*PullRequest){func(p *PullRequest) {
			p.Approvals = append([]Approval{{Reviewer: "bob", Commit: older}}, p.Approvals...)
		}}},
		{"conflicting, not queued", conflict, []func(*PullRequest){conflicting}},
		{"conflicting, reviews unread", conflict, []func(*PullRequest){conflicting, setReview("")}},
		{"conflicting, facts at old head", unknownState, []func(*PullRequest){conflicting, oldHead}},
		{"queued, conflicting", queuedBasis, []func(*PullRequest){queued, conflicting}},
		{"mergeable", pass, []func(*PullRequest){func(p *PullRequest) { p.Mergeable = MergeableConflicting }}},
		{"queued, its queue place unread, conflicting", unknownQueue, []func(*PullRequest){queued, conflicting, queueUnread}},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := observedPull(7, head)
			p.Approvals = []Approval{{Reviewer: "alice", Commit: head}}
			o := p.GitHubReadiness
			o.Rules.Required = []string{"ci-ok", CheckRunName, "pr-title", "CodeQL"}
			o.Rules.Checks.CheckApps[CheckRunName] = []int64{ownApp}
			for i, name := range []string{"ci-ok", "pr-title", "CodeQL"} {
				o.HeadChecks.Contexts = append(o.HeadChecks.Contexts, observedRun(name, 99, int64(i+1), "SUCCESS"))
			}
			for _, change := range row.change {
				change(&p)
			}
			got := WindowReadiness(p, "base", AdmissionProducer{App: ownApp, Check: CheckRunName})
			if got != row.want {
				t.Fatalf("WindowReadiness = %+v, want %+v", got, row.want)
			}
			if got.Reason != "" && basisText(got) != "not ready: "+got.Reason {
				t.Fatalf("basisText = %q, want the refusal reason", basisText(got))
			}
		})
	}

	// A ranked pair whose changes conflict, every conflict question answered a conflict: #1 ranks
	// above #2 on the board and holds it while #1 is ready. GitHub's CONFLICTING answer at #1's head
	// and base makes #1 not ready, so it holds nothing and #2 is free; the answer cleared, #1 holds
	// #2 again. A queued pull request lands whatever GitHub answers of its merge, so a queued #1
	// flagged conflicting still holds #2, and so does a queued #2 flagged conflicting hold #1,
	// which ranks above it: a queue entry holds at any rank.
	t.Run("a ranked conflicting pair", func(t *testing.T) {
		t.Parallel()
		pull := func(n int, change ...func(*PullRequest)) PullRequest {
			h := fmt.Sprintf("h%d", n)
			p := observedPull(n, h)
			p.HeadRef = fmt.Sprintf("b%d", n)
			p.Rank = ownRank(fmt.Sprintf("ACME-%d", n), fmt.Sprint(n), time.Time{})
			for _, c := range change {
				c(&p)
			}
			return p
		}
		conflicting := func(p *PullRequest) { p.GitHubReadiness.Conflict = MergeableConflicting }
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
			{"before the conflict", []PullRequest{pull(1), pull(2)},
				map[string]string{"h1": free(1), "h2": "failure Held by #1"}},
			{"#1 flagged conflicting", []PullRequest{pull(1, conflicting), pull(2)},
				map[string]string{"h1": free(1), "h2": free(2)}},
			{"#1's flag cleared", []PullRequest{pull(1), pull(2)},
				map[string]string{"h1": free(1), "h2": "failure Held by #1"}},
			{"#1 queued and flagged conflicting", []PullRequest{pull(1, queued, conflicting), pull(2)},
				map[string]string{"h1": "success In the merge queue: #1 lands", "h2": "failure Held by #1"}},
			{"#2 queued and flagged conflicting below #1", []PullRequest{pull(1), pull(2, queued, conflicting)},
				map[string]string{"h1": "failure Held by #2", "h2": "success In the merge queue: #2 lands"}},
		} {
			if got := verdicts(step.prs...); !maps.Equal(got, step.want) {
				t.Errorf("%s: the window judges %v, want %v", step.name, got, step.want)
			}
		}
	})
}

// A local review's timestamp cannot establish readiness time. GitHub supplies the
// current decision independently, and an already queued pull request needs neither.
func TestReadySinceIsWhenTheApprovalThatMakesItReadyWasGiven(t *testing.T) {
	t.Parallel()
	const head = "abcdef0123456789"
	seven, eight, nine := time.Date(2026, 12, 5, 7, 0, 0, 0, time.UTC), time.Date(2026, 12, 5, 8, 0, 0, 0, time.UTC), time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name      string
		approvals []Approval
		queued    bool
		want      time.Time
	}{
		{"one approval at the head", []Approval{{Reviewer: "alice", Commit: head, At: nine}}, false, time.Time{}},
		{"the earlier of two at the head", []Approval{{Reviewer: "alice", Commit: head, At: nine}, {Reviewer: "bob", Commit: head, At: eight}}, false, time.Time{}},
		{"an earlier one at an earlier head", []Approval{{Reviewer: "alice", Commit: head, At: nine}, {Reviewer: "bob", Commit: "old", At: seven}}, false, time.Time{}},
		{"no time recorded", []Approval{{Reviewer: "alice", Commit: head}}, false, time.Time{}},
		{"a time beside one not recorded", []Approval{{Reviewer: "alice", Commit: head}, {Reviewer: "bob", Commit: head, At: nine}}, false, time.Time{}},
		{"queued", nil, true, time.Time{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := observedPull(7, head)
			p.Approvals, p.Queued = row.approvals, row.queued
			got := WindowReadiness(p, "base", AdmissionProducer{})
			if !got.Ready || !got.Since.Equal(row.want) {
				t.Fatalf("Ready = %+v, want ready since %v", got, row.want)
			}
		})
	}
}
