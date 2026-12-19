package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/continuation"
)

// continuationTimed is what the timed phases of one list read of it: its total and the pages of
// its walk, the readings of pg_stat_wal before and after its first pages (zero where the phases
// read none), and the phases whose continuations were made again because the database went quiet
// too late in their life.
type continuationTimed struct {
	Total   int           `json:"total"`
	Pages   int           `json:"pages"`
	WAL     [2]walReading `json:"wal"`
	Renewed []string      `json:"renewed,omitempty"`
}

// continuationLatestStart is the latest a timed phase that reads a continuation made at made may
// start and still end inside its life: continuationPhaseReserve before it expires.
func continuationLatestStart(made time.Time) time.Time {
	return made.Add(continuation.Life - continuationPhaseReserve)
}

// quietAt waits through quiet before phase, where it is set, and answers when the database was
// found quiet; where it is not set, now.
func quietAt(ctx context.Context, quiet func(ctx context.Context, phase string) (time.Time, error), phase string) (time.Time, error) {
	if quiet == nil {
		return time.Now(), nil
	}
	return quiet(ctx, phase)
}

// timeContinuationList runs the timed phases of list, one request at a time (README.md, "The
// continuation cost run in a Job"): continuationRequests first pages with continuation=true (form
// first-<list>), the second pages their links name (second-<list>), a walk of a new continuation
// to its last page (walk-<list>, outside the nine groups), and that last page's link sent
// continuationRequests times (last-<list>), each later page inside the life of the continuation
// it reads, which the run refuses to cross. quiet, where set, waits before each of the three
// timed phases until the database is quiet (continuationCost.quiet) and answers when it found it
// so. pages, where set, runs right after the wait before the first pages, before the first
// request, with the phase's name (first-<list>; continuationCost.readIssuesPages). Where the wait
// is past the latest start of the continuations a phase reads (continuationLatestStart), they are
// made again outside the nine groups, continuationRequests first pages (fresh-first-<list>) for
// the second pages or a new walk for the last pages, and the database waited for again, so no
// phase reads an expired list; timed.Renewed names each phase they were made again for. wal, where
// set, reads pg_stat_wal before the first pages, once the database is quiet, and after them (after
// set), and timed.WAL holds the two readings. A first page that answers other than 200 with a link
// leaves no second page, and the judge counts its group short.
func timeContinuationList(ctx context.Context, c *continuationClient, list continuationList, wal func(ctx context.Context, at string, after bool) (walReading, error),
	quiet func(ctx context.Context, phase string) (time.Time, error), pages func(ctx context.Context, phase string) error) (continuationTimed, error) {
	var timed continuationTimed
	if _, err := quietAt(ctx, quiet, "first-"+list.Name); err != nil {
		return timed, err
	}
	if pages != nil {
		if err := pages(ctx, "first-"+list.Name); err != nil {
			return timed, err
		}
	}
	if wal != nil {
		var err error
		if timed.WAL[0], err = wal(ctx, "before-first-"+list.Name, false); err != nil {
			return timed, err
		}
	}
	continuations, err := c.firstPages(ctx, list, list.firstTarget(), "first-"+list.Name)
	if err != nil {
		return timed, err
	}
	if wal != nil {
		if timed.WAL[1], err = wal(ctx, "after-first-"+list.Name, true); err != nil {
			return timed, err
		}
	}
	for {
		at, err := quietAt(ctx, quiet, "second-"+list.Name)
		if err != nil {
			return timed, err
		}
		if at.Before(continuationLatestStart(continuations[0].at)) {
			break
		}
		timed.Renewed = append(timed.Renewed, "second-"+list.Name)
		fmt.Printf("continuation-cost: the database went quiet %s after the first continuation second-%s reads was made, past its latest start of %s: %d continuations are made again (fresh-first-%s)\n",
			at.Sub(continuations[0].at).Round(time.Second), list.Name, continuation.Life-continuationPhaseReserve, continuationRequests, list.Name)
		if continuations, err = c.firstPages(ctx, list, list.firstTarget(), "fresh-first-"+list.Name); err != nil {
			return timed, err
		}
	}
	for _, m := range continuations {
		if time.Since(m.at) >= continuation.Life {
			return timed, fmt.Errorf("the second pages of %s ran past the %s of the continuations they read", list.Path, continuation.Life)
		}
		if _, err := c.get(ctx, m.second, "second-"+list.Name); err != nil {
			return timed, err
		}
	}
	var walk continuationWalk
	var walkedAt time.Time
	for {
		walkedAt = time.Now()
		if walk, err = c.walk(ctx, list.firstTarget(), "walk-"+list.Name); err != nil {
			return timed, err
		}
		if walk.Last == "" {
			return timed, fmt.Errorf("%s fits one page of %d issues, so it has no later page to time", list.Path, continuationLimit)
		}
		if len(walk.Keys) != walk.Total {
			return timed, fmt.Errorf("the walk of %s read %d keys of a total of %d", list.Path, len(walk.Keys), walk.Total)
		}
		at, err := quietAt(ctx, quiet, "last-"+list.Name)
		if err != nil {
			return timed, err
		}
		if at.Before(continuationLatestStart(walkedAt)) {
			break
		}
		timed.Renewed = append(timed.Renewed, "last-"+list.Name)
		fmt.Printf("continuation-cost: the database went quiet %s after the walk last-%s reads was made, past its latest start of %s: the list is walked again\n",
			at.Sub(walkedAt).Round(time.Second), list.Name, continuation.Life-continuationPhaseReserve)
	}
	timed.Total, timed.Pages = walk.Total, walk.Pages
	for range continuationRequests {
		if time.Since(walkedAt) >= continuation.Life {
			return timed, fmt.Errorf("the last pages of %s ran past the %s of the continuation they read", list.Path, continuation.Life)
		}
		if _, err := c.get(ctx, walk.Last, "last-"+list.Name); err != nil {
			return timed, err
		}
	}
	return timed, nil
}

// continuationCostSummary is summary.json: the run's inputs, the node its pod ran on, the
// preflight's counts, the bound of the waits for a quiet database and each wait, the pages of
// issues at the start of each first-page phase and dirty group, the autovacuum of issues the run
// waited for, each list's figures, the sizes, and the judge's verdict once it ran. It is written
// again as each phase ends, after each wait and after each reading of issues' pages.
type continuationCostSummary struct {
	Phase                 string                     `json:"phase"`
	Started               time.Time                  `json:"started"`
	BaseURL               string                     `json:"base_url"`
	Caller                string                     `json:"caller"`
	Node                  string                     `json:"node,omitempty"`
	ExpectTotal           int                        `json:"expect_total,omitempty"`
	Projects              []continuationProjectCount `json:"projects"`
	QuietWaitBoundSeconds int64                      `json:"quiet_wait_bound_s"`
	QuietWaits            []quietWait                `json:"quiet_waits,omitempty"`
	IssuesVisibility      []issuesVisibility         `json:"issues_visibility,omitempty"`
	GroupWAL              []groupWAL                 `json:"first_page_group_wal,omitempty"`
	IssuesAutovacuum      *issuesAutovacuum          `json:"issues_autovacuum,omitempty"`
	Lists                 []continuationListSummary  `json:"lists"`
	Largest               *continuationSize          `json:"largest_continuation,omitempty"`
	SizePeak              *continuationSizes         `json:"tables_size_at_peak,omitempty"`
	Judge                 *continuationVerdict       `json:"judge,omitempty"`
}

// continuationListSummary is one list's figures: its SQL count and the first page's total, its
// walk, the place and chunk of its last page, the WAL bytes of its first pages, the timed phases
// whose continuations were made again (continuationTimed.Renewed), and what its second and last
// pages read of the continuation.
type continuationListSummary struct {
	continuationList
	SQLTotal        int           `json:"sql_total"`
	FirstTotal      int           `json:"first_page_total"`
	Pages           int           `json:"pages,omitempty"`
	LastPlace       int           `json:"last_page_place"`
	LastChunk       int           `json:"last_page_chunk"`
	WAL             []walReading  `json:"wal,omitempty"`
	WALFirstPages   int64         `json:"wal_bytes_first_pages,omitempty"`
	Renewed         []string      `json:"renewed,omitempty"`
	Reads           *pageReadPair `json:"reads,omitempty"`
	MeasuredWindows []string      `json:"measured_again,omitempty"`
}

// groupWAL is one first-page group outside a list's timed phases (its sort=rank group and its
// dirty group): the WAL it wrote, pg_stat_wal read before its first request and after its last,
// and how many of its first pages made a continuation, all of which the run's verdict requires
// (continuationVerdict.requireContinuations).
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

// continuationCost is one cost run: its client, its session on the database (continuationDB,
// through costDatabase), the gate that holds each timed phase until the database is quiet, the
// clock it waits on between two reads (sleep, time.Sleep), where it writes, and what it has read so
// far; summary holds its inputs, the measured caller among them.
type continuationCost struct {
	client  *continuationClient
	db      costDatabase
	gate    *quietGate
	sleep   func(time.Duration)
	out     string
	log     string
	project string
	summary continuationCostSummary
	sizes   []continuationSizes
	wal     []walReading
	reads   []counterReading
}

// continuationLastPlace is the place of the last page of a list of total at continuationLimit, and
// the chunk it lies in.
func continuationLastPlace(total int) (place, chunk int) {
	place = (total - 1) / continuationLimit * continuationLimit
	return place, place / continuation.ChunkSize
}

// preflight reads, before any timing, the issues of each project the caller sees by SQL and the
// caller's first page of each of the two lists without continuation, and stops unless the first
// page's total of each equals its SQL count, and, where expectTotal is set (the seed's corpus), the
// largest list's equals it. The project's list is project, or the largest project the caller sees.
// So a list of another size, whose last page lies in another chunk, is never timed.
func (r *continuationCost) preflight(ctx context.Context, expectTotal int) error {
	counts, err := r.db.visibleCounts(ctx, r.summary.Caller)
	if err != nil {
		return err
	}
	r.summary.Projects = counts
	if len(counts) == 0 {
		return fmt.Errorf("preflight: %s sees no project that holds an issue", r.summary.Caller)
	}
	all := 0
	for _, p := range counts {
		all += p.Issues
	}
	project := r.project
	if project == "" {
		project = counts[0].Key
	}
	i := slices.IndexFunc(counts, func(p continuationProjectCount) bool { return p.Key == project })
	if i < 0 {
		return fmt.Errorf("preflight: %s sees no issue of the project %s", r.summary.Caller, project)
	}
	r.summary.Lists = []continuationListSummary{
		{continuationList: continuationIssues, SQLTotal: all},
		{continuationList: newContinuationProjectList(project), SQLTotal: counts[i].Issues},
	}
	for i := range r.summary.Lists {
		list := &r.summary.Lists[i]
		page, err := r.client.get(ctx, list.Path+"?limit="+strconv.Itoa(continuationLimit), "preflight-"+list.Name)
		if err != nil {
			return fmt.Errorf("preflight: %w", err)
		}
		if page.Status != http.StatusOK {
			return fmt.Errorf("preflight: the first page of %s answered %s", list.Path, page.answer())
		}
		list.FirstTotal = page.Total
		list.LastPlace, list.LastChunk = continuationLastPlace(page.Total)
		if page.Total != list.SQLTotal {
			return fmt.Errorf("preflight: the first page of %s answers a total of %d, and SQL counts %d issues %s sees", list.Path, page.Total, list.SQLTotal, r.summary.Caller)
		}
	}
	if expectTotal > 0 && r.summary.Lists[0].FirstTotal != expectTotal {
		return fmt.Errorf("preflight: the first page of %s answers a total of %d, not the corpus's %d", continuationIssues.Path, r.summary.Lists[0].FirstTotal, expectTotal)
	}
	for _, list := range r.summary.Lists {
		fmt.Printf("continuation-cost: preflight: %s holds %d issues (SQL %d); its last page starts at place %d, in chunk %d\n",
			list.Path, list.FirstTotal, list.SQLTotal, list.LastPlace, list.LastChunk)
	}
	return nil
}

// readWAL reads pg_stat_wal at the label at, where after is set once the server's backends have
// flushed what they wrote (continuationSettle), keeps the reading in pg-stat-wal.tsv and answers it.
func (r *continuationCost) readWAL(ctx context.Context, at string, after bool) (walReading, error) {
	if after {
		r.sleep(continuationSettle)
	}
	reading, err := r.db.wal(ctx, at)
	if err != nil {
		return reading, err
	}
	r.wal = append(r.wal, reading)
	return reading, r.writeOut("pg-stat-wal.tsv", func(w io.Writer) error {
		b := bufio.NewWriter(w)
		_, _ = b.WriteString(strings.Join(walColumns, "\t") + "\n")
		for _, reading := range r.wal {
			fmt.Fprintf(b, "%s\t%d\t%d\t%d\n", reading.At, reading.WALRecords, reading.WALFPI, reading.WALBytes)
		}
		return b.Flush()
	})
}

// readSizes reads the tables' sizes after each continuationSizeEvery requests into sizes.tsv.
func (r *continuationCost) readSizes(ctx context.Context, sent int) error {
	if sent%continuationSizeEvery != 0 {
		return nil
	}
	s, err := r.db.sizes(ctx, sent)
	if err != nil {
		return err
	}
	r.sizes = append(r.sizes, s)
	if r.summary.SizePeak == nil || s.Total > r.summary.SizePeak.Total {
		peak := s
		r.summary.SizePeak = &peak
	}
	return r.writeOut("sizes.tsv", func(w io.Writer) error {
		b := bufio.NewWriter(w)
		_, _ = b.WriteString("sent\tissue_continuations_bytes\tissue_continuation_keys_bytes\ttotal_bytes\n")
		for _, s := range r.sizes {
			fmt.Fprintf(b, "%d\t%d\t%d\t%d\n", s.Sent, s.Header, s.Keys, s.Total)
		}
		return b.Flush()
	})
}

// writeOut writes a file of the run's directory through write, whole, by a rename.
func (r *continuationCost) writeOut(name string, write func(io.Writer) error) error {
	path := filepath.Join(r.out, name)
	f, err := os.CreateTemp(r.out, name+".*")
	if err != nil {
		return err
	}
	if err := write(f); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(f.Name())
		return fmt.Errorf("write %s: %w", path, err)
	}
	return os.Rename(f.Name(), path)
}

// settle reads the counters into w's phase until two reads continuationSettle apart agree, at
// most continuationSettleReads reads, and answers whether they settled.
func (r *continuationCost) settle(ctx context.Context, w *counterWindow, phase string) (bool, error) {
	var previous counterReading
	for read := 1; read <= continuationSettleReads; read++ {
		if read > 1 {
			r.sleep(continuationSettle)
		}
		reading, err := r.db.counters(ctx, w.Name, w.Try, phase, read, w.OpenedUs)
		if err != nil {
			return false, err
		}
		if phase == "before" {
			w.Before = append(w.Before, reading)
		} else {
			w.After = append(w.After, reading)
		}
		r.reads = append(r.reads, reading)
		if read > 1 && reading.sameCounters(previous) {
			return true, nil
		}
		previous = reading
	}
	return false, nil
}

// measureWindow measures the reads of the server's own executions of one request of target, sent
// as name (measure-second-<list> or measure-last-<list>), outside every timed sample: at the start
// of each try, before waiting for a maintenance pass to end, it vacuums and analyzes
// issue_continuations and issue_continuation_keys on the run's own database connection (outside any
// transaction block), so autovacuum and autoanalyze have nothing pending on the two tables and
// their counts are settled before the window opens; then right after a maintenance pass has ended
// (the boundary of its duty_passes row moved), a settled reading of the counters, the one request,
// and a settled reading after it. A failure of the vacuum ends the run as a harness failure naming
// it. A window that did not settle, or that counterWindow.measure says to measure again (a vacuum
// or an analyze ending in it still among them), is measured again, at most continuationTries times;
// every reading goes to table-counters.tsv.
func (r *continuationCost) measureWindow(ctx context.Context, name, target string) (pageRead, []string, error) {
	var again []string
	for try := 1; try <= continuationTries; try++ {
		if err := r.db.vacuum(ctx); err != nil {
			return pageRead{}, again, fmt.Errorf("%s try %d: vacuum %s and %s before the window: %w", name, try, headerTable, keysTable, err)
		}
		fmt.Printf("continuation-cost: %s try %d: vacuumed and analyzed %s and %s before the window\n", name, try, headerTable, keysTable)
		start, err := r.db.boundary(ctx)
		if err != nil {
			return pageRead{}, again, err
		}
		opened, deadline := start, time.Now().Add(continuationBoundaryWait)
		for opened == start {
			if time.Now().After(deadline) {
				return pageRead{}, again, fmt.Errorf("no maintenance pass ended within %s: the boundary of duty_passes' %s stayed %d", continuationBoundaryWait, continuationPassKey, start)
			}
			r.sleep(500 * time.Millisecond)
			if opened, err = r.db.boundary(ctx); err != nil {
				return pageRead{}, again, err
			}
		}
		w := counterWindow{Name: name, Try: try, OpenedUs: opened}
		settled, err := r.settle(ctx, &w, "before")
		if err != nil {
			return pageRead{}, again, err
		}
		if settled {
			page, err := r.client.get(ctx, target, name)
			if err != nil {
				return pageRead{}, again, err
			}
			if page.Status != http.StatusOK {
				return pageRead{}, again, fmt.Errorf("the measured request %s answered %s", name, page.answer())
			}
			if settled, err = r.settle(ctx, &w, "after"); err != nil {
				return pageRead{}, again, err
			}
		}
		if err := r.writeOut("table-counters.tsv", func(f io.Writer) error { return writeCounterReadings(f, r.reads, true) }); err != nil {
			return pageRead{}, again, err
		}
		if !settled {
			again = append(again, fmt.Sprintf("%s try %d: the counters did not settle in %d reads %s apart", name, try, continuationSettleReads, continuationSettle))
			continue
		}
		read, why, err := w.measure()
		if err != nil {
			return pageRead{}, again, err
		}
		if why == "" {
			return read, again, nil
		}
		again = append(again, fmt.Sprintf("%s try %d: %s", name, try, why))
		fmt.Printf("continuation-cost: %s try %d is measured again: %s\n", name, try, why)
	}
	return pageRead{}, again, fmt.Errorf("the window %s was measured %d times and none measured its request: %s", name, continuationTries, strings.Join(again, "; "))
}

// quiet waits through the run's gate before phase (quietGate.wait), then writes summary.json and
// report.md with the wait, one that reached the bound among them, and answers when it found the
// database quiet.
func (r *continuationCost) quiet(ctx context.Context, phase string) (time.Time, error) {
	at, err := r.gate.wait(ctx, phase)
	r.summary.QuietWaits = r.gate.waits
	if werr := r.writeSummary("quiet-" + phase); err == nil {
		err = werr
	}
	return at, err
}

// recordIssuesPages reads relpages and relallvisible of issues as they stand
// (continuationDB.issuesPages), keeps the reading under phase in summary.json (issues_visibility,
// one entry a phase) with the rows a dirty group updated (dirtied, 0 for no group), says so in one
// line, writes summary.json and report.md, and answers it. Dispatch's boot on the reset's copy of
// the seed updates every row of issues (its reconcile of task progress, `dispatch: reconciled
// issue task progress issues=178440`), and the autovacuum settings that the migration
// 20261204155007_issues_autovacuum gives issues keep the visibility map set between writes, so
// these readings say how much of the heap an index-only scan of issues finds all-visible at each
// phase.
func (r *continuationCost) recordIssuesPages(ctx context.Context, phase string, dirtied int64) (issuesVisibility, error) {
	pages, err := r.db.issuesPages(ctx)
	if err != nil {
		return issuesVisibility{}, fmt.Errorf("before %s: %w", phase, err)
	}
	reading := issuesVisibility{Phase: phase, relationVisibility: pages, RowsDirtied: dirtied}
	r.summary.IssuesVisibility = append(r.summary.IssuesVisibility, reading)
	fmt.Printf("continuation-cost: %s\n", reading.line())
	return reading, r.writeSummary("issues-pages-" + phase)
}

// readIssuesPages is the reading at the start of a first-page phase, right after its wait for a
// quiet database and before its first request (timeContinuationList's pages).
func (r *continuationCost) readIssuesPages(ctx context.Context, phase string) error {
	_, err := r.recordIssuesPages(ctx, phase, 0)
	return err
}

// issuesStatement runs statement, one of the statements on issues, and answers the rows it
// affected; an error names the statement, its whitespace folded.
func (r *continuationCost) issuesStatement(ctx context.Context, statement string) (int64, error) {
	rows, err := r.db.execIssues(ctx, statement)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", strings.Join(strings.Fields(statement), " "), err)
	}
	return rows, nil
}

// dirtyShareError answers the harness failure of a dirty group whose update dirtied a share of
// issues' pages outside dirtyShareMinPercent to dirtyShareMaxPercent of relpages (dirtied, the rows
// it updated, one on each page it dirtied), or whose reading of issues' pages, dirty, then holds
// fewer than dirtyShareMinPercent of relpages not all-visible, naming the shares, the bounds and,
// where start (the reading at the start of the list's first-page phase) is set, its share; nil
// otherwise. A page an append wrote since the last autovacuum of issues stays not all-visible
// beside the pages the group dirties, so the share after the group is at least a tenth but can be
// more: the group judges what it dirtied, not the state it found.
func dirtyShareError(phase string, dirty issuesVisibility, start *issuesVisibility) error {
	at := ""
	if start != nil {
		at = fmt.Sprintf("; at the start of %s it was %s", start.Phase, start.share())
	}
	dirtied := dirty.RowsDirtied
	if dirty.Pages == 0 || dirtied*100 < dirty.Pages*dirtyShareMinPercent || dirtied*100 > dirty.Pages*dirtyShareMaxPercent {
		return fmt.Errorf("before %s: the group dirtied %d of the %d pages of issues, outside the %d%% to %d%% the group needs (%s not all-visible after it%s)",
			phase, dirtied, dirty.Pages, dirtyShareMinPercent, dirtyShareMaxPercent, dirty.share(), at)
	}
	if dirty.notAllVisible()*100 < dirty.Pages*dirtyShareMinPercent {
		return fmt.Errorf("before %s: %s of the pages of issues are not all-visible once a tenth of them are dirtied, under the %d%% the group needs%s",
			phase, dirty.share(), dirtyShareMinPercent, at)
	}
	return nil
}

// dirtyFirstPages is the body of a dirty group: it turns autovacuum off on issues, dirties a tenth
// of its heap's pages (continuationDirtyStatement), analyzes it, reads and keeps the pages
// (recordIssuesPages) and refuses a group that dirtied outside 9% to 12% of them or left under 9%
// not all-visible (dirtyShareError), waits through the gate (a later window, since the run has made
// its first), and sends continuationRequests first pages of list as phase. It puts nothing back:
// dirtyGroup does.
func (r *continuationCost) dirtyFirstPages(ctx context.Context, list continuationList, phase string) error {
	if _, err := r.issuesStatement(ctx, continuationAutovacuumOffStatement); err != nil {
		return err
	}
	dirtied, err := r.issuesStatement(ctx, continuationDirtyStatement)
	if err != nil {
		return err
	}
	if _, err := r.issuesStatement(ctx, continuationAnalyzeIssuesStatement); err != nil {
		return err
	}
	dirty, err := r.recordIssuesPages(ctx, phase, dirtied)
	if err != nil {
		return err
	}
	var start *issuesVisibility
	if i := slices.IndexFunc(r.summary.IssuesVisibility, func(v issuesVisibility) bool { return v.Phase == "first-"+list.Name }); i >= 0 {
		start = &r.summary.IssuesVisibility[i]
	}
	if err := dirtyShareError(phase, dirty, start); err != nil {
		return err
	}
	if _, err := r.quiet(ctx, phase); err != nil {
		return err
	}
	return r.groupFirstPages(ctx, list, list.firstTarget(), phase)
}

// rankFirstPages sends continuationRequests first pages of list with continuation=true in the one
// board order (rankFirstTarget, form first-<list>-rank) once the database is quiet, with a reading
// of the pages of issues at its start (readIssuesPages): each keeps the list in that order, which
// the judge holds to the same read limits as the other groups.
func (r *continuationCost) rankFirstPages(ctx context.Context, list continuationList) error {
	phase := "first-" + list.Name + continuationRankSuffix
	if _, err := r.quiet(ctx, phase); err != nil {
		return err
	}
	if err := r.readIssuesPages(ctx, phase); err != nil {
		return err
	}
	return r.groupFirstPages(ctx, list, list.rankFirstTarget(), phase)
}

// groupFirstPages sends continuationRequests first pages of list to target as phase, between two
// readings of pg_stat_wal (readWAL), and keeps under phase in summary.json (first_page_group_wal)
// the WAL the group wrote, as a list's timed phases keep their first pages', and how many of its
// first pages made a continuation.
func (r *continuationCost) groupFirstPages(ctx context.Context, list continuationList, target, phase string) error {
	before, err := r.readWAL(ctx, "before-"+phase, false)
	if err != nil {
		return err
	}
	made, err := r.client.firstPages(ctx, list, target, phase)
	if err != nil {
		return err
	}
	after, err := r.readWAL(ctx, "after-"+phase, true)
	if err != nil {
		return err
	}
	r.summary.GroupWAL = append(r.summary.GroupWAL, groupWAL{Phase: phase, Before: before, After: after, Bytes: walBytesBetween(before, after), Made: len(made)})
	return r.writeSummary("wal-" + phase)
}

// dirtyGroup runs one more first-page group of list, form first-<list>-dirty10, once a tenth of
// the pages of issues' heap are dirtied and with no vacuum (dirtyFirstPages), the judge holding it
// to the limits of the other first-page groups: the state production's writes leave between two
// autovacuums (dispatch://INFRA-7641, the architect's decision of its comment
// c666a1fd-313c-4aae-ab6a-c69552c47290). It turns autovacuum off on issues alone for the group's
// span and puts it back as the migration set it afterwards (continuationAutovacuumResetStatement),
// also where the group failed, on a context that stays uncancelled. With last set, the run's last
// group, it sets log_autovacuum_min_duration to 0 on issues before the reset and, once autovacuum
// is back, waits for one autovacuum of issues from the dirty state (waitAutovacuum), taking the
// setting off again at the end.
func (r *continuationCost) dirtyGroup(ctx context.Context, list continuationList, last bool) error {
	phase := "first-" + list.Name + continuationDirtySuffix
	var before autovacuumReading
	logged := false
	err := r.dirtyFirstPages(ctx, list, phase)
	if err == nil && last {
		logged = true
		if _, err = r.issuesStatement(ctx, continuationLogAutovacuumStatement); err == nil {
			if before, err = r.db.autovacuum(ctx); err != nil {
				err = fmt.Errorf("before the reset of autovacuum on issues: %w", err)
			}
		}
	}
	if _, rerr := r.issuesStatement(context.WithoutCancel(ctx), continuationAutovacuumResetStatement); rerr != nil {
		err = errors.Join(err, rerr)
	}
	if err == nil && last {
		err = r.waitAutovacuum(ctx, before)
	}
	if logged {
		if _, rerr := r.issuesStatement(context.WithoutCancel(ctx), continuationLogAutovacuumResetStatement); rerr != nil {
			err = errors.Join(err, rerr)
		}
	}
	return err
}

// waitAutovacuum waits, once autovacuum is back on issues, until its autovacuum_count rises above
// before's, reading it every continuationAutovacuumEvery and at most continuationAutovacuumWait
// from the first read, on the gate's clock. It keeps in summary.json (issues_autovacuum) and
// report.md how long it waited, the time the autovacuum started (last_autovacuum) and issues'
// pages after the wait; the autovacuum's own elapsed time is in the PostgreSQL log, where
// log_autovacuum_min_duration 0 has it written. A wait that reaches its bound is recorded as a
// timeout, not as a failure; a read that fails is one.
func (r *continuationCost) waitAutovacuum(ctx context.Context, before autovacuumReading) error {
	start := r.gate.now()
	result := issuesAutovacuum{CountBefore: before.Count}
	for {
		reading, err := r.db.autovacuum(ctx)
		if err != nil {
			return fmt.Errorf("wait for an autovacuum of issues: %w", err)
		}
		took := r.gate.now().Sub(start)
		result.WaitedMs, result.CountAfter = took.Milliseconds(), reading.Count
		if reading.Count > before.Count {
			result.LastAutovacuum = reading.Last
			break
		}
		if took >= continuationAutovacuumWait {
			result.TimedOut = true
			break
		}
		if !r.gate.sleep(ctx, continuationAutovacuumEvery) {
			return ctx.Err()
		}
	}
	after, err := r.db.issuesPages(ctx)
	if err != nil {
		return fmt.Errorf("after the wait for an autovacuum of issues: %w", err)
	}
	result.After = after
	r.summary.IssuesAutovacuum = &result
	fmt.Printf("continuation-cost: %s\n", result.line())
	return r.writeSummary("autovacuum-issues")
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
	if s.Largest != nil {
		fmt.Fprintf(&b, "\nThe largest continuation: %d keys, %d bytes with its header and every column of its %d key rows, %d bytes of keys alone, its largest key row %d bytes.\n",
			s.Largest.Total, s.Largest.Bytes, s.Largest.KeyRows, s.Largest.KeyBytes, s.Largest.ChunkRowBytes)
	}
	if s.SizePeak != nil {
		fmt.Fprintf(&b, "\nThe tables' size at the peak (pg_total_relation_size, read after each %d requests): %d bytes, %d of %s and %d of %s, after %d requests.\n",
			continuationSizeEvery, s.SizePeak.Total, s.SizePeak.Header, headerTable, s.SizePeak.Keys, keysTable, s.SizePeak.Sent)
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

// run is the cost run (README.md, "The continuation cost run in a Job"): the preflight; for the
// largest list and then the project's list, its timed phases, each after a wait for a quiet
// database (quiet) and the first of them after a reading of the pages of issues
// (readIssuesPages), the largest list's rank group (rankFirstPages) and the list's dirty group
// (dirtyGroup), the last list's followed by the wait for one autovacuum of issues; only then, for
// each list in the same order, the measurements of its pages' reads, whose windows vacuum the
// continuation tables (measureWindow), so no manual VACUUM of any table comes before a timed phase
// or a dirty group; and the judge.
func (r *continuationCost) run(ctx context.Context, expectTotal int) error {
	if err := r.preflight(ctx, expectTotal); err != nil {
		return err
	}
	if err := r.writeSummary("preflight"); err != nil {
		return err
	}
	r.client.afterEach = r.readSizes
	for i := range r.summary.Lists {
		list := &r.summary.Lists[i]
		timed, err := timeContinuationList(ctx, r.client, list.continuationList, r.readWAL, r.quiet, r.readIssuesPages)
		if err != nil {
			return err
		}
		list.Pages = timed.Pages
		list.WAL = timed.WAL[:]
		list.WALFirstPages = walBytesBetween(timed.WAL[0], timed.WAL[1])
		list.Renewed = timed.Renewed
		if timed.Total != list.FirstTotal {
			return fmt.Errorf("the walk of %s read a total of %d, where the preflight read %d", list.Path, timed.Total, list.FirstTotal)
		}
		if err := r.writeSummary("timed-" + list.Name); err != nil {
			return err
		}
		if list.Name == continuationIssues.Name {
			if err := r.rankFirstPages(ctx, list.continuationList); err != nil {
				return err
			}
		}
		if err := r.dirtyGroup(ctx, list.continuationList, i == len(r.summary.Lists)-1); err != nil {
			return err
		}
		if list.Name == continuationIssues.Name {
			largest, err := r.db.largest(ctx)
			if err != nil {
				return err
			}
			r.summary.Largest = &largest
		}
	}
	for i := range r.summary.Lists {
		list := &r.summary.Lists[i]
		// A new continuation for the measurements, walked to its end, so each window reads a live
		// one well inside its life.
		walk, err := r.client.walk(ctx, list.firstTarget(), "measure-walk-"+list.Name)
		if err != nil {
			return err
		}
		second, againSecond, err := r.measureWindow(ctx, "measure-second-"+list.Name, walk.Second)
		if err != nil {
			return err
		}
		last, againLast, err := r.measureWindow(ctx, "measure-last-"+list.Name, walk.Last)
		if err != nil {
			return err
		}
		list.Reads = &pageReadPair{Second: second, Last: last}
		list.MeasuredWindows = slices.Concat(againSecond, againLast)
		if err := r.writeSummary("measured-" + list.Name); err != nil {
			return err
		}
	}
	r.client.afterEach = nil
	lines, err := readContinuationLog(r.log)
	if err != nil {
		return err
	}
	verdict, err := judgeContinuationLines(lines, continuationByForm)
	if err != nil {
		return err
	}
	growth, err := judgeContinuationGrowth(counterWindows(r.reads), r.summary.Largest.ChunkRowBytes)
	if err != nil {
		return err
	}
	verdict.addGrowth(growth)
	verdict.requireContinuations(r.summary.GroupWAL)
	r.summary.Judge = &verdict
	if err := r.writeSummary("judged"); err != nil {
		return err
	}
	return writeContinuationVerdict(os.Stdout, verdict)
}

// loopbackBase is raw, a base URL, unless its host is not this machine's loopback: the cost run
// writes a continuation with each of its 400 and more first pages and reads the database's
// counters, so it runs only against a Dispatch it started, never a deployment.
func loopbackBase(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("-url %q is no http(s) base URL", raw)
	}
	if host := u.Hostname(); host != "localhost" {
		if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
			return "", fmt.Errorf("-url %q is not on this machine: the cost run times only a Dispatch it started on loopback", raw)
		}
	}
	return strings.TrimRight(raw, "/"), nil
}

// readRequiredCredentials reads creds in their order through readCredentials, the one reader of a
// credential file, refusing first a credential whose file flag names no file: these commands take
// each credential from its file alone, where readCredentials leaves such a credential to its value
// form.
func readRequiredCredentials(creds ...credentialFile) error {
	for _, c := range creds {
		if c.path == "" {
			return fmt.Errorf("%s names no file", c.fileFlag)
		}
		if err := readCredentials(c); err != nil {
			return err
		}
	}
	return nil
}

// runContinuationCost is `loadgen continuation-cost` (README.md, "The continuation cost run in a
// Job"): the preflight; the timed phases of the largest list and then of the project's list, each
// held until the database is quiet (quietGate), with a reading of the pages of issues at each
// first-page phase, the largest list's first pages in the one board order after its phases
// (rankFirstPages) and a dirty group of first pages after each list's phases (dirtyGroup of
// continuationCost), the wait for one autovacuum of issues after the last; then the measurements
// of each list; and the judge over the server's access log. It exits non-zero on a failed verdict,
// after it printed the verdict's last line, and on any harness failure, a database that did not go
// quiet within -quiet-wait and a dirty group whose share of pages not all-visible lay outside its
// bounds among them, with no such line.
func runContinuationCost(args []string) error {
	fs := flag.NewFlagSet("continuation-cost", flag.ExitOnError)
	base := fs.String("url", "", "Dispatch's base URL on this machine's loopback: the stack's, or the Job's own server's")
	pgFile := fs.String("pg-file", "", "file holding the direct Postgres URL of the database Dispatch serves, read as its owner")
	tokenFile := fs.String("token-file", "", "file holding the measured caller's bearer, a personal agent token")
	caller := fs.String("caller", "", "the measured caller's login, under whose access SQL counts each list")
	project := fs.String("project", "", "the project of the project's list (default: the largest project the caller sees, by SQL)")
	expectTotal := fs.Int("expect-total", 0, "with a value, the first page's total of GET /api/v2/issues must be exactly it (the seed's corpus) before any timing")
	logPath := fs.String("log", "", "Dispatch's access log, which the judge reads once the timed phases are done")
	out := fs.String("out", "", "the directory of summary.json, report.md, table-counters.tsv, pg-stat-wal.tsv and sizes.tsv")
	quietWait := fs.Duration("quiet-wait", defaultQuietWait, "the most the run waits, over all its waits together, for the database to be quiet before its timed phases; a database still busy after it ends the run with no timing")
	node := fs.String("node", "", "the node the run's pod runs on (the Job's spec.nodeName), which summary.json and report.md name")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *caller == "" || *logPath == "" || *out == "" {
		return errors.New("continuation-cost takes -url, -pg-file, -token-file, -caller, -log and -out")
	}
	if *quietWait < quietFirstReads*quietEvery {
		return fmt.Errorf("-quiet-wait %s is shorter than the first wait's %d reads %s apart", *quietWait, quietFirstReads, quietEvery)
	}
	baseURL, err := loopbackBase(*base)
	if err != nil {
		return err
	}
	var pg, token string
	if err := readRequiredCredentials(
		credentialFile{"-pg", "-pg-file", *pgFile, &pg},
		credentialFile{"-token", "-token-file", *tokenFile, &token},
	); err != nil {
		return err
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, pg)
	if err != nil {
		return errors.New("connect to the Postgres -pg-file names: the URL or the server refused it")
	}
	defer func() { _ = conn.Close(context.Background()) }()
	db := continuationDB{conn: conn}
	cost := &continuationCost{
		client: newContinuationClient(baseURL, token), db: db, sleep: time.Sleep, out: *out, log: *logPath, project: *project,
		gate: &quietGate{
			read: db.active, now: time.Now, out: os.Stdout, bound: *quietWait,
			sleep: func(ctx context.Context, d time.Duration) bool { return sleepUntil(ctx, time.Now().Add(d)) },
		},
		summary: continuationCostSummary{Started: time.Now().UTC(), BaseURL: baseURL, Caller: *caller, Node: *node, ExpectTotal: *expectTotal,
			QuietWaitBoundSeconds: int64(*quietWait / time.Second)},
	}
	if err := cost.run(ctx, *expectTotal); err != nil {
		return err
	}
	if !cost.summary.Judge.Passed {
		return errContinuationVerdict
	}
	return nil
}
