package main

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// mixDifferences is how the replay's load is known to differ from the day's. The kinds of a write that
// are not sent stand by their share, and a small one stands under no name; these stand whatever their share.
type mixDifferences struct {
	IssueChanges *mixChangeDifferences `json:"issue_changes,omitempty"`
	CommentTexts int                   `json:"comment_texts,omitempty"`
	RefusedReads []mixRefusedRead      `json:"refused_reads,omitempty"`
	NoReadForms  bool                  `json:"no_read_forms,omitempty"`
	FormsPlain   []mixFormSentPlain    `json:"forms_sent_plain,omitempty"`
	TopCallers   []mixRouteTopCaller   `json:"top_callers,omitempty"`
	Addresses    []mixAddressMoved     `json:"addresses,omitempty"`
}

type mixChangeDifferences struct {
	NamedIssues     int     `json:"named_issues"`
	NamedShare      float64 `json:"named_share"`
	MeetingsPerHour float64 `json:"meetings_per_hour_at_1s"`
	DayChanges      int64   `json:"day_changes"`
	Labels          int64   `json:"day_labels"`
	BlockedBy       int64   `json:"day_blocked_by"`
	SeveralFields   int64   `json:"day_several_fields"`
	PerHour         float64 `json:"per_hour"`
	DBMsMean        float64 `json:"db_ms_mean,omitempty"`
}

type mixRefusedRead struct {
	Name            string  `json:"name"`
	RequestsPerDay  float64 `json:"requests_per_day"`
	ShareOfRequests float64 `json:"share_of_requests"`
	ShareOfDBTime   float64 `json:"share_of_db_time,omitempty"`
	Why             string  `json:"why"`
}

// mixRefusedReads are the reads that the server refuses in the only form that the replay can send.
var mixRefusedReads = map[string]string{
	"GET /api/github/rest/": "a request line does not keep the path under this route, so the replay sends none",
	"GET /auth/callback":    "the replay finishes no sign-in here, so it holds neither the code nor the state",
}

const (
	mixFieldLabels    = "labels"
	mixFieldBlockedBy = "blocked_by"
)

func (c *mixChangeDifferences) count(changed []string, n int64) {
	c.DayChanges += n
	if slices.Contains(changed, mixFieldLabels) {
		c.Labels += n
	}
	if slices.Contains(changed, mixFieldBlockedBy) {
		c.BlockedBy += n
	}
	if len(slices.DeleteFunc(slices.Clone(changed), func(field string) bool { return slices.Contains(mixDerivedFields, field) })) > 1 {
		c.SeveralFields += n
	}
}

func (s *mixSetup) differences() *mixDifferences {
	out := &mixDifferences{RefusedReads: s.refusedReads(), NoReadForms: !s.holdsReadForms(), FormsPlain: s.formsSentPlain(), TopCallers: s.topCallers()}
	if w := s.pools.weights; w != nil {
		out.CommentTexts = w.commentTexts
		if w.changes != nil {
			changes := *w.changes
			s.planChanges(&changes)
			out.IssueChanges = &changes
		}
	}
	if out.markdown() == "" {
		return nil
	}
	return out
}

func (s *mixSetup) planChanges(c *mixChangeDifferences) {
	for _, e := range s.entries {
		if e.Method+" "+e.Route != mixIssueChangeRoute || e.oneProject || e.closes {
			continue
		}
		c.PerHour += e.total * time.Hour.Seconds()
		if m := e.source.DBMs; m != nil && m.Lines > 0 {
			c.DBMsMean = m.TotalMs / float64(m.Lines)
		}
		spread := holeSpread(e.source.Keys, "key")
		var named float64
		for _, k := range spread.Top {
			named += k.Weight
		}
		if named+spread.RestWeight <= 0 {
			continue
		}
		c.NamedIssues, c.NamedShare = len(spread.Top), named/(named+spread.RestWeight)
		replicas := float64(max(1, s.copy.Multiple))
		for _, k := range spread.Top {
			perIssue := e.total * time.Hour.Seconds() * k.Weight / (named + spread.RestWeight) / replicas
			c.MeetingsPerHour += replicas * perIssue * perIssue / time.Hour.Seconds()
		}
	}
}

func (s *mixSetup) refusedReads() []mixRefusedRead {
	dbMs := func(r *mixRoute) float64 {
		if r.DBMs == nil || r.DBMs.Lines == 0 {
			return 0
		}
		return r.RequestsPerDay * r.DBMs.TotalMs / float64(r.DBMs.Lines)
	}
	var requests, db float64
	for i := range s.doc.Routes {
		requests += s.doc.Routes[i].RequestsPerDay
		db += dbMs(&s.doc.Routes[i])
	}
	var out []mixRefusedRead
	for _, e := range s.entries {
		why, refused := mixRefusedReads[e.Method+" "+e.Route]
		if !refused {
			continue
		}
		read := mixRefusedRead{Name: e.Name, RequestsPerDay: e.source.RequestsPerDay, ShareOfRequests: e.source.RequestsPerDay / max(1, requests), Why: why}
		if db > 0 {
			read.ShareOfDBTime = dbMs(e.source) / db
		}
		out = append(out, read)
	}
	return out
}

func (d *mixDifferences) markdown() string {
	if d == nil {
		return ""
	}
	var b strings.Builder
	if ways := d.ways(); ways != "" {
		fmt.Fprintf(&b, "The load differs from the day's in these ways:\n\n%s\n", ways)
	}
	if len(d.TopCallers) > 0 {
		b.WriteString("In the mix's hour one caller alone sent more than half of each of these routes' requests, and its requests count all the same:\n\n")
		for _, top := range d.TopCallers {
			fmt.Fprintf(&b, "- `%s`: %s sent %.0f requests, %.3g%% of the route's.\n", top.Name, top.words(), top.Requests, 100*top.Share)
		}
		b.WriteByte('\n')
	}
	b.WriteString(addressesText(d.Addresses))
	return b.String()
}

func (d *mixDifferences) ways() string {
	var b strings.Builder
	if c := d.IssueChanges; c != nil {
		share := func(n int64) float64 { return 100 * float64(n) / float64(max(1, c.DayChanges)) }
		if c.NamedIssues > 0 {
			fmt.Fprintf(&b, "- Busy issues: the mix names %d issues, which take %.0f%% of the changes at the day's weights. Each other change goes to any open issue that fits it, not to a busy one. "+
				"If a change takes 1 s, two changes of a named issue meet %.0f times an hour. That does not count a change that meets another write of its issue, nor a burst of changes by one agent.\n",
				c.NamedIssues, 100*c.NamedShare, c.MeetingsPerHour)
		} else {
			b.WriteString("- Busy issues: the mix names no issue of its changes, so each change goes to any open issue that fits it, not to a busy one.\n")
		}
		fmt.Fprintf(&b, "- Labels and `%s`: the replay changes neither. %.2g%% of the day's changes held labels and %.2g%% `%s`. ",
			mixFieldBlockedBy, share(c.Labels), share(c.BlockedBy), mixFieldBlockedBy)
		if c.DBMsMean > 0 {
			fmt.Fprintf(&b, "All changes together are %.0f an hour at a mean of %.0f ms of database time, %.0f s in an hour, so these cost less than that. "+
				"Work that a change starts after its answer is not in it.\n", c.PerHour, c.DBMsMean, c.PerHour*c.DBMsMean/1000)
		} else {
			b.WriteString("The mix holds no database time of these changes, so it gives no bound on what they cost.\n")
		}
		fmt.Fprintf(&b, "- One field: each change that the replay sends holds one field. %.2g%% of the day's changes held more than one.\n", share(c.SeveralFields))
	}
	if d.CommentTexts > 0 {
		fmt.Fprintf(&b, "- Comment texts: each comment carries the text of one of %d comments of the day, whatever its issue, so the texts repeat.\n", d.CommentTexts)
	}
	for _, read := range d.RefusedReads {
		fmt.Fprintf(&b, "- `%s`: the server refuses it, since %s. The day had %.0f, %.2g%% of its requests", read.Name, read.Why, read.RequestsPerDay, 100*read.ShareOfRequests)
		if read.ShareOfDBTime > 0 {
			fmt.Fprintf(&b, " and %.2g%% of its database time", 100*read.ShareOfDBTime)
		}
		b.WriteString(".\n")
	}
	if d.NoReadForms {
		b.WriteString("- Forms of the reads: the mix holds no forms, so each read of an agent goes in the plain form.\n")
	}
	for _, form := range d.FormsPlain {
		fmt.Fprintf(&b, "- `%s`: the form `%s` has %.3g%% of the agents' %.0f log lines of the %s, and the replay sends it as the plain form, since %s.\n",
			form.Name, form.Form, 100*form.Share, form.Lines, form.Span, form.Why)
	}
	return b.String()
}
