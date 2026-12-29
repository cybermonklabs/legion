package cireconcile

import "time"

type counts struct {
	paced        bool
	marks        bool
	marksRead    bool
	unread       int
	recorded     int
	heads        int
	restRequests int
	queries      int
	records      int
	failed       int
	gaveUp       int
	waiting      int
	answered     int
	held         int
	deadline     bool
	firstHead    headName
	lastHead     headName
	owed         *owedRead
}

type headName struct {
	owner  string
	repo   string
	number string
}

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
		"read_requests_read", r.readRequestsRead.Swap(0),
		"read_request_requests", r.readRequestCalls.Swap(0))
	status := "UNKNOWN"
	if c.owed != nil {
		if c.owed.enumerated > 0 {
			status = "ENUMERATED"
		}
		attrs = append(attrs, "owed_read_at", c.owed.readAt.UTC(),
			"owed_window_start", "-infinity", "owed_window_end", c.owed.readAt.Add(-UnreadGrace).UTC(),
			"owed_heads_enumerated", c.owed.enumerated, "owed_undated", c.owed.undated)
	}
	attrs = append(attrs, "owed_status", status)
	r.Logger.Info("ci reconcile pass", attrs...)
}
