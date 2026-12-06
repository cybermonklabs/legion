package mergewindow

import (
	"testing"
	"time"
)

// Each row catches a change in what may protect another pull request: stale approvals,
// failed required checks, missing reads, and the queue exception are independent inputs.
// basis is the exact text a line prints for a ready row: an approval of an earlier head says
// that it carries across merges of the base.
func TestReadyPullRequest(t *testing.T) {
	t.Parallel()
	const head, older = "abcdef0123456789", "fedcba9876543210"
	approved := PullRequest{Number: 7, Head: head, FactsHead: head, ChecksHead: head, BaseRef: "main", Approvals: []Approval{{Reviewer: "alice", Commit: head}}}
	carried := func(p *PullRequest) { p.Approvals[0].Commit = older; p.CarriedFrom = map[string]bool{older: true} }
	rows := []struct {
		name   string
		change func(*PullRequest)
		ready  bool
		unread string
		basis  string
	}{
		{"approved at head", func(*PullRequest) {}, true, "", "approved at abcdef0"},
		{"old approval", func(p *PullRequest) { p.Approvals[0].Commit = "old" }, false, "", ""},
		{"required failed", func(p *PullRequest) { p.FailedChecks = []string{"ci-ok"} }, false, "", ""},
		{"old checks", func(p *PullRequest) { p.FailedChecks = []string{"ci-ok"}; p.ChecksHead = "old" }, true, "", "approved at abcdef0"},
		{"code scanning failed", func(p *PullRequest) { p.FailedChecks = []string{"CodeQL"} }, false, "", ""},
		{"window does not hold readiness", func(p *PullRequest) { p.FailedChecks = []string{"merge-window"} }, true, "", "approved at abcdef0"},
		{"optional failed", func(p *PullRequest) { p.FailedChecks = []string{"Large PR label"} }, true, "", "approved at abcdef0"},
		{"required running", func(*PullRequest) {}, true, "", "approved at abcdef0"},
		{"queued without approval", func(p *PullRequest) { p.Queued = true; p.Approvals = nil; p.Unread = []string{"reviews", "checks"} }, true, "", "queued"},
		{"forward merge carries", carried, true, "", "approved at fedcba9, carried across merges of main"},
		{"forward merge carries, base not named", func(p *PullRequest) { carried(p); p.BaseRef = "" }, true, "", "approved at fedcba9, carried across merges of the base"},
		{"changes requested replaces approval", func(p *PullRequest) { p.Approvals = nil }, false, "", ""},
		{"reviews unread", func(p *PullRequest) { p.Unread = []string{"reviews"} }, false, "the reviews of #7", ""},
		{"no checks fact", func(p *PullRequest) { p.ChecksHead = "" }, false, "the checks of #7 at abcdef0", ""},
		{"checks unread", func(p *PullRequest) { p.Unread = []string{"checks"} }, false, "the checks of #7 at abcdef0", ""},
		{"facts at old head", func(p *PullRequest) { p.FactsHead = "old" }, false, "the state of #7 at abcdef0", ""},
		{"state unread", func(p *PullRequest) { p.Unread = []string{"state"} }, false, "the state of #7 at abcdef0", ""},
		{"draft", func(p *PullRequest) { p.Draft = true }, false, "", ""},
		{"queued, its queue place unread, approved", func(p *PullRequest) { p.Queued = true; p.Unread = []string{"queue"} }, true, "", "approved at abcdef0"},
		{"queued, its queue place unread, not approved", func(p *PullRequest) { p.Queued = true; p.Approvals = nil; p.Unread = []string{"queue"} }, false, "the queue of #7", ""},
		{"not queued, its queue place unread, not approved", func(p *PullRequest) { p.Approvals = nil; p.Unread = []string{"queue"} }, false, "the queue of #7", ""},
		{"queued, draft, its queue place unread", func(p *PullRequest) { p.Queued = true; p.Draft = true; p.Unread = []string{"queue"} }, false, "the queue of #7", ""},
		{"queued, queue head differs from head, not approved", func(p *PullRequest) { p.Queued = true; p.Approvals = nil; p.QueueHead = "old" }, false, "the queue of #7", ""},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			p := approved
			p.Approvals = append([]Approval(nil), approved.Approvals...)
			row.change(&p)
			got := Ready(p, []string{"ci-ok", "pr-title", "CodeQL"})
			if got.Ready != row.ready || got.Unread != row.unread || got.Basis != row.basis {
				t.Fatalf("Ready = %+v, want ready=%v unread=%q basis=%q", got, row.ready, row.unread, row.basis)
			}
			if got.Ready && got.Basis == "" {
				t.Fatal("ready without a basis")
			}
			// A queue place that was not read is never the "queued" basis: a queued pull request
			// whose queue fact is unread is ready by its approval or not at all.
			if p.Queued && queuePlaceUnread(p) && got.Basis == "queued" {
				t.Fatalf("Ready = %+v: ready on the queued basis with its queue place unread", got)
			}
		})
	}
}

// A pull request ready on its approval is ready since the earliest standing approval that makes
// it ready was given: one at its head, or at a commit its head carries by forward merges alone.
// An approval at an older commit no merge carries makes it ready at no time, and the queued
// basis, or an approval whose time no record holds, gives no time.
func TestReadySinceIsWhenTheApprovalThatMakesItReadyWasGiven(t *testing.T) {
	t.Parallel()
	const head = "abcdef0123456789"
	seven, eight, nine := time.Date(2026, 12, 5, 7, 0, 0, 0, time.UTC), time.Date(2026, 12, 5, 8, 0, 0, 0, time.UTC), time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name      string
		approvals []Approval
		carried   map[string]bool
		queued    bool
		want      time.Time
	}{
		{"one approval at the head", []Approval{{Reviewer: "alice", Commit: head, At: nine}}, nil, false, nine},
		{"the earlier of two at the head", []Approval{{Reviewer: "alice", Commit: head, At: nine}, {Reviewer: "bob", Commit: head, At: eight}}, nil, false, eight},
		{"an earlier one at a commit no merge carries", []Approval{{Reviewer: "alice", Commit: head, At: nine}, {Reviewer: "bob", Commit: "old", At: seven}}, nil, false, nine},
		{"an earlier one a forward merge carries", []Approval{{Reviewer: "alice", Commit: head, At: nine}, {Reviewer: "bob", Commit: "old", At: seven}}, map[string]bool{"old": true}, false, seven},
		{"no time recorded", []Approval{{Reviewer: "alice", Commit: head}}, nil, false, time.Time{}},
		{"a time beside one not recorded", []Approval{{Reviewer: "alice", Commit: head}, {Reviewer: "bob", Commit: head, At: nine}}, nil, false, nine},
		{"queued", nil, nil, true, time.Time{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := PullRequest{Number: 7, Head: head, FactsHead: head, ChecksHead: head, Approvals: row.approvals, CarriedFrom: row.carried, Queued: row.queued}
			got := Ready(p, nil)
			if !got.Ready || !got.Since.Equal(row.want) {
				t.Fatalf("Ready = %+v, want ready since %v", got, row.want)
			}
		})
	}
}
