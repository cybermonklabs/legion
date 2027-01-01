package main

import (
	"fmt"
	"strings"
	"time"
)

const ciRecordsBound = "While one process keeps the watch, a reading can say less than the true delay and never more, since it starts from the newest version of each record: " +
	"a version that a newer one replaced before the watch took it is work that never happens, so a watch that is behind does less work, not more."

const ciRecordsUngated = "Ungated: no line, limit or verdict reads it. "

// worked is what the watch's statement did between the two edges, or why that is not known.
func (r *ciRecordsRecord) worked() (work ciRecordWatchWork, window time.Duration, why string) {
	switch {
	case r.Unread != "":
		return work, 0, r.Unread
	case r.Start == nil || r.End == nil:
		return work, 0, ciRecordsFile + " holds no reading at each edge of the window"
	case r.Start.Watch == nil:
		return work, 0, r.Start.unreadWatch()
	case r.End.Watch == nil:
		return work, 0, r.End.unreadWatch()
	case r.End.Watch.Statements == 0:
		return work, 0, pgStatementsExtension + " holds no statement of the watch"
	case r.End.Watch.Calls < r.Start.Watch.Calls:
		return work, 0, pgStatementsExtension + " lost its count of the watch's statement in the window"
	}
	return ciRecordWatchWork{
		Statements: r.End.Watch.Statements,
		Calls:      r.End.Watch.Calls - r.Start.Watch.Calls,
		ExecMS:     r.End.Watch.ExecMS - r.Start.Watch.ExecMS,
	}, r.End.At.Sub(r.Start.At), ""
}

func (e *ciRecordsEdge) unreadWatch() string {
	if e.WatchUnread != "" {
		return e.WatchUnread
	}
	return e.Unread
}

// busy is the share of the window that the watch, which takes one version after the other, spent on its
// statement: the statement's own time and, where the step timed one, a round trip for each call.
func (r *ciRecordsRecord) busy() (share float64, why string) {
	work, window, why := r.worked()
	if why == "" && window <= 0 {
		why = "the window has no length"
	}
	if why != "" {
		return 0, why
	}
	ms := work.ExecMS
	if r.RoundTripMS != nil {
		ms += float64(work.Calls) * *r.RoundTripMS
	}
	return ms / float64(window.Milliseconds()), ""
}

// replaced is about how many versions stored by the window's end the watch will never take: those that
// it had yet to take at the start or that came in the window, less those that it took and those that
// still wait. A head that another loop moved forward counts as taken, which is why it is not exact.
func (r *ciRecordsRecord) replaced() (n int64, why string) {
	work, _, why := r.worked()
	switch {
	case why != "":
		return 0, why
	case r.Start.Unread != "":
		return 0, r.Start.Unread
	case r.End.Unread != "":
		return 0, r.End.Unread
	}
	return max(0, r.End.Versions-r.Start.Versions+int64(r.Start.Behind)-int64(r.End.Behind)-work.Calls), ""
}

func (e *ciRecordsEdge) cells() (behind, oldest string) {
	switch {
	case e == nil || e.Unread != "":
		return "not read", "not read"
	case len(e.Late) == 0:
		return "0", "none"
	}
	return fmt.Sprint(e.Behind), fmt.Sprintf("%.0f s", e.Late[0].LateS)
}

func renderCIRecordsMarkdown(b *strings.Builder, bg reportBackground) {
	r := bg.CIRecords
	if r == nil && bg.Webhooks == nil {
		return
	}
	fmt.Fprint(b, "\n## CI record watch\n\n")
	if r == nil {
		fmt.Fprintf(b, "Skipped: the step holds no %s, so how late the watch was is not known.\n", ciRecordsFile)
		return
	}
	fmt.Fprintf(b, "One Dispatch process takes each new version of a CI record, one after the other. %s%s\n\n", ciRecordsUngated, ciRecordsBound)
	if r.Unread != "" {
		fmt.Fprintf(b, "Not read: %s.\n", r.Unread)
		return
	}
	fmt.Fprintln(b, "| edge of the window | read at | versions stored since the reader started | heads with one | heads behind | the oldest is late by | heads left to the CI reconcile, expired |")
	fmt.Fprintln(b, "| --- | --- | ---: | ---: | ---: | ---: | ---: |")
	edges := []struct {
		name string
		*ciRecordsEdge
	}{{"start", r.Start}, {"end", r.End}}
	for _, e := range edges {
		switch {
		case e.ciRecordsEdge == nil:
			fmt.Fprintf(b, "| %s | not read | - | - | - | - | - |\n", e.name)
		case e.Unread != "":
			fmt.Fprintf(b, "| %s | %s: not read, %s | %d | - | - | - | - |\n", e.name, e.At.UTC().Format(time.RFC3339), e.Unread, e.Versions)
		default:
			behind, oldest := e.cells()
			fmt.Fprintf(b, "| %s | %s | %d | %d | %s | %s | %d |\n", e.name, e.At.UTC().Format(time.RFC3339), e.Versions, e.Heads, behind, oldest, e.Expired)
		}
	}
	for _, e := range edges {
		if e.ciRecordsEdge == nil || len(e.Late) == 0 {
			continue
		}
		late := make([]string, len(e.Late))
		for i, l := range e.Late {
			late[i] = fmt.Sprintf("%.0f", l.LateS)
		}
		of := ""
		if len(late) < e.Behind {
			of = fmt.Sprintf(", the oldest %d of %d", len(late), e.Behind)
		}
		fmt.Fprintf(b, "\nSeconds that each head behind is late at the window's %s%s: %s.\n", e.name, of, strings.Join(late, ", "))
	}
	if share, why := r.busy(); why != "" {
		fmt.Fprintf(b, "\nThe watch's busy share of the window is not known: %s.\n", why)
	} else {
		work, window, _ := r.worked()
		way := "The way to the database is not in it: this step did not time a round trip."
		if r.RoundTripMS != nil {
			way = fmt.Sprintf("It holds a round trip of %.3f ms for each run.", *r.RoundTripMS)
		}
		fmt.Fprintf(b, "\nThe watch was busy for %.1f %% of the window: its statement ran %d times and took %.1f s of %.0f s. %s The watch's own work on a record is not in it.\n",
			100*share, work.Calls, work.ExecMS/1000, window.Seconds(), way)
	}
	if n, why := r.replaced(); why != "" {
		fmt.Fprintf(b, "\nHow many versions were replaced before the watch took them is not known: %s.\n", why)
	} else {
		fmt.Fprintf(b, "\nOf %d versions stored in the window, about %d were replaced before the watch took them. A head that another loop moved forward counts as taken.\n",
			r.End.Versions-r.Start.Versions, n)
	}
}

func writeShapeCIRecords(b *strings.Builder, sum shapesSummary) {
	b.WriteString("\n## CI record watch before and after each measured hour\n\n")
	type posted struct {
		name, dir string
		*ciRecordsRecord
	}
	var all []posted
	held := false
	add := func(name string, r shapeRun) {
		all = append(all, posted{name, r.Dir, r.CIRecords})
		held = held || r.CIRecords != nil
	}
	for _, s := range sum.Shapes {
		for _, r := range s.Runs {
			add(s.Name, r)
		}
	}
	for _, c := range sum.Controls {
		add(c.Name, c.shapeRun)
	}
	if !held {
		fmt.Fprintf(b, "No run holds a reading of it (%s).\n", ciRecordsFile)
		return
	}
	b.WriteString(ciRecordsUngated + ciRecordsBound + " REPORT.md of each run says why a value was not read.\n\n" +
		"| Shape | Run | Heads behind before | Oldest late before | Heads behind after | Oldest late after | Busy | Versions replaced, about |\n" +
		"| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |\n")
	for _, p := range all {
		cells := []string{"not read", "not read", "not read", "not read", "not read", "not read"}
		if r := p.ciRecordsRecord; r != nil {
			cells[0], cells[1] = r.Start.cells()
			cells[2], cells[3] = r.End.cells()
			if share, why := r.busy(); why == "" {
				cells[4] = fmt.Sprintf("%.1f %%", 100*share)
			}
			if n, why := r.replaced(); why == "" {
				cells[5] = fmt.Sprint(n)
			}
		}
		fmt.Fprintf(b, "| %s | %s | %s |\n", p.name, p.dir, strings.Join(cells, " | "))
	}
}
