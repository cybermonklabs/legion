package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/continuation"
)

type continuationTimed struct {
	Pages   int                      `json:"pages"`
	WAL     [2]walReading            `json:"wal"`
	Made    int                      `json:"continuations_made"`
	Renewed []string                 `json:"renewed,omitempty"`
	Checks  []*continuationPageCheck `json:"checks"`
}

func continuationLatestStart(made time.Time) time.Time {
	return made.Add(continuation.Life - continuationPhaseReserve)
}

func quietAt(ctx context.Context, quiet func(ctx context.Context, phase string) (time.Time, error), phase string) (time.Time, error) {
	if quiet == nil {
		return time.Now(), nil
	}
	return quiet(ctx, phase)
}

func timeContinuationList(ctx context.Context, c *continuationClient, list continuationList, wal func(ctx context.Context, at string, after bool) (walReading, error),
	quiet func(ctx context.Context, phase string) (time.Time, error), pages func(ctx context.Context, phase string) error) (continuationTimed, error) {
	var timed continuationTimed
	lastPlace, _ := continuationLastPlace(list.FirstTotal)
	first, fresh := list.checkPages("first-"+list.Name, 0), list.checkPages("fresh-first-"+list.Name, 0)
	second, last := list.checkPages("second-"+list.Name, continuationLimit), list.checkPages("last-"+list.Name, lastPlace)
	timed.Checks = []*continuationPageCheck{&first, &fresh, &second, &last}
	if list.FirstTotal <= continuationLimit {
		return timed, fmt.Errorf("%s fits one page of %d issues, so it has no later page to time", list.Path, continuationLimit)
	}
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
	continuations, err := c.firstPages(ctx, list, list.firstTarget(), &first)
	if err != nil {
		return timed, err
	}
	timed.Made = len(continuations)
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
		if continuations, err = c.firstPages(ctx, list, list.firstTarget(), &fresh); err != nil {
			return timed, err
		}
	}
	for _, m := range continuations {
		if time.Since(m.at) >= continuation.Life {
			return timed, fmt.Errorf("the second pages of %s ran past the %s of the continuations they read", list.Path, continuation.Life)
		}
		page, err := c.get(ctx, m.second, second.Form)
		if err != nil {
			return timed, err
		}
		second.read(page)
	}
	var walk continuationWalk
	var walkedAt time.Time
	for {
		walkedAt = time.Now()
		if walk, err = c.walk(ctx, list.firstTarget(), "walk-"+list.Name, continuationLimit, list.FirstTotal); err != nil {
			return timed, err
		}
		if err := walk.complete("walk-"+list.Name, list.FirstTotal); err != nil {
			return timed, err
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
	timed.Pages = walk.Pages
	for range continuationRequests {
		if time.Since(walkedAt) >= continuation.Life {
			return timed, fmt.Errorf("the last pages of %s ran past the %s of the continuation they read", list.Path, continuation.Life)
		}
		page, err := c.get(ctx, walk.Last, last.Form)
		if err != nil {
			return timed, err
		}
		last.read(page)
	}
	return timed, nil
}

func (r *continuationCost) recordTimed(list *continuationListSummary, timed continuationTimed) error {
	list.Pages = timed.Pages
	list.WAL = timed.WAL[:]
	list.WALFirstPages = walBytesBetween(timed.WAL[0], timed.WAL[1])
	list.Made = timed.Made
	list.Renewed = timed.Renewed
	return r.writeSummary("timed-" + list.Name)
}

type continuationCost struct {
	client      *continuationClient
	limited     *continuationClient
	db          costDatabase
	gate        *quietGate
	sleep       func(time.Duration)
	out         string
	log         string
	pgLogDir    string
	checkpoints *checkpointPoll
	project     string
	titleWord   string
	summary     continuationCostSummary
	plans       []filteredPlan
	sizes       []continuationSizes
	wal         []walReading
	reads       []counterReading
	requests    int
}

func continuationLastPlace(total int) (place, chunk int) {
	place = (total - 1) / continuationLimit * continuationLimit
	return place, place / continuation.ChunkSize
}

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
	i := slices.IndexFunc(counts, func(p continuationProjectCount) bool { return p.Key == r.project })
	if i < 0 {
		return fmt.Errorf("preflight: %s sees no issue of the project %s", r.summary.Caller, r.project)
	}
	r.summary.Lists = []continuationListSummary{
		{continuationList: continuationIssues, SQLTotal: all},
		{continuationList: newContinuationProjectList(r.project), SQLTotal: counts[i].Issues},
	}
	for i := range r.summary.Lists {
		list := &r.summary.Lists[i]
		form := "preflight-" + list.Name
		page, err := r.client.get(ctx, list.Path+"?limit="+strconv.Itoa(continuationLimit), form)
		if err != nil {
			return fmt.Errorf("preflight: %w", err)
		}
		if page.Status != http.StatusOK {
			return fmt.Errorf("preflight: the first page of %s answered %s", list.Path, page.answer())
		}
		if err := newContinuationPageCheck(form, 0, continuationLimit, list.SQLTotal).hold(page); err != nil {
			return fmt.Errorf("preflight: SQL counts %d issues of %s that %s sees: %w", list.SQLTotal, list.Path, r.summary.Caller, err)
		}
		list.FirstTotal = page.Total
		list.LastPlace, list.LastChunk = continuationLastPlace(page.Total)
	}
	if expectTotal > 0 && r.summary.Lists[0].FirstTotal != expectTotal {
		return fmt.Errorf("preflight: the first page of %s answers a total of %d, not the corpus's %d", continuationIssues.Path, r.summary.Lists[0].FirstTotal, expectTotal)
	}
	for _, list := range r.summary.Lists {
		fmt.Printf("continuation-cost: preflight: %s holds %d issues (SQL %d); its last page starts at place %d, in chunk %d\n",
			list.Path, list.FirstTotal, list.SQLTotal, list.LastPlace, list.LastChunk)
	}
	return r.readIssueListTimes(ctx, "at the preflight")
}

func (r *continuationCost) readIssueListTimes(ctx context.Context, at string) error {
	t, err := r.db.issueListTimes(ctx, at)
	if err != nil {
		return err
	}
	r.summary.IssueListTimes = append(r.summary.IssueListTimes, t)
	fmt.Printf("continuation-cost: issue_list_times %s: %d rows for %d issues, %d bytes, %.1f bytes per issue\n", at, t.Rows, t.Issues, t.Bytes, t.bytesPerIssue())
	return nil
}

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

func (r *continuationCost) readSizes(ctx context.Context) error {
	r.requests++
	if r.requests%continuationSizeEvery != 0 {
		return nil
	}
	s, err := r.db.sizes(ctx, r.requests)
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

func (r *continuationCost) measureWindow(ctx context.Context, check continuationPageCheck, target string) (read pageRead, again []string, err error) {
	name := check.Form
	defer func() {
		if resetErr := r.restore(ctx, continuationTablesAutovacuumResetStatement); resetErr != nil {
			read, err = pageRead{}, errors.Join(err, fmt.Errorf("%s: put autovacuum back on %s and %s after the window: %w", name, headerTable, keysTable, resetErr))
		}
	}()
	if _, err := r.statement(ctx, continuationTablesAutovacuumOffStatement); err != nil {
		return pageRead{}, nil, fmt.Errorf("%s: turn autovacuum off on %s and %s for the window: %w", name, headerTable, keysTable, err)
	}
	fmt.Printf("continuation-cost: %s: autovacuum off on %s and %s for the window\n", name, headerTable, keysTable)
	return r.measureTries(ctx, check, target)
}

func (r *continuationCost) measureTries(ctx context.Context, check continuationPageCheck, target string) (pageRead, []string, error) {
	name := check.Form
	var again []string
	for try := 1; try <= continuationTries; try++ {
		if _, err := r.statement(ctx, continuationVacuumStatement); err != nil {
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
				return pageRead{}, again, &wrongListError{fmt.Sprintf("the measured request %s answered %s", name, page.answer())}
			}
			if err := check.hold(page); err != nil {
				return pageRead{}, again, err
			}
			if settled, err = r.settle(ctx, &w, "after"); err != nil {
				return pageRead{}, again, err
			}
		}
		if err := r.writeOut("table-counters.tsv", func(f io.Writer) error { return writeCounterReadings(f, r.reads) }); err != nil {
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

func (r *continuationCost) quiet(ctx context.Context, phase string) (time.Time, error) {
	at, err := r.gate.wait(ctx, phase)
	r.summary.QuietWaits = r.gate.waits
	if werr := r.writeSummary("quiet-" + phase); err == nil {
		err = werr
	}
	return at, err
}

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

func (r *continuationCost) readIssuesPages(ctx context.Context, phase string) error {
	_, err := r.recordIssuesPages(ctx, phase, 0)
	return err
}

func (r *continuationCost) statement(ctx context.Context, statement string) (int64, error) {
	rows, err := r.db.exec(ctx, statement)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", strings.Join(strings.Fields(statement), " "), err)
	}
	return rows, nil
}

func (r *continuationCost) restore(ctx context.Context, statement string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := r.db.restore(ctx, statement); err != nil {
		return fmt.Errorf("restore %s: %w", strings.Join(strings.Fields(statement), " "), err)
	}
	return nil
}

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

func (r *continuationCost) dirtyIssues(ctx context.Context, phase string, start *issuesVisibility) error {
	if _, err := r.statement(ctx, continuationAutovacuumOffStatement); err != nil {
		return err
	}
	dirtied, err := r.statement(ctx, continuationDirtyStatement)
	if err != nil {
		return err
	}
	if _, err := r.statement(ctx, continuationAnalyzeIssuesStatement); err != nil {
		return err
	}
	dirty, err := r.recordIssuesPages(ctx, phase, dirtied)
	if err != nil {
		return err
	}
	return dirtyShareError(phase, dirty, start)
}

func (r *continuationCost) dirtyFirstPages(ctx context.Context, list continuationList, phase string) error {
	var start *issuesVisibility
	if i := slices.IndexFunc(r.summary.IssuesVisibility, func(v issuesVisibility) bool { return v.Phase == "first-"+list.Name }); i >= 0 {
		start = &r.summary.IssuesVisibility[i]
	}
	if err := r.dirtyIssues(ctx, phase, start); err != nil {
		return err
	}
	if _, err := r.quiet(ctx, phase); err != nil {
		return err
	}
	return r.groupFirstPages(ctx, list, list.firstTarget(), phase)
}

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

func (r *continuationCost) groupFirstPages(ctx context.Context, list continuationList, target, phase string) error {
	before, err := r.readWAL(ctx, "before-"+phase, false)
	if err != nil {
		return err
	}
	check := list.checkPages(phase, 0)
	made, err := r.client.firstPages(ctx, list, target, &check)
	r.summary.addWrongPages(&check)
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

func (r *continuationCost) dirtyGroup(ctx context.Context, list continuationList, last bool) error {
	phase := "first-" + list.Name + continuationDirtySuffix
	var before autovacuumReading
	logged := false
	err := r.dirtyFirstPages(ctx, list, phase)
	if err == nil && last {
		logged = true
		if _, err = r.statement(ctx, continuationLogAutovacuumStatement); err == nil {
			if before, err = r.db.autovacuum(ctx); err != nil {
				err = fmt.Errorf("before the reset of autovacuum on issues: %w", err)
			}
		}
	}
	if rerr := r.restore(ctx, continuationAutovacuumResetStatement); rerr != nil {
		err = errors.Join(err, rerr)
	}
	if err == nil && last {
		err = r.waitAutovacuum(ctx, before)
	}
	if logged {
		if rerr := r.restore(ctx, continuationLogAutovacuumResetStatement); rerr != nil {
			err = errors.Join(err, rerr)
		}
	}
	return err
}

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

func (r *continuationCost) planGroups(ctx context.Context) error {
	if err := r.requireLZ4Keys(ctx); err != nil {
		return fmt.Errorf("preflight: %w", err)
	}
	if err := r.planFilteredGroups(ctx); err != nil {
		return fmt.Errorf("preflight: %w", err)
	}
	counted := r.countFilteredGroups(ctx)
	if err := r.writeSummary("counted"); err != nil {
		return errors.Join(counted, err)
	}
	if counted != nil {
		return fmt.Errorf("preflight: %w", counted)
	}
	return nil
}

func (r *continuationCost) run(ctx context.Context, expectTotal int) error {
	err := r.measure(ctx, expectTotal)
	var wrong *wrongListError
	if !errors.As(err, &wrong) {
		return err
	}
	verdict := continuationVerdict{Failures: []string{"the run ended at a list that is not whole: " + strings.ReplaceAll(err.Error(), "\n", "; ")}}
	verdict.requirePages(r.summary.WrongPages)
	return r.give(verdict)
}

func (r *continuationCost) give(verdict continuationVerdict) error {
	r.summary.Judge = &verdict
	if err := r.writeSummary("judged"); err != nil {
		return err
	}
	if err := writeContinuationVerdict(os.Stdout, verdict); err != nil {
		return err
	}
	if !verdict.Passed {
		return errContinuationVerdict
	}
	return nil
}

func (r *continuationCost) measure(ctx context.Context, expectTotal int) error {
	var stopPoll func() (checkpointsPolled, error)
	if r.checkpoints != nil {
		var cancelAndWait func()
		stopPoll, cancelAndWait = r.startCheckpointPoll(ctx)
		defer cancelAndWait()
	}
	if err := r.preflight(ctx, expectTotal); err != nil {
		return err
	}
	if err := r.writeSummary("preflight"); err != nil {
		return err
	}
	if err := r.planGroups(ctx); err != nil {
		return err
	}
	r.client.afterEach = r.readSizes
	if r.limited != nil {
		r.limited.afterEach = r.readSizes
	}
	defer func() {
		r.client.afterEach = nil
		if r.limited != nil {
			r.limited.afterEach = nil
		}
	}()
	for i := range r.summary.Lists {
		list := &r.summary.Lists[i]
		timed, err := timeContinuationList(ctx, r.client, list.continuationList, r.readWAL, r.quiet, r.readIssuesPages)
		r.summary.addWrongPages(timed.Checks...)
		if err != nil {
			return err
		}
		if err := r.recordTimed(list, timed); err != nil {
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
	if err := r.filteredGroups(ctx); err != nil {
		return err
	}
	if err := r.windowDirtyGroups(ctx); err != nil {
		return err
	}
	for i := range r.summary.Lists {
		list := &r.summary.Lists[i]
		walk, err := r.client.walk(ctx, list.firstTarget(), "measure-walk-"+list.Name, continuationLimit, list.FirstTotal)
		if err != nil {
			return err
		}
		if err := walk.complete("measure-walk-"+list.Name, list.FirstTotal); err != nil {
			return err
		}
		second, againSecond, err := r.measureWindow(ctx, list.checkPages("measure-second-"+list.Name, continuationLimit), walk.Second)
		if err != nil {
			return err
		}
		last, againLast, err := r.measureWindow(ctx, list.checkPages("measure-last-"+list.Name, list.LastPlace), walk.Last)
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
	if err := r.readIssueListTimes(ctx, "after the measurements"); err != nil {
		return err
	}
	lines, err := readContinuationLog(r.log)
	if err != nil {
		return err
	}
	verdict := judgeContinuationLines(lines)
	growth, err := judgeContinuationGrowth(counterWindows(r.reads), r.summary.Largest.ChunkRowBytes)
	if err != nil {
		return err
	}
	verdict.addGrowth(growth)
	verdict.requireContinuations(r.summary.continuationsMade())
	verdict.addFilteredGroups(lines, r.summary.FilteredGroups)
	verdict.requirePages(r.summary.WrongPages)
	verdict.requireIssueListTimes(r.summary.IssueListTimes)
	switch {
	case r.pgLogDir != "":
		spans, err := readCheckpoints(r.pgLogDir)
		if err != nil {
			return err
		}
		verdict.markCheckpoints(lines, spans, "from the stack's PostgreSQL log")
	case stopPoll != nil:
		polled, err := stopPoll()
		if err != nil {
			return err
		}
		r.summary.CheckpointPoll = &polled
		verdict.markCheckpoints(lines, polled.Spans, fmt.Sprintf("possible overlaps from pg_control_checkpoint(), read every %s; sampled completion bounds are not exact checkpoint intervals", checkpointPollEvery))
		if !polled.Settled {
			verdict.CheckpointsUnsettled = fmt.Sprintf("No read within %d checkpoint_timeout periods (%s) found the checkpointer asleep with a count that settles a checkpoint starting after the last group. Checkpoints still running or missed between samples cannot be excluded; sampled groups show possible overlaps, not exact coverage.", checkpointSettleBound, polled.Settle)
		}
	}
	return r.give(verdict)
}

func ignoreClosedOutput() { signal.Ignore(syscall.SIGPIPE) }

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

func runContinuationCost(args []string) error {
	fs := newCommandFlagSet("continuation-cost", "[flags]",
		"Times the continued /api/v2 issue lists as one caller, one request at a time, against a Dispatch on loopback, and what the server read of the continuation tables.\nWrites summary.json and report.md as each phase ends and judges the run; exits 1 on a failed verdict.")
	base := fs.String("url", "", "Dispatch's base URL on this machine's loopback: the stack's, or the Job's own server's")
	pgFile := fs.String("pg-file", "", "file holding the direct Postgres URL of the database Dispatch serves, read as its owner. SIGKILL or a database outage can prevent restoration of the autovacuum settings; the run must use a disposable database")
	tokenFile := fs.String("token-file", "", "file holding the measured caller's bearer, a personal agent token")
	caller := fs.String("caller", "", "the measured caller's login, under whose access SQL counts each list")
	project := fs.String("project", "", "the project of the project's list, which the caller must see")
	expectTotal := fs.Int("expect-total", 0, "with a value, the first page's total of GET /api/v2/issues must be exactly it (the seed's corpus) before any timing")
	logPath := fs.String("log", "", "Dispatch's access log, which the judge reads once the timed phases are done")
	out := fs.String("out", "", "the directory of summary.json, report.md, table-counters.tsv, pg-stat-wal.tsv and sizes.tsv")
	quietWait := fs.Duration("quiet-wait", defaultQuietWait, "the most the run waits, over all its waits together, for the database to be quiet before its timed phases; a database still busy after it ends the run with no timing")
	node := fs.String("node", "", "the node the run's pod runs on (the Job's spec.nodeName), which summary.json and report.md name")
	limitedFile := fs.String("limited-token-file", "", "file holding the bearer of a caller who may read only the project's list, whose priority= and priority=none filtered groups the run times")
	limitedCaller := fs.String("limited-caller", "", "with -limited-token-file, that caller's login")
	titleWord := fs.String("title-word", continuationTitleWord, "the word of the q= groups, which must keep at least one in ten of each list's issues")
	pgLogDir := fs.String("pg-log-dir", "", "the stack's PostgreSQL log directory, whose checkpoint lines the judge reads to name each group a checkpoint fell in")
	pollCheckpoints := fs.Bool("checkpoint-poll", false, "for a database whose PostgreSQL log is not on this machine: sample pg_control_checkpoint() every 2 s on a connection of its own and report possible group overlap, not exact checkpoint intervals")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *caller == "" || *project == "" || *logPath == "" || *out == "" {
		return errors.New("continuation-cost takes -url, -pg-file, -token-file, -caller, -project, -log and -out")
	}
	if *pgLogDir != "" && *pollCheckpoints {
		return errors.New("-pg-log-dir and -checkpoint-poll each name where the checkpoints are read: give one")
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
	if strings.TrimSpace(*titleWord) == "" {
		return errors.New("-title-word is empty, and q= of no word filters nothing")
	}
	if (*limitedFile == "") != (*limitedCaller == "") {
		return errors.New("-limited-token-file and -limited-caller come together")
	}
	var limitedToken string
	if *limitedFile != "" {
		if err := readRequiredCredentials(credentialFile{"-limited-token", "-limited-token-file", *limitedFile, &limitedToken}); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	ignoreClosedOutput()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	connectCtx, cancel := context.WithTimeout(ctx, checkpointReadTimeout)
	conn, err := pgx.Connect(connectCtx, pg)
	cancel()
	if err != nil {
		return errors.New("connect to the Postgres -pg-file names: the URL or the server refused it")
	}
	defer closeContinuationConnection(conn)
	db := continuationDB{conn: conn}
	cost := &continuationCost{
		client: newContinuationClient(baseURL, token), db: db, sleep: time.Sleep, out: *out, log: *logPath, pgLogDir: *pgLogDir, project: *project, titleWord: *titleWord,
		gate: &quietGate{
			command: "continuation-cost",
			read:    db.active, now: time.Now, out: os.Stdout, bound: *quietWait,
			sleep: func(ctx context.Context, d time.Duration) bool { return sleepUntil(ctx, time.Now().Add(d)) },
		},
		summary: continuationCostSummary{Started: time.Now().UTC(), BaseURL: baseURL, Caller: *caller, Node: *node, ExpectTotal: *expectTotal,
			QuietWaitBoundSeconds: int64(*quietWait / time.Second)},
	}
	if *pollCheckpoints {
		connectCtx, cancel := context.WithTimeout(ctx, checkpointReadTimeout)
		polled, err := pgx.Connect(connectCtx, pg)
		cancel()
		if err != nil {
			return errors.New("connect to the Postgres -pg-file names for -checkpoint-poll: the URL or the server refused it")
		}
		defer closeContinuationConnection(polled)
		var timeout int64
		readCtx, cancel := context.WithTimeout(ctx, checkpointReadTimeout)
		err = polled.QueryRow(readCtx, continuationCheckpointTimeoutStatement).Scan(&timeout)
		cancel()
		if err != nil {
			return fmt.Errorf("read checkpoint_timeout for -checkpoint-poll: %w", err)
		}
		cost.checkpoints = &checkpointPoll{
			read:   func(ctx context.Context) (checkpointReading, error) { return readCheckpoint(ctx, polled) },
			sleep:  func(ctx context.Context) bool { return sleepUntil(ctx, time.Now().Add(checkpointPollEvery)) },
			now:    time.Now,
			settle: time.Duration(timeout) * time.Second,
		}
	}
	if limitedToken != "" {
		cost.limited = newContinuationClient(baseURL, limitedToken)
		cost.summary.Limited = &continuationLimitedCaller{Caller: *limitedCaller}
	}
	return cost.run(ctx, *expectTotal)
}
