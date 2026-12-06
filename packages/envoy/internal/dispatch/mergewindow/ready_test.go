package mergewindow

import "testing"

// Each row catches a change in what may protect another pull request: stale approvals,
// failed required checks, missing reads, and the queue exception are independent inputs.
func TestReadyPullRequest(t *testing.T) {
	t.Parallel()
	const head = "abcdef0123456789"
	approved := PullRequest{Number: 7, Head: head, FactsHead: head, ChecksHead: head, Approvals: []Approval{{Reviewer: "alice", Commit: head}}}
	rows := []struct {
		name   string
		change func(*PullRequest)
		ready  bool
		unread string
	}{
		{"approved at head", func(*PullRequest) {}, true, ""},
		{"old approval", func(p *PullRequest) { p.Approvals[0].Commit = "old" }, false, ""},
		{"required failed", func(p *PullRequest) { p.FailedChecks = []string{"ci-ok"} }, false, ""},
		{"old checks", func(p *PullRequest) { p.FailedChecks = []string{"ci-ok"}; p.ChecksHead = "old" }, true, ""},
		{"code scanning failed", func(p *PullRequest) { p.FailedChecks = []string{"CodeQL"} }, false, ""},
		{"window does not hold readiness", func(p *PullRequest) { p.FailedChecks = []string{"merge-window"} }, true, ""},
		{"optional failed", func(p *PullRequest) { p.FailedChecks = []string{"Large PR label"} }, true, ""},
		{"required running", func(*PullRequest) {}, true, ""},
		{"queued without approval", func(p *PullRequest) { p.Queued = true; p.Approvals = nil; p.Unread = []string{"reviews", "checks"} }, true, ""},
		{"forward merge carries", func(p *PullRequest) { p.Approvals[0].Commit = "old"; p.CarriedFrom = map[string]bool{"old": true} }, true, ""},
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
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			p := approved
			p.Approvals = append([]Approval(nil), approved.Approvals...)
			row.change(&p)
			got := Ready(p, []string{"ci-ok", "pr-title", "CodeQL"})
			if got.Ready != row.ready || got.Unread != row.unread {
				t.Fatalf("Ready = %+v, want ready=%v unread=%q", got, row.ready, row.unread)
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
