package cireconcile

import "time"

type counts struct {
	paced         bool
	marks         bool
	marksRead     bool
	unread        int
	recorded      int
	heads         int
	restRequests  int
	queries       int
	records       int
	failed        int
	gaveUp        int
	waiting       int
	answered      int
	held          int
	deadline      bool
	runCalls      int
	runPages      int
	runsListed    int
	runsRead      int
	runsRecorded  int
	runsRefused   int
	runsPending   int
	runsFailed    int
	runsCapped    int
	runsAbandoned int
	runsNotFound  int
	firstHead     headName
	lastHead      headName
}

type headName struct {
	owner  string
	repo   string
	number string
}

// String is the name the line carries, and "" for a head the pass never marked, which is what
// a pass that read no head at all reports.
func (n headName) String() string {
	if n.number == "" {
		return ""
	}
	return n.owner + "/" + n.repo + "#" + n.number
}

func (c *counts) mark(head pullHead) {
	name := headName{owner: head.owner, repo: head.repo, number: head.number}
	if c.firstHead.number == "" {
		c.firstHead = name
	}
	c.lastHead = name
}

func (r *Reconciler) report(c *counts, at *stop, took time.Duration) {
	attrs := []any{
		"heads_unread", c.unread,
		"heads_recorded", c.recorded,
		"heads", c.heads,
		"records", c.records,
		"rate_limited", at != nil,
	}
	if at != nil {
		attrs = append(attrs, "rate_limit_scope", at.scope, "rate_limit_until", at.until.UTC().Format(time.RFC3339))
	}
	attrs = append(attrs,
		"requests", c.restRequests,
		"heads_failed", c.failed,
		"heads_waiting", c.waiting,
		"heads_answered", c.answered,
		"heads_held", c.held,
		"heads_given_up", c.gaveUp,
		"listener_marks", c.marks,
		"marks_read", c.marksRead,
		"first_head", c.firstHead.String(),
		"last_head", c.lastHead.String(),
		"deadline_reached", c.deadline,
		"duration", took.String(),
		"ci_results_run_pages", c.runPages,
		"ci_results_runs_listed", c.runsListed,
		"ci_results_runs_read", c.runsRead,
		"ci_results_runs_recorded", c.runsRecorded,
		"ci_results_runs_refused", c.runsRefused,
		"ci_results_runs_pending", c.runsPending,
		"ci_results_runs_failed", c.runsFailed,
		"ci_results_runs_capped", c.runsCapped,
		"ci_results_runs_abandoned", c.runsAbandoned,
		"ci_results_runs_not_found", c.runsNotFound,
		"read_requests_read", r.readRequestsRead.Swap(0),
		"read_request_requests", r.readRequestCalls.Swap(0))
	r.Logger.Info("ci reconcile pass", attrs...)
}
