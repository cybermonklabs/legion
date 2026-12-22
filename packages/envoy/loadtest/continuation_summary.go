package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

// continuationCostSummary is summary.json: the run's inputs, the node its pod ran on, the
// preflight's counts, the bound of the waits for a quiet database and each wait, the pages of
// issues at the start of each first-page phase and dirty group, the autovacuum of issues the run
// waited for, each list's figures, the sizes, issue_list_times beside issues, the checkpoints a
// poll of pg_control found (checkpointsPolled), and the judge's verdict once it ran. It is written again as each phase ends, after each wait and after each
// reading of issues' pages.
type continuationCostSummary struct {
	Phase                 string                      `json:"phase"`
	Started               time.Time                   `json:"started"`
	BaseURL               string                      `json:"base_url"`
	Caller                string                      `json:"caller"`
	Node                  string                      `json:"node,omitempty"`
	ExpectTotal           int                         `json:"expect_total,omitempty"`
	Projects              []continuationProjectCount  `json:"projects"`
	QuietWaitBoundSeconds int64                       `json:"quiet_wait_bound_s"`
	QuietWaits            []quietWait                 `json:"quiet_waits,omitempty"`
	IssuesVisibility      []issuesVisibility          `json:"issues_visibility,omitempty"`
	GroupWAL              []groupWAL                  `json:"first_page_group_wal,omitempty"`
	IssuesAutovacuum      *issuesAutovacuum           `json:"issues_autovacuum,omitempty"`
	Lists                 []continuationListSummary   `json:"lists"`
	Largest               *continuationSize           `json:"largest_continuation,omitempty"`
	Filters               []continuationFilter        `json:"filters,omitempty"`
	Limited               *continuationLimitedCaller  `json:"limited_caller,omitempty"`
	FilteredGroups        []continuationFilteredGroup `json:"filtered_groups,omitempty"`
	SizePeak              *continuationSizes          `json:"tables_size_at_peak,omitempty"`
	IssueListTimes        []issueListTimesReading     `json:"issue_list_times,omitempty"`
	CheckpointPoll        *checkpointsPolled          `json:"checkpoint_poll,omitempty"`
	Judge                 *continuationVerdict        `json:"judge,omitempty"`
}

// continuationListSummary is one list's figures: its SQL count and the first page's total, its
// walk, the place and chunk of its last page, the WAL bytes of its first pages, how many of its
// timed first pages made a continuation (continuationTimed.Made), the timed phases whose
// continuations were made again (continuationTimed.Renewed), and what its second and last pages
// read of the continuation.
type continuationListSummary struct {
	continuationList
	SQLTotal        int           `json:"sql_total"`
	FirstTotal      int           `json:"first_page_total"`
	Pages           int           `json:"pages,omitempty"`
	LastPlace       int           `json:"last_page_place"`
	LastChunk       int           `json:"last_page_chunk"`
	WAL             []walReading  `json:"wal,omitempty"`
	WALFirstPages   int64         `json:"wal_bytes_first_pages,omitempty"`
	Made            int           `json:"continuations_made"`
	Renewed         []string      `json:"renewed,omitempty"`
	Reads           *pageReadPair `json:"reads,omitempty"`
	MeasuredWindows []string      `json:"measured_again,omitempty"`
}

// groupWAL is one first-page group outside a list's timed phases (its sort=rank group and its
// dirty group): the WAL it wrote, pg_stat_wal read before its first request and after its last,
// and how many of its first pages made a continuation, all of which the run's verdict requires
// (continuationsMade).
type groupWAL struct {
	Phase  string     `json:"phase"`
	Before walReading `json:"before"`
	After  walReading `json:"after"`
	Bytes  int64      `json:"wal_bytes"`
	Made   int        `json:"continuations_made"`
}

// pageReadPair is what one list's second and last pages read.
type pageReadPair struct {
	Second pageRead `json:"second"`
	Last   pageRead `json:"last"`
}

// relationVisibility is one read of a table's pages in pg_class: relpages, the pages of its heap,
// and relallvisible, those of them the visibility map marks all-visible, each as the table's last
// vacuum or analyze set it.
type relationVisibility struct {
	Pages      int64 `json:"relpages"`
	AllVisible int64 `json:"relallvisible"`
}

// notAllVisible is the pages of the reading that the visibility map does not mark all-visible.
func (v relationVisibility) notAllVisible() int64 { return v.Pages - v.AllVisible }

// share is the pages not all-visible as a report names them: their share of relpages and their
// count, "10.56% (279 of 2794 pages)".
func (v relationVisibility) share() string {
	if v.Pages == 0 {
		return "no pages"
	}
	return fmt.Sprintf("%.2f%% (%d of %d pages)", 100*float64(v.notAllVisible())/float64(v.Pages), v.notAllVisible(), v.Pages)
}

// issuesVisibility is one reading of issues' pages (continuationCost.recordIssuesPages) at the
// start of a phase, first-<list> or first-<list>-dirty10, and for a dirty group the rows its
// update touched.
type issuesVisibility struct {
	Phase string `json:"phase"`
	relationVisibility
	RowsDirtied int64 `json:"rows_dirtied,omitempty"`
}

// line is the reading as report.md says it, one line a phase.
func (v issuesVisibility) line() string {
	dirtied := ""
	if v.RowsDirtied > 0 {
		dirtied = fmt.Sprintf(" once %d rows were updated, one on each of every tenth page,", v.RowsDirtied)
	}
	return fmt.Sprintf("Before `%s`,%s `issues` held %d pages (`relpages`), %d of them all-visible (`relallvisible`): %s not all-visible.",
		v.Phase, dirtied, v.Pages, v.AllVisible, v.share())
}

// issuesAutovacuum is the one autovacuum of issues the run waited for after its last dirty group
// (continuationCost.waitAutovacuum): whether the wait timed out, how long it took from the moment
// autovacuum was back on issues, autovacuum_count before and after it, the time the autovacuum
// started (last_autovacuum, nil on a timeout) and the pages of issues after the wait.
type issuesAutovacuum struct {
	TimedOut       bool               `json:"timed_out"`
	WaitedMs       int64              `json:"waited_ms"`
	CountBefore    int64              `json:"autovacuum_count_before"`
	CountAfter     int64              `json:"autovacuum_count_after"`
	LastAutovacuum *time.Time         `json:"last_autovacuum,omitempty"`
	After          relationVisibility `json:"after"`
}

// line is the wait as report.md says it.
func (a issuesAutovacuum) line() string {
	after := fmt.Sprintf("`issues` then held %d pages, %d of them all-visible", a.After.Pages, a.After.AllVisible)
	if a.TimedOut {
		return fmt.Sprintf("Once its last dirty group ended the run put autovacuum back on `issues` and waited %d ms (the most it waits is %s) for one autovacuum of it: none ended (`autovacuum_count` stayed %d), a timeout, which fails nothing; %s.",
			a.WaitedMs, continuationAutovacuumWait, a.CountAfter, after)
	}
	started := "at a time pg_stat_user_tables does not hold"
	if a.LastAutovacuum != nil {
		started = "at " + a.LastAutovacuum.UTC().Format(time.RFC3339)
	}
	return fmt.Sprintf("Once its last dirty group ended the run put autovacuum back on `issues`; its `autovacuum_count` rose from %d to %d within %d ms, an autovacuum of it started %s (`last_autovacuum`), and %s. That autovacuum's own elapsed time is in its line of the PostgreSQL log (`log_autovacuum_min_duration` 0), in the Job's logs.",
		a.CountBefore, a.CountAfter, a.WaitedMs, started, after)
}

// writeSummary writes summary.json and report.md as the run stands after phase.
func (r *continuationCost) writeSummary(phase string) error {
	r.summary.Phase = phase
	b, err := json.MarshalIndent(r.summary, "", " ")
	if err != nil {
		return err
	}
	if err := r.writeOut("summary.json", func(w io.Writer) error { _, err := w.Write(append(b, '\n')); return err }); err != nil {
		return err
	}
	return r.writeOut("report.md", r.writeReport)
}

// writeReport writes report.md: the run's inputs and data, its waits for a quiet database, its
// readings of the pages of issues and the one autovacuum it waited for, each list's figures, the
// sizes, and the judge's verdict once it ran.
func (r *continuationCost) writeReport(w io.Writer) error {
	var b strings.Builder
	s := r.summary
	fmt.Fprintf(&b, "# The continuation cost run (dispatch://INFRA-7641), phase %s\n\n", s.Phase)
	fmt.Fprintf(&b, "Dispatch at %s, read as %s's personal agent token, one request at a time, limit %d; started %s.\n\n", s.BaseURL, s.Caller, continuationLimit, s.Started.Format(time.RFC3339))
	if s.Node != "" {
		fmt.Fprintf(&b, "The run's pod ran on the node `%s`.\n\n", s.Node)
	}
	if len(s.QuietWaits) > 0 {
		fmt.Fprintf(&b, "Each timed phase started once no backend of the database but the run's own was active in `pg_stat_activity` at reads %s apart, %d in a row before the first timed request and %d before each later phase; the run's waits together are bounded by %d s (-quiet-wait):\n\n",
			quietEvery, quietFirstReads, quietLaterReads, s.QuietWaitBoundSeconds)
		b.WriteString("| before | started | waited s | reads | quiet reads needed | outcome | the last active statements it saw (first 80 characters) |\n| --- | --- | ---: | ---: | ---: | --- | --- |\n")
		for _, w := range s.QuietWaits {
			outcome := "not quiet"
			if w.Quiet {
				outcome = "quiet"
			}
			fmt.Fprintf(&b, "| %s | %s | %.1f | %d | %d | %s | %s |\n", w.Phase, w.Started.Format(time.RFC3339), w.Seconds, w.Reads, w.Window, outcome,
				strings.ReplaceAll(w.lastSeen(), "|", `\|`))
		}
		var renewed []string
		for _, l := range s.Lists {
			renewed = append(renewed, l.Renewed...)
		}
		if len(renewed) > 0 {
			fmt.Fprintf(&b, "\nThe database went quiet too late in the life of the continuations these phases read, so they were made again before the phase was timed: %s.\n", strings.Join(renewed, ", "))
		}
		b.WriteString("\n")
	}
	for _, v := range s.IssuesVisibility {
		fmt.Fprintf(&b, "%s\n\n", v.line())
	}
	if a := s.IssuesAutovacuum; a != nil {
		fmt.Fprintf(&b, "%s\n\n", a.line())
	}
	b.WriteString("| list | SQL count | first page's total | last page's place | its chunk | pages walked | WAL bytes of the 200 first pages |\n| --- | ---: | ---: | ---: | ---: | ---: | ---: |\n")
	for _, l := range s.Lists {
		fmt.Fprintf(&b, "| `%s` | %d | %d | %d | %d | %d | %d |\n", l.Path, l.SQLTotal, l.FirstTotal, l.LastPlace, l.LastChunk, l.Pages, l.WALFirstPages)
	}
	if len(s.GroupWAL) > 0 {
		b.WriteString("\n| first-page group | WAL bytes of its 200 first pages |\n| --- | ---: |\n")
		for _, g := range s.GroupWAL {
			fmt.Fprintf(&b, "| `%s` | %d |\n", g.Phase, g.Bytes)
		}
	}
	b.WriteString("\nWhat the server's own executions of one second page and of one last page read of the continuation (rows: seq_tup_read + idx_tup_fetch; bytes: every block hit and read of the heap, its indexes, its TOAST table and the TOAST index, 8,192 bytes each):\n\n")
	b.WriteString("| list | page | header rows | header bytes | key rows | key bytes | rows | bytes |\n| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |\n")
	for _, l := range s.Lists {
		if l.Reads == nil {
			continue
		}
		for _, page := range []struct {
			name string
			read pageRead
		}{{"second", l.Reads.Second}, {"last", l.Reads.Last}} {
			fmt.Fprintf(&b, "| %s | %s | %d | %d | %d | %d | %d | %d |\n", l.Name, page.name, page.read.Header.Rows, page.read.Header.Bytes,
				page.read.Keys.Rows, page.read.Keys.Bytes, page.read.Total.Rows, page.read.Total.Bytes)
		}
	}
	if len(s.Filters) > 0 {
		b.WriteString("\nThe filtered groups' filters, their values chosen from the seeded database:\n\n")
		for _, f := range s.Filters {
			fmt.Fprintf(&b, "- `%s`: `%s`\n", f.Name, f.Query)
		}
	}
	if s.Limited != nil {
		fmt.Fprintf(&b, "\nThe limited caller %s may read %d issues and may not read %d.\n", s.Limited.Caller, s.Limited.Readable, s.Limited.Unreadable)
	}
	if len(s.FilteredGroups) > 0 {
		b.WriteString("\n| filtered group | caller | keys | keys without continuation=true | first pages | unanswered | made a continuation | relpages | relallvisible |\n| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |\n")
		for _, g := range s.FilteredGroups {
			plain := g.PlainUnread
			if g.PlainTotal != nil {
				plain = strconv.Itoa(*g.PlainTotal)
			}
			fmt.Fprintf(&b, "| `%s` | %s | %d | %s | %d | %d | %d | %d | %d |\n", g.Form, g.Caller, g.Keys, plain, g.Sent, g.Unanswered, g.Continuations, g.Pages.Pages, g.Pages.AllVisible)
		}
	}
	if s.Largest != nil {
		fmt.Fprintf(&b, "\nThe largest continuation: %d keys, %d bytes with its header and every column of its %d key rows, %d bytes of keys alone, its largest key row %d bytes.\n",
			s.Largest.Total, s.Largest.Bytes, s.Largest.KeyRows, s.Largest.KeyBytes, s.Largest.ChunkRowBytes)
	}
	if s.SizePeak != nil {
		fmt.Fprintf(&b, "\nThe tables' size at the peak (pg_total_relation_size, read after each %d requests): %d bytes, %d of %s and %d of %s, after %d requests.\n",
			continuationSizeEvery, s.SizePeak.Total, s.SizePeak.Header, headerTable, s.SizePeak.Keys, keysTable, s.SizePeak.Sent)
	}
	if len(s.IssueListTimes) > 0 {
		b.WriteString("\n`issue_list_times` beside `issues` (its size with its index and TOAST, pg_total_relation_size):\n\n| at | rows | issues | bytes | bytes per issue |\n| --- | ---: | ---: | ---: | ---: |\n")
		for _, t := range s.IssueListTimes {
			fmt.Fprintf(&b, "| %s | %d | %d | %d | %.1f |\n", t.At, t.Rows, t.Issues, t.Bytes, t.bytesPerIssue())
		}
	}
	if s.Judge != nil {
		b.WriteString("\n## The judge\n\n")
		if err := writeContinuationVerdict(&b, *s.Judge); err != nil {
			return err
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}
