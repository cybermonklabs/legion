package main

// The continuation cost run of dispatch://INFRA-7641 (README.md, "The continuation cost run in a
// Job"): `loadgen continuation-cost`, which times the continued /api/v2 issue lists as one caller
// and measures what the server's own executions read of the continuation tables;
// `loadgen continuation-judge`, which holds a run's access lines, or production's, to the read
// limits and its measurements to the growth verdict; and `loadgen continuation-check`, the walk of
// one list to its end that the production check runs.

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/continuation"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

const (
	// continuationAgent is the User-Agent of every request of the cost run and the check, before
	// the request's form, so the access log names each form and never a token.
	continuationAgent = "loadgen-continuation/"
	// continuationRequests is how many answers each of the cost run's nine timed groups holds.
	continuationRequests = 200
	// continuationLimit is every page's limit: a chunk of the kept keys, the most a page asks.
	continuationLimit = continuation.ChunkSize
	// continuationSettle is the wait between two reads of the counters that must agree: a server
	// backend that goes idle flushes its pending counters within PGSTAT_IDLE_INTERVAL, 10 s
	// (PostgreSQL 18's pgstat.c), so two reads 11 s apart that agree hold every read a request made.
	continuationSettle = 11 * time.Second
	// continuationSettleReads is the most reads one settled reading takes before its window is
	// measured again.
	continuationSettleReads = 6
	// continuationTries is how many times a window is measured before the run fails.
	continuationTries = 3
	// continuationSizeEvery is how many requests pass between two readings of the tables' sizes.
	continuationSizeEvery = 50
	// continuationBoundaryWait is how long the run waits for a maintenance pass to end: three of
	// the minutes between passes (api.MaintenanceSweepInterval).
	continuationBoundaryWait = 3 * time.Minute
	// continuationLease is the lease the maintenance pass runs under (api's maintenanceLease), and
	// continuationPassKey the duty_passes row that records its passes at its one-minute period
	// (duty.passKey: <name>/<period_ns>), whose boundary a pass writes once it has run.
	continuationLease   = "suggestion-outcomes"
	continuationPassKey = continuationLease + "/60000000000"
	// continuationBlockBytes is the size of a block the statistics count: Postgres's 8 KiB page.
	continuationBlockBytes = 8192
	// continuationHealthzReads is how many reads of /healthz, each over a new connection, the
	// check makes on each side of its walk.
	continuationHealthzReads = 30
	// headerTable and keysTable are the continuation tables (migration 20261204160000).
	headerTable = "issue_continuations"
	keysTable   = "issue_continuation_keys"
	// continuationProjectName is the name of the list of one project (newContinuationProjectList).
	continuationProjectName = "project"
	// quietFirstReads is how many reads in a row, quietEvery apart, must see no backend of the
	// database Dispatch serves active but the run's own before the first timed request (quietGate).
	// In negative-control-1 three of Dispatch's own loops were still catching up on the seed
	// through every timed phase: a legion-facts feed read ran 413 times in 15 minutes at p50 1.7 s
	// (one every 2.2 s, each longer than the gap between two reads, so each is seen), the
	// task-progress drift reconcile 2,295 times at p50 177 ms (one every 0.4 s) and a session-title
	// read 414 times at p50 354 ms (one every 2.2 s). A read sees a statement of d seconds that
	// starts at a random moment with a chance of about d in 1 s, so 30 reads over 29 s miss each of
	// the reconcile's 74 statements with a chance of about 0.82^74, 6 in 10 million, and each of the
	// title read's 13 with about 0.65^13, 3 in 1,000: a loop that issues a statement of a few
	// hundred milliseconds every few seconds is seen. A loop that wakes less often than every 30 s
	// can fall between the reads; the wait before each later phase is there for it.
	quietFirstReads = 30
	// quietLaterReads is how many reads in a row must see none before each later timed phase and
	// before each dirty group (continuationCost.dirtyGroup): a loop that woke mid-run and is still
	// at work, as the feed read was, is seen at once, and a quiet database costs the phase 4 s, so
	// it starts well inside the life of the continuations it reads.
	quietLaterReads = 5
	// quietEvery is the time between two reads of the quiet gate.
	quietEvery = time.Second
	// quietSayEvery is the least time between two lines of one wait that say it still waits.
	quietSayEvery = time.Minute
	// defaultQuietWait is -quiet-wait's default, the bound of all the run's waits for a quiet
	// database together: 45 minutes. render_mode of job/continuation-run.sh estimates the run at
	// about 2 h with a seed of about 40 minutes inside its 4-hour deadline; with the seed's 4,372 s
	// measured in negative-control-1 (73 minutes) that is about 2 h 35 min, and 45 minutes of
	// waiting brings it to about 3 h 20 min, 40 minutes inside the deadline. A database still busy
	// after 45 minutes of a run that does nothing else is not settling: the run ends there.
	defaultQuietWait = 45 * time.Minute
	// continuationPhaseReserve is how long before its continuation expires a timed phase must
	// start (continuationLatestStart): 200 requests within the read limits (p99 at most 1 s) take
	// about 200 s at most, and 5 minutes leaves half of that again, so a phase started in time ends
	// inside the continuation's life.
	continuationPhaseReserve = 5 * time.Minute
	// continuationDirtySuffix ends the form of each dirty group (first-<list>-dirty10): the first
	// pages of a list sent once a tenth of issues' heap pages are dirtied.
	continuationDirtySuffix = "-dirty10"
	// continuationRankSuffix ends the form of the largest list's first pages in the one board order
	// (first-issues-rank): sort=rank, which reads issues_rank_list_order.
	continuationRankSuffix = "-rank"
	// dirtyShareMinPercent and dirtyShareMaxPercent bound the share of issues' pages a dirty group
	// dirties, in percent of relpages, and dirtyShareMinPercent the share the visibility map then
	// does not mark all-visible: a dirty group outside them did not dirty a tenth of the heap, and
	// ends the run as a harness failure (dirtyShareError).
	dirtyShareMinPercent = 9
	dirtyShareMaxPercent = 12
	// continuationAutovacuumWait is the most the run waits, once it puts autovacuum back on issues
	// at the end of its last dirty group, for one autovacuum of issues to end;
	// continuationAutovacuumEvery is the time between two reads of issues' autovacuum_count while
	// it waits.
	continuationAutovacuumWait  = 10 * time.Minute
	continuationAutovacuumEvery = 5 * time.Second
)

// continuationList is one list the cost run times: GET /api/v2/issues, whose name is "issues", or
// GET /api/v2/projects/{key}/issues of one project, whose name is continuationProjectName.
type continuationList struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	Project string `json:"project,omitempty"`
}

// continuationIssues is the largest list, every issue the caller sees.
var continuationIssues = continuationList{Name: "issues", Path: "/api/v2/issues"}

// newContinuationProjectList is the list of project key.
func newContinuationProjectList(key string) continuationList {
	return continuationList{Name: continuationProjectName, Path: "/api/v2/projects/" + url.PathEscape(key) + "/issues", Project: key}
}

// firstTarget is the target of the list's first page that keeps the list.
func (l continuationList) firstTarget() string {
	return l.Path + "?limit=" + strconv.Itoa(continuationLimit) + "&continuation=true"
}

// rankFirstTarget is firstTarget in the one board order, sort=rank.
func (l continuationList) rankFirstTarget() string {
	return l.firstTarget() + "&sort=rank"
}

// continuationClient sends the cost run's and the check's requests, one at a time, as one caller:
// each with that caller's bearer (none where token is empty) and with its form as its User-Agent.
// afterEach, where set, runs after each answered request with the count sent so far.
type continuationClient struct {
	base      string
	token     string
	http      *http.Client
	fresh     *http.Client
	sent      int
	afterEach func(ctx context.Context, sent int) error
}

// newContinuationClient is a client of the Dispatch at base. Its pages share connections; its
// reads of /healthz each take a new one (fresh), so a deployment's front door spreads them over
// its live processes.
func newContinuationClient(base, token string) *continuationClient {
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &continuationClient{
		base: strings.TrimRight(base, "/"), token: token,
		http:  &http.Client{Timeout: 2 * time.Minute, CheckRedirect: noRedirect},
		fresh: &http.Client{Timeout: 30 * time.Second, CheckRedirect: noRedirect, Transport: &http.Transport{DisableKeepAlives: true}},
	}
}

// continuationPage is one answer of a list's route: its status; a 200's total, keys and rel="next"
// target; a refusal's code, the key it names and the keys the route declares.
type continuationPage struct {
	Status   int
	Total    int
	Keys     []string
	Next     string
	Code     string
	Key      string
	Declared []string
}

// answer is the page's status as a report names it: the status, and a refusal's code.
func (p continuationPage) answer() string {
	if p.Code == "" {
		return strconv.Itoa(p.Status)
	}
	return strconv.Itoa(p.Status) + " " + p.Code
}

// get sends one GET of target, a path-absolute reference sent as it is, so a link's target reaches
// the server unchanged, as form. No error it answers names target, whose page_token is the
// caller's to keep: it names the form.
func (c *continuationClient) get(ctx context.Context, target, form string) (continuationPage, error) {
	var page continuationPage
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+target, nil)
	if err != nil {
		return page, fmt.Errorf("a request of the form %s forms no URL", form)
	}
	request.Header.Set("User-Agent", continuationAgent+form)
	request.Header.Set("Accept", "application/json")
	if c.token != "" {
		request.Header.Set("Authorization", "Bearer "+c.token)
	}
	response, err := c.http.Do(request)
	if err != nil {
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return page, fmt.Errorf("a request of the form %s: %w", form, err)
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		return page, fmt.Errorf("the answer to a request of the form %s: %w", form, err)
	}
	page.Status, page.Next = response.StatusCode, nextLink(response.Header)
	if page.Status == http.StatusOK {
		var list struct {
			Items []struct {
				Key string `json:"key"`
			} `json:"items"`
			Total *int `json:"total"`
		}
		if err := json.Unmarshal(body, &list); err != nil || list.Total == nil {
			return page, fmt.Errorf("the 200 answer to a request of the form %s holds no list with a total", form)
		}
		page.Total, page.Keys = *list.Total, make([]string, len(list.Items))
		for i, item := range list.Items {
			page.Keys[i] = item.Key
		}
	} else {
		var refusal struct {
			Code     string   `json:"code"`
			Key      string   `json:"key"`
			Declared []string `json:"declared"`
		}
		// A body that is no refusal leaves the code empty, and the status says what there is.
		_ = json.Unmarshal(body, &refusal)
		page.Code, page.Key, page.Declared = refusal.Code, refusal.Key, refusal.Declared
	}
	c.sent++
	if c.afterEach != nil {
		if err := c.afterEach(ctx, c.sent); err != nil {
			return page, err
		}
	}
	return page, nil
}

// continuationHealthz is what GET /healthz answers of the builds: the commit of the process that
// answered and fleet_commit, null until every live process announced one build.
type continuationHealthz struct {
	Commit      string  `json:"commit"`
	FleetCommit *string `json:"fleet_commit"`
}

// fleet is fleet_commit as a report names it, "null" for none.
func (h continuationHealthz) fleet() string {
	if h.FleetCommit == nil {
		return "null"
	}
	return *h.FleetCommit
}

// healthz reads GET /healthz over a new connection.
func (c *continuationClient) healthz(ctx context.Context) (continuationHealthz, error) {
	var h continuationHealthz
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/healthz", nil)
	if err != nil {
		return h, err
	}
	request.Header.Set("User-Agent", continuationAgent+"healthz")
	response, err := c.fresh.Do(request)
	if err != nil {
		return h, fmt.Errorf("GET /healthz: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return h, fmt.Errorf("GET /healthz answered %d", response.StatusCode)
	}
	if err := json.NewDecoder(response.Body).Decode(&h); err != nil {
		return h, fmt.Errorf("GET /healthz answered no JSON: %w", err)
	}
	return h, nil
}

// nextLink is the target of the rel="next" link among h's Link values, "" where none names it.
// Each value is a comma-separated list of `<target>; param; ...` (RFC 8288), and a value another
// layer added beside the list's own is passed over.
func nextLink(h http.Header) string {
	for _, value := range h.Values("Link") {
		rest := strings.TrimSpace(value)
		for strings.HasPrefix(rest, "<") {
			end := strings.IndexByte(rest, '>')
			if end < 0 {
				break
			}
			target, params := rest[1:end], rest[end+1:]
			rest = ""
			if comma := strings.IndexByte(params, ','); comma >= 0 {
				params, rest = params[:comma], strings.TrimSpace(params[comma+1:])
			}
			for param := range strings.SplitSeq(params, ";") {
				name, rel, ok := strings.Cut(strings.TrimSpace(param), "=")
				if !ok || !strings.EqualFold(strings.TrimSpace(name), "rel") {
					continue
				}
				for _, word := range strings.Fields(strings.Trim(strings.TrimSpace(rel), `"`)) {
					if strings.EqualFold(word, "next") {
						return target
					}
				}
			}
		}
	}
	return ""
}

// continuationWalk is a walk of one continued list to its end: the first page's total, every key
// in the order the pages answered them, the pages read, and the targets of the second page and of
// the last ("" where the first page is the last).
type continuationWalk struct {
	Total  int
	Keys   []string
	Pages  int
	Second string
	Last   string
}

// walk reads a list from first, the target of its first page, by each page's rel="next" link to
// the page that carries none, every page sent as form. A page other than 200 ends the walk with an
// error naming its place and answer, and so does a walk of more pages than its total has keys.
func (c *continuationClient) walk(ctx context.Context, first, form string) (continuationWalk, error) {
	var w continuationWalk
	for target := first; ; {
		page, err := c.get(ctx, target, form)
		if err != nil {
			return w, err
		}
		w.Pages++
		if page.Status != http.StatusOK {
			return w, fmt.Errorf("page %d of the walk (%s) answered %s", w.Pages, form, page.answer())
		}
		if w.Pages == 1 {
			w.Total = page.Total
		}
		if w.Pages == 2 {
			w.Second = target
		}
		if w.Pages > 1 {
			w.Last = target
		}
		w.Keys = append(w.Keys, page.Keys...)
		if page.Next == "" {
			return w, nil
		}
		if w.Pages > w.Total {
			return w, fmt.Errorf("the walk (%s) read %d pages of a list of %d and was still linked on", form, w.Pages, w.Total)
		}
		target = page.Next
	}
}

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

// continuationMade is one continuation a first page made: when its request was sent, and the
// target of its second page.
type continuationMade struct {
	at     time.Time
	second string
}

// firstPages sends continuationRequests first pages of list with continuation=true, each to target
// (firstTarget, or rankFirstTarget), as form, and answers the continuations they made; a run of
// them that made none is an error.
func (c *continuationClient) firstPages(ctx context.Context, list continuationList, target, form string) ([]continuationMade, error) {
	var made []continuationMade
	for range continuationRequests {
		at := time.Now()
		page, err := c.get(ctx, target, form)
		if err != nil {
			return nil, err
		}
		if page.Status == http.StatusOK && page.Next != "" {
			made = append(made, continuationMade{at: at, second: page.Next})
		}
	}
	if len(made) == 0 {
		return nil, fmt.Errorf("no first page of %s (%s) answered 200 with a rel=\"next\" link", list.Path, form)
	}
	return made, nil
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

// ---- the server's own executions: the counters of the continuation tables --------------------

// tableCounters are one table's counters as pg_stat_user_tables and pg_statio_user_tables hold
// them, each a whole count since the statistics were reset: the rows its scans read, the rows
// deleted, the blocks of its heap, its indexes, its TOAST table and the TOAST index hit and read,
// and the vacuums (vacuum_count plus autovacuum_count) and analyzes (analyze_count plus
// autoanalyze_count) that ended on it. A vacuum or an analyze counts the blocks it read too, and
// reports them when it ends, so a window in which one ended holds reads no request made.
type tableCounters struct {
	SeqTupRead, IdxTupFetch, NTupDel int64
	HeapBlksHit, HeapBlksRead        int64
	IdxBlksHit, IdxBlksRead          int64
	ToastBlksHit, ToastBlksRead      int64
	TidxBlksHit, TidxBlksRead        int64
	Vacuums, Analyzes                int64
}

// fields are the counters in the order of table-counters.tsv's columns.
func (t *tableCounters) fields() []*int64 {
	return []*int64{&t.SeqTupRead, &t.IdxTupFetch, &t.NTupDel, &t.HeapBlksHit, &t.HeapBlksRead, &t.IdxBlksHit, &t.IdxBlksRead,
		&t.ToastBlksHit, &t.ToastBlksRead, &t.TidxBlksHit, &t.TidxBlksRead, &t.Vacuums, &t.Analyzes}
}

// counterColumns are the columns of table-counters.tsv, which capture-counters.sql writes too:
// the reading's window, the window's try, its phase (before or after the request) and the read's
// number in that phase, the boundary that opened the window and the one this read saw (Unix
// microseconds, 0 for no row), whether the maintenance lease was held, the table, and its counters.
var counterColumns = []string{"window", "try", "phase", "read", "opened_us", "boundary_us", "lease_held", "relname",
	"seq_tup_read", "idx_tup_fetch", "n_tup_del", "heap_blks_hit", "heap_blks_read", "idx_blks_hit", "idx_blks_read",
	"toast_blks_hit", "toast_blks_read", "tidx_blks_hit", "tidx_blks_read", "vacuums", "analyzes"}

// counterColumnAt is the place of the column name in counterColumns. readCounterReadings reads
// each cell through the places below, each found by its column's name, so a column moved in
// counterColumns is read where it stands, and one renamed or dropped stops the program as it
// starts rather than a cell being read as another column.
func counterColumnAt(name string) int {
	at := slices.Index(counterColumns, name)
	if at < 0 {
		panic("table-counters.tsv has no column " + name)
	}
	return at
}

// The places in counterColumns of a reading's cells, and of the first of a table's counters, which
// the others follow in the order of tableCounters.fields(), as writeCounterReadings writes them.
var (
	counterWindowAt   = counterColumnAt("window")
	counterTryAt      = counterColumnAt("try")
	counterPhaseAt    = counterColumnAt("phase")
	counterReadAt     = counterColumnAt("read")
	counterOpenedAt   = counterColumnAt("opened_us")
	counterBoundaryAt = counterColumnAt("boundary_us")
	counterLeaseAt    = counterColumnAt("lease_held")
	counterTableAt    = counterColumnAt("relname")
	counterFieldsAt   = counterColumnAt("seq_tup_read")
)

// counterReading is one read of the two tables' counters, with the maintenance pass's state at it.
type counterReading struct {
	Window     string
	Try        int
	Phase      string
	Read       int
	OpenedUs   int64
	BoundaryUs int64
	LeaseHeld  bool
	Tables     map[string]tableCounters
}

// sameCounters says whether r and o read the same counters of the same tables.
func (r counterReading) sameCounters(o counterReading) bool {
	if len(r.Tables) != len(o.Tables) {
		return false
	}
	for name, counters := range r.Tables {
		if other, ok := o.Tables[name]; !ok || other != counters {
			return false
		}
	}
	return true
}

// writeCounterReadings writes readings as rows of table-counters.tsv, a row for each table of each
// reading, the column names first where header is set.
func writeCounterReadings(w io.Writer, readings []counterReading, header bool) error {
	b := bufio.NewWriter(w)
	if header {
		_, _ = b.WriteString(strings.Join(counterColumns, "\t") + "\n")
	}
	for _, r := range readings {
		for _, name := range slices.Sorted(maps.Keys(r.Tables)) {
			counters := r.Tables[name]
			held := "f"
			if r.LeaseHeld {
				held = "t"
			}
			row := []string{r.Window, strconv.Itoa(r.Try), r.Phase, strconv.Itoa(r.Read), strconv.FormatInt(r.OpenedUs, 10),
				strconv.FormatInt(r.BoundaryUs, 10), held, name}
			for _, value := range counters.fields() {
				row = append(row, strconv.FormatInt(*value, 10))
			}
			_, _ = b.WriteString(strings.Join(row, "\t") + "\n")
		}
	}
	return b.Flush()
}

// readCounterReadings reads table-counters.tsv: its header, then a row for each table of each
// reading, the rows of one reading (its window, try, phase and read) together, in the order they
// were read. A row that does not read is refused by its line.
func readCounterReadings(r io.Reader) ([]counterReading, error) {
	scanner := bufio.NewScanner(r)
	if !scanner.Scan() || scanner.Text() != strings.Join(counterColumns, "\t") {
		return nil, fmt.Errorf("table-counters.tsv does not start with its columns %s", strings.Join(counterColumns, ","))
	}
	var readings []counterReading
	for line := 2; scanner.Scan(); line++ {
		cells := strings.Split(scanner.Text(), "\t")
		if len(cells) != len(counterColumns) {
			return nil, fmt.Errorf("table-counters.tsv line %d holds %d cells, not %d", line, len(cells), len(counterColumns))
		}
		numbers := make([]int64, len(cells))
		for i, cell := range cells {
			if i == counterWindowAt || i == counterPhaseAt || i == counterLeaseAt || i == counterTableAt {
				continue
			}
			n, err := strconv.ParseInt(cell, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("table-counters.tsv line %d: %s %q is no number", line, counterColumns[i], cell)
			}
			numbers[i] = n
		}
		reading := counterReading{Window: cells[counterWindowAt], Try: int(numbers[counterTryAt]), Phase: cells[counterPhaseAt], Read: int(numbers[counterReadAt]),
			OpenedUs: numbers[counterOpenedAt], BoundaryUs: numbers[counterBoundaryAt], LeaseHeld: cells[counterLeaseAt] == "t"}
		var counters tableCounters
		for i, field := range counters.fields() {
			*field = numbers[counterFieldsAt+i]
		}
		if n := len(readings); n > 0 {
			last := &readings[n-1]
			if last.Window == reading.Window && last.Try == reading.Try && last.Phase == reading.Phase && last.Read == reading.Read {
				last.Tables[cells[counterTableAt]] = counters
				continue
			}
		}
		reading.Tables = map[string]tableCounters{cells[counterTableAt]: counters}
		readings = append(readings, reading)
	}
	return readings, scanner.Err()
}

// counterWindow is one measured request: the window it was sent in, the try, the boundary that
// opened the window, and every reading before and after the request.
type counterWindow struct {
	Name     string
	Try      int
	OpenedUs int64
	Before   []counterReading
	After    []counterReading
}

// counterWindows groups readings by their window and try, in the order the windows were read.
func counterWindows(readings []counterReading) []counterWindow {
	var windows []counterWindow
	for _, r := range readings {
		if n := len(windows); n == 0 || windows[n-1].Name != r.Window || windows[n-1].Try != r.Try {
			windows = append(windows, counterWindow{Name: r.Window, Try: r.Try, OpenedUs: r.OpenedUs})
		}
		w := &windows[len(windows)-1]
		if r.Phase == "before" {
			w.Before = append(w.Before, r)
		} else {
			w.After = append(w.After, r)
		}
	}
	return windows
}

// tableRead is what one page read of one table: its rows (seq_tup_read plus idx_tup_fetch) and its
// bytes (every block of the heap, its indexes, its TOAST table and the TOAST index hit and read,
// 8,192 bytes each).
type tableRead struct {
	Rows  int64 `json:"rows"`
	Bytes int64 `json:"bytes"`
}

// pageRead is what the server's executions of one page read of the continuation: the header
// table's row, the key table's rows, and the two together.
type pageRead struct {
	Header tableRead `json:"header"`
	Keys   tableRead `json:"keys"`
	Total  tableRead `json:"total"`
}

// measure is what the window's request read: the deltas from its settled reading before the
// request (its last before) to its settled reading after (its last after), by table. again names
// why the window is measured again, empty for a window that measured its request: a maintenance
// pass that ended in it (duty_passes' boundary moved from the one that opened it), the lease held
// at any read (a pass under way, which records its boundary only once it has run), rows deleted
// from either table (n_tup_del moved), or a vacuum or an analyze of either table that ended in it,
// whose own block reads the counters then hold. A window that lacks a phase or a table is an error.
func (w counterWindow) measure() (read pageRead, again string, err error) {
	if len(w.Before) == 0 || len(w.After) == 0 {
		return read, "", fmt.Errorf("the window %s (try %d) holds no reading before or after its request", w.Name, w.Try)
	}
	for _, r := range slices.Concat(w.Before, w.After) {
		if r.BoundaryUs != w.OpenedUs {
			return read, fmt.Sprintf("a maintenance pass ended in it: duty_passes' boundary moved from %d to %d", w.OpenedUs, r.BoundaryUs), nil
		}
	}
	for _, r := range slices.Concat(w.Before, w.After) {
		if r.LeaseHeld {
			return read, fmt.Sprintf("the maintenance lease %s was held at the %s read %d", continuationLease, r.Phase, r.Read), nil
		}
	}
	before, after := w.Before[len(w.Before)-1], w.After[len(w.After)-1]
	reads := map[string]tableRead{}
	for _, name := range []string{headerTable, keysTable} {
		b, okBefore := before.Tables[name]
		a, okAfter := after.Tables[name]
		if !okBefore || !okAfter {
			return read, "", fmt.Errorf("the window %s (try %d) holds no counters of %s before and after its request", w.Name, w.Try, name)
		}
		switch {
		case a.NTupDel != b.NTupDel:
			return read, fmt.Sprintf("n_tup_del of %s moved from %d to %d: rows were deleted in it", name, b.NTupDel, a.NTupDel), nil
		case a.Vacuums != b.Vacuums:
			return read, fmt.Sprintf("a vacuum of %s ended in it", name), nil
		case a.Analyzes != b.Analyzes:
			return read, fmt.Sprintf("an analyze of %s ended in it", name), nil
		}
		blocks := (a.HeapBlksHit - b.HeapBlksHit) + (a.HeapBlksRead - b.HeapBlksRead) + (a.IdxBlksHit - b.IdxBlksHit) + (a.IdxBlksRead - b.IdxBlksRead) +
			(a.ToastBlksHit - b.ToastBlksHit) + (a.ToastBlksRead - b.ToastBlksRead) + (a.TidxBlksHit - b.TidxBlksHit) + (a.TidxBlksRead - b.TidxBlksRead)
		reads[name] = tableRead{Rows: (a.SeqTupRead - b.SeqTupRead) + (a.IdxTupFetch - b.IdxTupFetch), Bytes: blocks * continuationBlockBytes}
	}
	read.Header, read.Keys = reads[headerTable], reads[keysTable]
	read.Total = tableRead{Rows: read.Header.Rows + read.Keys.Rows, Bytes: read.Header.Bytes + read.Keys.Bytes}
	return read, "", nil
}

// walReading is one read of pg_stat_wal: when, by its label, and its records, full-page images and
// bytes. pg-stat-wal.tsv holds one a row.
type walReading struct {
	At         string `json:"at"`
	WALRecords int64  `json:"wal_records"`
	WALFPI     int64  `json:"wal_fpi"`
	WALBytes   int64  `json:"wal_bytes"`
}

// walColumns are pg-stat-wal.tsv's columns, which capture-counters.sql writes too.
var walColumns = []string{"at", "wal_records", "wal_fpi", "wal_bytes"}

// walBytesBetween is the WAL bytes written from before to after.
func walBytesBetween(before, after walReading) int64 { return after.WALBytes - before.WALBytes }

// readWALReadings reads pg-stat-wal.tsv.
func readWALReadings(r io.Reader) ([]walReading, error) {
	scanner := bufio.NewScanner(r)
	if !scanner.Scan() || scanner.Text() != strings.Join(walColumns, "\t") {
		return nil, fmt.Errorf("pg-stat-wal.tsv does not start with its columns %s", strings.Join(walColumns, ","))
	}
	var readings []walReading
	for line := 2; scanner.Scan(); line++ {
		cells := strings.Split(scanner.Text(), "\t")
		if len(cells) != len(walColumns) {
			return nil, fmt.Errorf("pg-stat-wal.tsv line %d holds %d cells, not %d", line, len(cells), len(walColumns))
		}
		reading := walReading{At: cells[0]}
		for i, into := range []*int64{&reading.WALRecords, &reading.WALFPI, &reading.WALBytes} {
			n, err := strconv.ParseInt(cells[i+1], 10, 64)
			if err != nil {
				return nil, fmt.Errorf("pg-stat-wal.tsv line %d: %s %q is no number", line, walColumns[i+1], cells[i+1])
			}
			*into = n
		}
		readings = append(readings, reading)
	}
	return readings, scanner.Err()
}

// The statements the cost run runs on the database the server serves, as its owner and with no
// privilege beyond it, so the same statements run on the stack's Postgres and on INFRA-7159's
// Cloud SQL copy.
const (
	// continuationCountersStatement reads the two tables' counters and the boundary of the
	// duty_passes row of the maintenance lease's passes ($1): table-counters.tsv's relname, its
	// counters and boundary_us. Its lease_held is duty.LeaseHeld's, which counters reads beside it.
	continuationCountersStatement = `
		select s.relname::text,
		       s.seq_tup_read, coalesce(s.idx_tup_fetch, 0), s.n_tup_del,
		       coalesce(io.heap_blks_hit, 0), coalesce(io.heap_blks_read, 0),
		       coalesce(io.idx_blks_hit, 0), coalesce(io.idx_blks_read, 0),
		       coalesce(io.toast_blks_hit, 0), coalesce(io.toast_blks_read, 0),
		       coalesce(io.tidx_blks_hit, 0), coalesce(io.tidx_blks_read, 0),
		       s.vacuum_count + s.autovacuum_count, s.analyze_count + s.autoanalyze_count,
		       coalesce((select (extract(epoch from p.boundary) * 1000000)::bigint from duty_passes p where p.lease = $1), 0)
		  from pg_stat_user_tables s
		  join pg_statio_user_tables io on io.relid = s.relid
		 where s.relid in ('issue_continuations'::regclass, 'issue_continuation_keys'::regclass)`
	continuationBoundaryStatement = `
		select coalesce((select (extract(epoch from boundary) * 1000000)::bigint from duty_passes where lease = $1), 0)`
	continuationWALStatement   = `select wal_records, wal_fpi, wal_bytes from pg_stat_wal`
	continuationSizesStatement = `select pg_total_relation_size('issue_continuations'), pg_total_relation_size('issue_continuation_keys')`
	// continuationLargestStatement names the continuation of the most keys, the newest of several.
	continuationLargestStatement = `select id from issue_continuations order by total desc, created_at desc limit 1`
	// continuationSizeStatement is the size of continuation $1 in bytes, its header and every column
	// of its key rows; beside it the bytes of its keys alone, its key rows, and its largest key
	// row's bytes, a chunk row's bytes that the growth verdict allows. One lateral aggregate reads
	// the key rows once for all four.
	continuationSizeStatement = `
		select pg_column_size(c.*) + r.bytes, r.key_bytes, r.key_rows, r.largest, c.total
		  from issue_continuations c
		  cross join lateral (
		        select coalesce(sum(pg_column_size(k.*)), 0) as bytes,
		               coalesce(sum(pg_column_size(k.keys)), 0) as key_bytes,
		               count(*) as key_rows,
		               coalesce(max(pg_column_size(k.*)), 0) as largest
		          from issue_continuation_keys k where k.continuation_id = c.id) r
		 where c.id = $1`
	// continuationProjectCountsStatement counts the issues of each project of $1.
	continuationProjectCountsStatement = `select project_key, count(*) from issues where project_key = any($1::text[]) group by project_key`
	// continuationActiveStatement reads the backends of the database the run is connected to that
	// are active (state 'active' in pg_stat_activity), its own apart (pg_backend_pid()): each
	// statement they run and how many run it. A statement is cut before its first quote or dollar
	// quote, so no literal it holds is read (Dispatch sends its values as parameters, which the
	// text names $1 and the like and never holds), its whitespace folded to one space, to its first
	// 80 characters; a backend that runs none is named by its backend_type. It needs no privilege
	// beyond the database owner's, the role the counters read with: every role reads
	// pg_stat_activity, and the state and statement of each backend of its own role, which
	// Dispatch's are on the stack and on INFRA-7159's copy alike, since Dispatch and the run connect
	// as the same role there. A backend of another role shows no state to a role without
	// pg_read_all_stats (the stack's superuser holds it; the copy's owner may not, so an autovacuum
	// worker there can go unseen), and is not counted.
	continuationActiveStatement = `
		select statement, count(*)::int
		  from (select coalesce(nullif(left(btrim(regexp_replace(regexp_replace(query, '(''|\$[A-Za-z_]*\$).*$', '…'), '\s+', ' ', 'g')), 80), ''),
		                        '(' || coalesce(backend_type, 'backend') || ')') as statement
		          from pg_stat_activity
		         where datname = current_database() and pid <> pg_backend_pid() and state = 'active') a
		 group by statement
		 order by statement`
	// continuationVacuumStatement vacuums and analyzes the two continuation tables before each try
	// of measureWindow, so autovacuum and autoanalyze have nothing pending on them during the
	// window (the window's own request inserts nothing). A table's owner may vacuum it with no
	// privilege beyond ownership, and Exec runs it outside any transaction block (VACUUM refuses
	// one).
	continuationVacuumStatement = `vacuum (analyze) issue_continuations, issue_continuation_keys`
	// continuationIssuesPagesStatement reads the pages of the issues table's heap and those of
	// them the visibility map marks all-visible, as pg_class holds them (relpages and
	// relallvisible, which the last vacuum or analyze of the table set). Every role reads pg_class.
	continuationIssuesPagesStatement = `select relpages, relallvisible from pg_class where oid = 'public.issues'::regclass`
	// continuationAutovacuumOffStatement turns autovacuum off on issues alone, for the span of a
	// dirty group (continuationCost.dirtyGroup), so no autovacuum sets the pages the group dirties
	// all-visible again before its requests are sent. The table's owner may alter it. It waits for
	// the table's lock, which a running autovacuum gives up to it.
	continuationAutovacuumOffStatement = `alter table public.issues set (autovacuum_enabled = false)`
	// continuationAutovacuumResetStatement puts autovacuum back on issues as the table's own
	// settings leave it (the migration's autovacuum_vacuum_scale_factor and
	// autovacuum_vacuum_threshold, which it does not touch), once the dirty group ends.
	continuationAutovacuumResetStatement = `alter table public.issues reset (autovacuum_enabled)`
	// continuationDirtyStatement dirties a tenth of the pages of issues' heap with committed
	// updates: on one row of each page whose block number (the first part of the row's ctid) is a
	// multiple of 10, it sets the columns the event append writes (last_seq, last_event_at,
	// last_event_at_seq and updated_at, in events.Broker's QueueAppendWithLogins) to themselves.
	// An update clears the visibility map's bit of each page it changes, and this one is heap-only
	// where the page has room, as the append's is, so it writes what a burst of event appends
	// writes and no index entry the append does not. It runs outside any transaction block, so
	// each update is committed when it ends. Its row count is the pages it dirtied.
	continuationDirtyStatement = `
		update public.issues
		   set last_seq = last_seq, last_event_at = last_event_at, last_event_at_seq = last_event_at_seq, updated_at = updated_at
		 where ctid in (
		       select distinct on (block) ctid
		         from (select ctid, (ctid::text::point)[0]::bigint as block from public.issues) pages
		        where block % 10 = 0
		        order by block, ctid)`
	// continuationAnalyzeIssuesStatement analyzes issues once a group has dirtied it, which sets
	// relpages and relallvisible in pg_class from the heap and its visibility map as they stand
	// (an autovacuum does too, and the run has turned it off). It vacuums nothing.
	continuationAnalyzeIssuesStatement = `analyze public.issues`
	// continuationLogAutovacuumStatement makes every autovacuum of issues log its elapsed time (a
	// duration of 0 logs each one), before the run puts autovacuum back at the end of its last
	// dirty group, and continuationLogAutovacuumResetStatement takes the setting off again once the
	// run has waited for one.
	continuationLogAutovacuumStatement      = `alter table public.issues set (log_autovacuum_min_duration = 0)`
	continuationLogAutovacuumResetStatement = `alter table public.issues reset (log_autovacuum_min_duration)`
	// continuationAutovacuumStatement reads how many autovacuums of issues have ended and when the
	// last one started (last_autovacuum, which an autovacuum reports with the time it started), as
	// pg_stat_user_tables holds them. Every role reads it.
	continuationAutovacuumStatement = `
		select coalesce(autovacuum_count, 0), last_autovacuum
		  from pg_stat_user_tables where relid = 'public.issues'::regclass`
)

// continuationDB is the cost run's one session on the database the server serves.
type continuationDB struct{ conn *pgx.Conn }

// costDatabase is what the cost run reads and runs on the database the server serves:
// continuationDB, or a test's fake of a window's database calls and of the statements it runs on
// issues.
type costDatabase interface {
	visibleCounts(ctx context.Context, caller string) ([]continuationProjectCount, error)
	wal(ctx context.Context, at string) (walReading, error)
	sizes(ctx context.Context, sent int) (continuationSizes, error)
	largest(ctx context.Context) (continuationSize, error)
	vacuum(ctx context.Context) error
	boundary(ctx context.Context) (int64, error)
	counters(ctx context.Context, window string, try int, phase string, read int, opened int64) (counterReading, error)
	issuesPages(ctx context.Context) (relationVisibility, error)
	execIssues(ctx context.Context, statement string) (int64, error)
	autovacuum(ctx context.Context) (autovacuumReading, error)
}

// vacuum runs continuationVacuumStatement outside any transaction block, as the tables' owner, so
// autovacuum and autoanalyze have nothing pending on the two tables during a measurement window.
// continuationDB opens no transaction on conn, and passing QueryExecModeSimpleProtocol sends the
// single statement on Postgres's simple query protocol outside any transaction block.
func (d continuationDB) vacuum(ctx context.Context) error {
	if _, err := d.conn.Exec(ctx, continuationVacuumStatement, pgx.QueryExecModeSimpleProtocol); err != nil {
		return fmt.Errorf("vacuum (analyze) %s, %s: %w", headerTable, keysTable, err)
	}
	return nil
}

// issuesPages reads continuationIssuesPagesStatement: the pages of issues and those of them
// all-visible, as pg_class holds them.
func (d continuationDB) issuesPages(ctx context.Context) (relationVisibility, error) {
	var pages relationVisibility
	if err := d.conn.QueryRow(ctx, continuationIssuesPagesStatement).Scan(&pages.Pages, &pages.AllVisible); err != nil {
		return pages, fmt.Errorf("read relpages and relallvisible of public.issues in pg_class: %w", err)
	}
	return pages, nil
}

// execIssues runs statement, one of the cost run's statements on issues (the constants above that
// alter, update or analyze it), outside any transaction block on the simple query protocol, as
// vacuum runs its statement, and answers the rows it affected.
func (d continuationDB) execIssues(ctx context.Context, statement string) (int64, error) {
	tag, err := d.conn.Exec(ctx, statement, pgx.QueryExecModeSimpleProtocol)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// autovacuumReading is issues' autovacuum_count and last_autovacuum (nil where none has ended).
type autovacuumReading struct {
	Count int64
	Last  *time.Time
}

// autovacuum reads continuationAutovacuumStatement after pg_stat_clear_snapshot(), so no snapshot
// of an earlier read is answered again.
func (d continuationDB) autovacuum(ctx context.Context) (autovacuumReading, error) {
	var reading autovacuumReading
	if _, err := d.conn.Exec(ctx, "select pg_stat_clear_snapshot()"); err != nil {
		return reading, fmt.Errorf("clear the statistics snapshot: %w", err)
	}
	if err := d.conn.QueryRow(ctx, continuationAutovacuumStatement).Scan(&reading.Count, &reading.Last); err != nil {
		return reading, fmt.Errorf("read autovacuum_count and last_autovacuum of public.issues: %w", err)
	}
	return reading, nil
}

// counters reads the two tables' counters after pg_stat_clear_snapshot(), so no snapshot of an
// earlier read is answered again, and then whether a session holds the maintenance lease
// (duty.LeaseHeld, the read of the very lock the maintenance pass takes), labelled as the reading
// of window, try, phase and read.
func (d continuationDB) counters(ctx context.Context, window string, try int, phase string, read int, opened int64) (counterReading, error) {
	reading := counterReading{Window: window, Try: try, Phase: phase, Read: read, OpenedUs: opened, Tables: map[string]tableCounters{}}
	if _, err := d.conn.Exec(ctx, "select pg_stat_clear_snapshot()"); err != nil {
		return reading, fmt.Errorf("clear the statistics snapshot: %w", err)
	}
	rows, err := d.conn.Query(ctx, continuationCountersStatement, continuationPassKey)
	if err != nil {
		return reading, fmt.Errorf("read the continuation tables' counters: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var counters tableCounters
		dest := []any{&name}
		for _, field := range counters.fields() {
			dest = append(dest, field)
		}
		if err := rows.Scan(append(dest, &reading.BoundaryUs)...); err != nil {
			return reading, fmt.Errorf("read the continuation tables' counters: %w", err)
		}
		reading.Tables[name] = counters
	}
	if err := rows.Err(); err != nil {
		return reading, err
	}
	reading.LeaseHeld, err = duty.LeaseHeld(ctx, d.conn, continuationLease)
	return reading, err
}

// boundary reads the boundary of the maintenance lease's duty_passes row, 0 where no pass has
// recorded one.
func (d continuationDB) boundary(ctx context.Context) (int64, error) {
	var boundary int64
	if err := d.conn.QueryRow(ctx, continuationBoundaryStatement, continuationPassKey).Scan(&boundary); err != nil {
		return 0, fmt.Errorf("read the maintenance pass's boundary: %w", err)
	}
	return boundary, nil
}

// active reads continuationActiveStatement: each statement a backend of the database but the
// run's own is running, "<its first 80 characters>", or "<...> (n backends)" where several run
// it; none on a quiet database.
func (d continuationDB) active(ctx context.Context) ([]string, error) {
	rows, err := d.conn.Query(ctx, continuationActiveStatement)
	if err != nil {
		return nil, fmt.Errorf("read the active backends in pg_stat_activity: %w", err)
	}
	defer rows.Close()
	var active []string
	for rows.Next() {
		var statement string
		var backends int
		if err := rows.Scan(&statement, &backends); err != nil {
			return nil, fmt.Errorf("read the active backends in pg_stat_activity: %w", err)
		}
		if backends > 1 {
			statement = fmt.Sprintf("%s (%d backends)", statement, backends)
		}
		active = append(active, statement)
	}
	return active, rows.Err()
}

// wal reads pg_stat_wal after pg_stat_clear_snapshot(), labelled at.
func (d continuationDB) wal(ctx context.Context, at string) (walReading, error) {
	reading := walReading{At: at}
	if _, err := d.conn.Exec(ctx, "select pg_stat_clear_snapshot()"); err != nil {
		return reading, fmt.Errorf("clear the statistics snapshot: %w", err)
	}
	if err := d.conn.QueryRow(ctx, continuationWALStatement).Scan(&reading.WALRecords, &reading.WALFPI, &reading.WALBytes); err != nil {
		return reading, fmt.Errorf("read pg_stat_wal: %w", err)
	}
	return reading, nil
}

// continuationSizes is one reading of the two tables' sizes with their indexes and TOAST
// (pg_total_relation_size), after sent requests.
type continuationSizes struct {
	Sent   int   `json:"sent"`
	Header int64 `json:"issue_continuations_bytes"`
	Keys   int64 `json:"issue_continuation_keys_bytes"`
	Total  int64 `json:"total_bytes"`
}

func (d continuationDB) sizes(ctx context.Context, sent int) (continuationSizes, error) {
	s := continuationSizes{Sent: sent}
	if err := d.conn.QueryRow(ctx, continuationSizesStatement).Scan(&s.Header, &s.Keys); err != nil {
		return s, fmt.Errorf("read the continuation tables' sizes: %w", err)
	}
	s.Total = s.Header + s.Keys
	return s, nil
}

// continuationSize is the largest continuation's size: its header and every column of its key
// rows, its keys alone, its key rows, its largest key row and its total.
type continuationSize struct {
	Bytes         int64 `json:"bytes"`
	KeyBytes      int64 `json:"key_bytes"`
	KeyRows       int64 `json:"key_rows"`
	ChunkRowBytes int64 `json:"chunk_row_bytes"`
	Total         int64 `json:"total"`
}

func (d continuationDB) largest(ctx context.Context) (continuationSize, error) {
	var size continuationSize
	var id string
	if err := d.conn.QueryRow(ctx, continuationLargestStatement).Scan(&id); err != nil {
		return size, fmt.Errorf("find the largest continuation: %w", err)
	}
	if err := d.conn.QueryRow(ctx, continuationSizeStatement, id).Scan(&size.Bytes, &size.KeyBytes, &size.KeyRows, &size.ChunkRowBytes, &size.Total); err != nil {
		return size, fmt.Errorf("read the largest continuation's size: %w", err)
	}
	return size, nil
}

// visibleCounts reads, as the server's read rule would for caller's personal agent token
// (access.VisibleProjectsSQL: the person, no broker token, an agent credential, listing no
// project), each project caller sees with its issues, the largest first.
func (d continuationDB) visibleCounts(ctx context.Context, caller string) ([]continuationProjectCount, error) {
	var sees []string
	var restricted, private, listed bool
	if err := d.conn.QueryRow(ctx, access.VisibleProjectsSQL, caller, false, true, []string(nil)).Scan(&sees, &restricted, &private, &listed); err != nil {
		return nil, fmt.Errorf("read the projects %s sees: %w", caller, err)
	}
	rows, err := d.conn.Query(ctx, continuationProjectCountsStatement, sees)
	if err != nil {
		return nil, fmt.Errorf("count the issues of the projects %s sees: %w", caller, err)
	}
	counted, err := pgx.CollectRows(rows, pgx.RowToStructByPos[continuationProjectCount])
	if err != nil {
		return nil, fmt.Errorf("count the issues of the projects %s sees: %w", caller, err)
	}
	slices.SortFunc(counted, func(a, b continuationProjectCount) int {
		return cmp.Or(b.Issues-a.Issues, strings.Compare(a.Key, b.Key))
	})
	return counted, nil
}

// continuationProjectCount is one project and its issues, by SQL.
type continuationProjectCount struct {
	Key    string `json:"key"`
	Issues int    `json:"issues"`
}

// ---- the judge ---------------------------------------------------------------------------------

// The judge's two groupings: by the cost run's forms (each line's User-Agent after
// continuationAgent), or by the continuation field of production's lines.
const (
	continuationByForm         = "form"
	continuationByContinuation = "continuation"
	// continuationNoField counts, under --by continuation, the lines that carry no continuation
	// field: an offset page, a page of another route.
	continuationNoField = "no continuation field"
)

// continuationForms are the cost run's nine timed groups, in the report's order: each list's first
// pages, its first pages on a heap a tenth of whose pages are dirtied (first-<list>-dirty10), the
// largest list's first pages in the one board order (first-issues-rank), and each list's second
// pages and its last pages.
var continuationForms = []string{
	"first-issues", "first-issues" + continuationDirtySuffix, "first-issues" + continuationRankSuffix, "second-issues", "last-issues",
	"first-project", "first-project" + continuationDirtySuffix, "second-project", "last-project",
}

// continuationGroup is one group of lines held to the read limits of dispatch://INFRA-6722: its
// lines, those of status 200, its 5xx (accessLine.fault), and the p50, p95 and p99 of elapsed_ms,
// by nearest rank (nearestRank), the definition every percentile of this harness takes.
type continuationGroup struct {
	Name      string   `json:"name"`
	Lines     int      `json:"lines"`
	Status200 int      `json:"status_200"`
	Faults    int      `json:"faults_5xx"`
	P50Ms     int64    `json:"p50_ms"`
	P95Ms     int64    `json:"p95_ms"`
	P99Ms     int64    `json:"p99_ms"`
	Failures  []string `json:"failures,omitempty"`
}

func newContinuationGroup(name string, lines []accessLine) continuationGroup {
	g := continuationGroup{Name: name, Lines: len(lines)}
	elapsed := make([]int64, len(lines))
	for i, l := range lines {
		elapsed[i] = l.ElapsedMs
		if l.Status == http.StatusOK && !l.Aborted {
			g.Status200++
		}
		if l.fault() {
			g.Faults++
		}
	}
	p := percentilesOf(elapsed)
	g.P50Ms, g.P95Ms, g.P99Ms = p.P50, p.P95, p.P99
	return g
}

// judgeLatency adds the group's failures of p95 and p99 against the read limits, and of no line.
func (g *continuationGroup) judgeLatency() {
	if g.Lines == 0 {
		g.Failures = append(g.Failures, "no line")
		return
	}
	if g.P95Ms > limitP95Ms {
		g.Failures = append(g.Failures, fmt.Sprintf("p95 %d ms is over %d ms", g.P95Ms, limitP95Ms))
	}
	if g.P99Ms > limitP99Ms {
		g.Failures = append(g.Failures, fmt.Sprintf("p99 %d ms is over %d ms", g.P99Ms, limitP99Ms))
	}
}

// judgeFaults adds the group's failure of more than one 5xx in 1,000.
func (g *continuationGroup) judgeFaults() {
	if g.Faults*limitFaultsPer > g.Lines {
		g.Failures = append(g.Failures, fmt.Sprintf("%d 5xx in %d is over 1 in %d", g.Faults, g.Lines, limitFaultsPer))
	}
}

// continuationGrowth is the growth verdict of one list: what its second and its last page read of
// the continuation, and its failures, judged on the key table's reads alone (the header read is
// one row on every page and stays its own figure): the last page reads at most two key rows and
// at most one chunk row's bytes more than the second page. The counters count whole blocks, so a
// chunk row's bytes are allowed as the whole blocks of 8,192 bytes they fill.
type continuationGrowth struct {
	List          string   `json:"list"`
	Second        pageRead `json:"second"`
	Last          pageRead `json:"last"`
	ChunkRowBytes int64    `json:"chunk_row_bytes"`
	AllowedBytes  int64    `json:"allowed_bytes"`
	Failures      []string `json:"failures,omitempty"`
}

// judgeGrowth is list's growth verdict from its second and last pages' reads, chunkRowBytes the
// bytes of the largest key row of its largest continuation.
func judgeGrowth(list string, second, last pageRead, chunkRowBytes int64) continuationGrowth {
	allowed := (max(chunkRowBytes, 1) + continuationBlockBytes - 1) / continuationBlockBytes * continuationBlockBytes
	g := continuationGrowth{List: list, Second: second, Last: last, ChunkRowBytes: chunkRowBytes, AllowedBytes: allowed}
	if more := last.Keys.Rows - second.Keys.Rows; more > 2 {
		g.Failures = append(g.Failures, fmt.Sprintf("the last page read %d key rows more than the second page, over the 2 allowed", more))
	}
	if more := last.Keys.Bytes - second.Keys.Bytes; more > allowed {
		g.Failures = append(g.Failures, fmt.Sprintf("the last page read %d bytes of %s more than the second page, over the %d of one chunk row", more, keysTable, allowed))
	}
	return g
}

// keyRows is n key rows, as a report says it.
func keyRows(n int64) string {
	if n == 1 {
		return "1 key row"
	}
	return strconv.FormatInt(n, 10) + " key rows"
}

// line is the growth verdict as the report says it: each page's reads of each table, and the
// verdict.
func (g continuationGrowth) line() string {
	verdict := "pass"
	if len(g.Failures) > 0 {
		verdict = "FAIL: " + strings.Join(g.Failures, "; ")
	}
	return fmt.Sprintf("%s: the second page read %s and %d bytes of %s and %d header rows and %d bytes of %s; the last page read %s and %d bytes of %s and %d header rows and %d bytes of %s: %s",
		g.List, keyRows(g.Second.Keys.Rows), g.Second.Keys.Bytes, keysTable, g.Second.Header.Rows, g.Second.Header.Bytes, headerTable,
		keyRows(g.Last.Keys.Rows), g.Last.Keys.Bytes, keysTable, g.Last.Header.Rows, g.Last.Header.Bytes, headerTable, verdict)
}

// judgeContinuationGrowth is the growth verdict of each list whose windows measure-second-<list>
// and measure-last-<list> windows holds, each at its last try, which must have measured its
// request.
func judgeContinuationGrowth(windows []counterWindow, chunkRowBytes int64) ([]continuationGrowth, error) {
	last := map[string]counterWindow{}
	for _, w := range windows {
		last[w.Name] = w
	}
	var growth []continuationGrowth
	for _, list := range []string{continuationIssues.Name, continuationProjectName} {
		second, okSecond := last["measure-second-"+list]
		final, okLast := last["measure-last-"+list]
		if !okSecond && !okLast {
			continue
		}
		if !okSecond || !okLast {
			return nil, fmt.Errorf("the counters hold one of the windows measure-second-%s and measure-last-%s, not both", list, list)
		}
		reads := make([]pageRead, 2)
		for i, w := range []counterWindow{second, final} {
			read, again, err := w.measure()
			if err != nil {
				return nil, err
			}
			if again != "" {
				return nil, fmt.Errorf("the window %s measured no request at its last try (%d): %s", w.Name, w.Try, again)
			}
			reads[i] = read
		}
		growth = append(growth, judgeGrowth(list, reads[0], reads[1], chunkRowBytes))
	}
	return growth, nil
}

// continuationVerdict is the judge's verdict over a file of access lines and, for the cost run,
// its measurements: each group, the two groups together under --by continuation, the lines in no
// group by their form or reason, each list's growth, and whether all of it passed.
type continuationVerdict struct {
	By       string               `json:"by"`
	Groups   []continuationGroup  `json:"groups"`
	Together *continuationGroup   `json:"together,omitempty"`
	Outside  map[string]int       `json:"outside_the_groups,omitempty"`
	Growth   []continuationGrowth `json:"growth,omitempty"`
	Passed   bool                 `json:"passed"`
}

// judgeContinuationLines groups lines and holds each group to the read limits. Under --by form
// (the cost run's) the groups are its nine forms, each passing only with exactly
// continuationRequests answers, every one of status 200, p95 at most 300 ms and p99 at most 1 s of
// elapsed_ms; a line of another form of the run (its walks, its measurements, its preflight) is
// counted outside the groups, and a line of no form of the run is passed over. Under --by
// continuation (production's) the groups are the first pages (continuation=first) and the later
// pages (continuation=later), each held to p95 and p99 and to at most one 5xx in 1,000, as are the
// two together; a line with no continuation field, such as an offset page whose query_keys name
// continuation, is in neither.
func judgeContinuationLines(lines []accessLine, by string) (continuationVerdict, error) {
	v := continuationVerdict{By: by, Outside: map[string]int{}}
	grouped := map[string][]accessLine{}
	var names []string
	switch by {
	case continuationByForm:
		names = continuationForms
		for _, l := range lines {
			form, ok := strings.CutPrefix(l.UserAgent, continuationAgent)
			switch {
			case !ok:
			case slices.Contains(names, form):
				grouped[form] = append(grouped[form], l)
			default:
				v.Outside[form]++
			}
		}
	case continuationByContinuation:
		names = []string{accesslog.ContinuationFirst, accesslog.ContinuationLater}
		for _, l := range lines {
			if slices.Contains(names, l.Continuation) {
				grouped[l.Continuation] = append(grouped[l.Continuation], l)
			} else {
				v.Outside[continuationNoField]++
			}
		}
	default:
		return v, fmt.Errorf("--by %q is neither %s nor %s", by, continuationByForm, continuationByContinuation)
	}
	for _, name := range names {
		g := newContinuationGroup(name, grouped[name])
		g.judgeLatency()
		if by == continuationByForm && (g.Lines != continuationRequests || g.Status200 != continuationRequests) {
			g.Failures = append(g.Failures, fmt.Sprintf("%d answers, %d of status 200, not exactly %d answers of status 200", g.Lines, g.Status200, continuationRequests))
		}
		if by == continuationByContinuation {
			g.judgeFaults()
		}
		v.Groups = append(v.Groups, g)
	}
	if by == continuationByContinuation {
		together := newContinuationGroup("first and later", slices.Concat(grouped[names[0]], grouped[names[1]]))
		together.judgeFaults()
		v.Together = &together
	}
	v.settle()
	return v, nil
}

// addGrowth adds each list's growth verdict to v, which then passes only where they pass too.
func (v *continuationVerdict) addGrowth(growth []continuationGrowth) {
	v.Growth = append(v.Growth, growth...)
	v.settle()
}

// settle sets Passed: every group, the two together and every growth verdict passed.
func (v *continuationVerdict) settle() {
	v.Passed = true
	for _, g := range v.Groups {
		v.Passed = v.Passed && len(g.Failures) == 0
	}
	if v.Together != nil && len(v.Together.Failures) > 0 {
		v.Passed = false
	}
	for _, g := range v.Growth {
		v.Passed = v.Passed && len(g.Failures) == 0
	}
}

// failures names what failed, for the verdict's last line.
func (v continuationVerdict) failures() []string {
	var failed []string
	for _, g := range v.Groups {
		if len(g.Failures) > 0 {
			failed = append(failed, g.Name+": "+strings.Join(g.Failures, ", "))
		}
	}
	if v.Together != nil && len(v.Together.Failures) > 0 {
		failed = append(failed, v.Together.Name+": "+strings.Join(v.Together.Failures, ", "))
	}
	for _, g := range v.Growth {
		if len(g.Failures) > 0 {
			failed = append(failed, "the growth of "+g.List+": "+strings.Join(g.Failures, ", "))
		}
	}
	return failed
}

// writeContinuationVerdict writes the verdict as Markdown: a row for each group, the lines outside
// the groups, each list's growth, and last the line `continuation-judge: PASS` or
// `continuation-judge: FAIL: <what failed>`.
func writeContinuationVerdict(w io.Writer, v continuationVerdict) error {
	var b strings.Builder
	fmt.Fprintf(&b, "Grouped by %s; p50, p95 and p99 of elapsed_ms by nearest rank.\n\n", v.By)
	b.WriteString("| group | lines | status 200 | 5xx | p50 ms | p95 ms | p99 ms | verdict |\n| --- | ---: | ---: | ---: | ---: | ---: | ---: | --- |\n")
	groups := v.Groups
	if v.Together != nil {
		groups = append(slices.Clone(groups), *v.Together)
	}
	for _, g := range groups {
		verdict := "pass"
		if len(g.Failures) > 0 {
			verdict = "FAIL: " + strings.Join(g.Failures, "; ")
		}
		fmt.Fprintf(&b, "| %s | %d | %d | %d | %d | %d | %d | %s |\n", g.Name, g.Lines, g.Status200, g.Faults, g.P50Ms, g.P95Ms, g.P99Ms, verdict)
	}
	if len(v.Outside) > 0 {
		b.WriteString("\nOutside the groups:")
		for _, name := range slices.Sorted(maps.Keys(v.Outside)) {
			fmt.Fprintf(&b, " %s %d;", name, v.Outside[name])
		}
		b.WriteString("\n")
	}
	if len(v.Growth) > 0 {
		b.WriteString("\nThe growth, on the key table's reads alone:\n\n")
		for _, g := range v.Growth {
			fmt.Fprintf(&b, "- %s\n", g.line())
		}
	}
	if v.Passed {
		b.WriteString("\ncontinuation-judge: PASS\n")
	} else {
		fmt.Fprintf(&b, "\ncontinuation-judge: FAIL: %s\n", strings.Join(v.failures(), "; "))
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// readContinuationLog reads the access lines of the file at path.
func readContinuationLog(path string) ([]accessLine, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	lines, err := readAccessLog(f, time.Time{}, time.Time{})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return lines, nil
}

// errContinuationVerdict is the error of a judge, a cost run or a check that ran and failed, after
// it printed its verdict.
var errContinuationVerdict = errors.New("the verdict failed")

// runContinuationJudge is `loadgen continuation-judge` (README.md, "The continuation cost run in a
// Job"): the verdict over a file of access lines, by the cost run's forms or by production's
// continuation field, with the cost run's measurements where -counters names them. It exits
// non-zero on a failed verdict.
func runContinuationJudge(args []string) error {
	fs := flag.NewFlagSet("continuation-judge", flag.ExitOnError)
	linesPath := fs.String("lines", "", "a file of Dispatch's access lines: a step's dispatch.log, or production's textPayload, one line each")
	by := fs.String("by", "", "form: the cost run's nine forms by User-Agent; continuation: production's first and later pages by the continuation field")
	countersPath := fs.String("counters", "", "with --by form: the cost run's table-counters.tsv, whose windows measure-second-<list> and measure-last-<list> the growth verdict reads")
	chunkRowBytes := fs.Int64("chunk-row-bytes", 0, "with -counters: the bytes of a chunk row the growth verdict allows (summary.json's largest_continuation.chunk_row_bytes)")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if *linesPath == "" || fs.NArg() > 0 {
		return errors.New("continuation-judge takes -lines <file> and -by form|continuation, and no argument")
	}
	if *countersPath != "" && (*by != continuationByForm || *chunkRowBytes <= 0) {
		return errors.New("-counters is the cost run's, which takes --by form and a positive -chunk-row-bytes")
	}
	lines, err := readContinuationLog(*linesPath)
	if err != nil {
		return err
	}
	verdict, err := judgeContinuationLines(lines, *by)
	if err != nil {
		return err
	}
	if *countersPath != "" {
		f, err := os.Open(*countersPath)
		if err != nil {
			return err
		}
		readings, err := readCounterReadings(f)
		_ = f.Close()
		if err != nil {
			return err
		}
		growth, err := judgeContinuationGrowth(counterWindows(readings), *chunkRowBytes)
		if err != nil {
			return err
		}
		verdict.addGrowth(growth)
	}
	fmt.Printf("%s: %d access lines\n\n", *linesPath, len(lines))
	if err := writeContinuationVerdict(os.Stdout, verdict); err != nil {
		return err
	}
	if !verdict.Passed {
		return errContinuationVerdict
	}
	return nil
}

// ---- the quiet gate ----------------------------------------------------------------------------

// quietWait is one wait of the quiet gate, as summary.json and report.md hold it: the timed phase
// it came before, how many quiet reads in a row it waited for, when it started, how long it took
// and over how many reads, whether the database went quiet, and the last statements it saw active
// (each one's first 80 characters, continuationActiveStatement) with when it read them.
type quietWait struct {
	Phase        string     `json:"phase"`
	Window       int        `json:"quiet_reads_needed"`
	Started      time.Time  `json:"started"`
	Seconds      float64    `json:"seconds"`
	Reads        int        `json:"reads"`
	Quiet        bool       `json:"quiet"`
	LastActive   []string   `json:"last_active,omitempty"`
	LastActiveAt *time.Time `json:"last_active_at,omitempty"`
}

// lastSeen names the last statements the wait saw active and when it read them, "none" where it
// saw none.
func (w quietWait) lastSeen() string {
	if w.LastActiveAt == nil {
		return "none"
	}
	return quotedStatements(w.LastActive) + " at " + w.LastActiveAt.Format(time.RFC3339)
}

// stillActive says what a wait that reached the bound with quiet reads in a row last saw: the
// statements its last read saw active, or, where its last reads were quiet but fewer than it waits
// for, the last it saw before them.
func (w quietWait) stillActive(quiet int) string {
	switch {
	case w.LastActiveAt == nil:
		return fmt.Sprintf("though no read saw a statement active: its %d quiet reads are short of the %d it waits for", quiet, w.Window)
	case quiet == 0:
		return "still active at its last read: " + quotedStatements(w.LastActive)
	}
	return fmt.Sprintf("its last %d reads quiet, short of the %d it waits for; the last active statements it saw: %s", quiet, w.Window, w.lastSeen())
}

// quotedStatements is statements, each in backquotes, "none" for none.
func quotedStatements(statements []string) string {
	if len(statements) == 0 {
		return "none"
	}
	return "`" + strings.Join(statements, "`, `") + "`"
}

// quietGate holds each timed phase of the cost run until the database Dispatch serves is quiet.
// After the reset, Dispatch's own loops can still be catching up on the seed, and a phase timed
// beside them measures them too, not a server at rest with the same data (negative-control-1 of
// dispatch://INFRA-7641). seed-finish waits for the outbox and the block-index backfill alone, and
// the box-level gate (loadgen box-busy) reads the whole node's /proc/stat, which the Job's node
// shares with other pods, so the gate reads the database's own backends. read answers the
// statements active in them but the run's own (continuationDB.active); now and sleep are the
// clock it waits on; out takes its lines. bound is the most the run's waits take together
// (-quiet-wait), waited what they have taken so far, and waits each wait made.
type quietGate struct {
	read   func(ctx context.Context) ([]string, error)
	now    func() time.Time
	sleep  func(ctx context.Context, d time.Duration) bool
	out    io.Writer
	bound  time.Duration
	waited time.Duration
	waits  []quietWait
}

// wait waits before phase until quietFirstReads reads in a row, quietEvery apart, see no backend
// of the database active but the run's own, for the run's first wait, or quietLaterReads for each
// later one; a read that sees one starts the count again. It answers when it found the database
// quiet, and records the wait in waits, quiet or not. Once the run's waits together reach bound
// with the database not yet quiet, it ends with an error that is no verdict (a harness failure)
// and names the phase, the bound and the statements it last saw active, so no phase is timed on a
// busy database. It says that it waits at its first read and at most once each quietSayEvery
// after, and says so once more when the database is quiet.
func (g *quietGate) wait(ctx context.Context, phase string) (time.Time, error) {
	window := quietLaterReads
	if len(g.waits) == 0 {
		window = quietFirstReads
	}
	start := g.now()
	w := quietWait{Phase: phase, Window: window, Started: start.UTC()}
	var said time.Time
	for quiet := 0; ; {
		active, err := g.read(ctx)
		if err != nil {
			return time.Time{}, fmt.Errorf("before %s: %w", phase, err)
		}
		at := g.now()
		took := at.Sub(start)
		w.Reads++
		w.Seconds = took.Round(100 * time.Millisecond).Seconds()
		if len(active) > 0 {
			quiet = 0
			seen := at.UTC()
			w.LastActive, w.LastActiveAt = active, &seen
		} else {
			quiet++
		}
		if quiet == window {
			w.Quiet = true
			g.record(w, took)
			fmt.Fprintf(g.out, "continuation-cost: before %s: the database is quiet: %d reads in a row saw no other backend active, after %s and %d reads; the last active statements it saw: %s\n",
				phase, window, seconds(took), w.Reads, w.lastSeen())
			return at, nil
		}
		if w.Reads == 1 || !at.Before(said.Add(quietSayEvery)) {
			said = at
			fmt.Fprintf(g.out, "continuation-cost: before %s: waiting until %d reads in a row, %s apart, see no other backend of the database active: %s waited of the run's %s, %d quiet reads in a row; active now: %s\n",
				phase, window, quietEvery, seconds(g.waited+took), seconds(g.bound), quiet, quotedStatements(active))
		}
		if g.waited+took >= g.bound {
			g.record(w, took)
			return time.Time{}, fmt.Errorf("before %s the database Dispatch serves did not go quiet: the run's waits together reached -quiet-wait's %s, this one %d reads over %s, %s",
				phase, seconds(g.bound), w.Reads, seconds(took), w.stillActive(quiet))
		}
		if !g.sleep(ctx, quietEvery) {
			return time.Time{}, ctx.Err()
		}
	}
}

// record keeps w and adds the time it took to what the run's waits have taken.
func (g *quietGate) record(w quietWait, took time.Duration) {
	g.waits = append(g.waits, w)
	g.waited += took
}

// ---- continuation-cost ---------------------------------------------------------------------------

// continuationCostSummary is summary.json: the run's inputs, the preflight's counts, the bound of
// the waits for a quiet database and each wait, the pages of issues at the start of each
// first-page phase and dirty group, the autovacuum of issues the run waited for, each list's
// figures, the sizes, and the judge's verdict once it ran. It is written again as each phase ends,
// after each wait and after each reading of issues' pages.
type continuationCostSummary struct {
	Phase                 string                     `json:"phase"`
	Started               time.Time                  `json:"started"`
	BaseURL               string                     `json:"base_url"`
	Caller                string                     `json:"caller"`
	ExpectTotal           int                        `json:"expect_total,omitempty"`
	Projects              []continuationProjectCount `json:"projects"`
	QuietWaitBoundSeconds int64                      `json:"quiet_wait_bound_s"`
	QuietWaits            []quietWait                `json:"quiet_waits,omitempty"`
	IssuesVisibility      []issuesVisibility         `json:"issues_visibility,omitempty"`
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
// issue task progress issues=178440`, about 23 minutes after the boot), and the autovacuum that
// the migration of dispatch://INFRA-7641 sets on issues keeps the visibility map set between
// writes, so these readings say how much of the heap an index-only scan of issues finds
// all-visible at each phase.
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
	_, err = r.client.firstPages(ctx, list, list.firstTarget(), phase)
	return err
}

// rankFirstPages sends continuationRequests first pages of list with continuation=true in the one
// board order (rankFirstTarget, form first-<list>-rank) once the database is quiet: each keeps the
// list in that order, which the judge holds to the same read limits as the other groups.
func (r *continuationCost) rankFirstPages(ctx context.Context, list continuationList) error {
	phase := "first-" + list.Name + continuationRankSuffix
	if _, err := r.quiet(ctx, phase); err != nil {
		return err
	}
	_, err := r.client.firstPages(ctx, list, list.rankFirstTarget(), phase)
	return err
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
// (readIssuesPages), then its dirty group (dirtyGroup), the last list's followed by the wait for
// one autovacuum of issues, then the measurements of its pages' reads; and the judge.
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
// Job"): the preflight, the timed phases of the largest list and then of the project's list, each
// held until the database is quiet (quietGate), with a reading of the pages of issues at each
// first-page phase, the largest list's first pages in the one board order after its phases
// (rankFirstPages), a dirty group of first pages after each list's phases (dirtyGroup of
// continuationCost) and the wait for one autovacuum of issues after the last, the measurements of
// each list, and the judge over the server's access log. It exits non-zero on a failed verdict,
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
		summary: continuationCostSummary{Started: time.Now().UTC(), BaseURL: baseURL, Caller: *caller, ExpectTotal: *expectTotal,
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

// ---- continuation-check ------------------------------------------------------------------------

// continuationCheck is `loadgen continuation-check` against a deployment: with expectUnknown, the
// negative control a build before the merge answers; else the fleet gate on /healthz and the walk
// of the project's list. carries answers whether commit carries merge; out takes every line the
// check prints, none of which holds the bearer or a page_token's value.
type continuationCheck struct {
	client        *continuationClient
	project       string
	merge         string
	expectUnknown bool
	carries       func(merge, commit string) (bool, error)
	out           io.Writer
}

// say prints one line of the check.
func (c continuationCheck) say(format string, args ...any) {
	fmt.Fprintf(c.out, "continuation-check: "+format+"\n", args...)
}

// verdict prints the check's last line and answers whether it passed.
func (c continuationCheck) verdict(failures []string) bool {
	if len(failures) == 0 {
		c.say("PASS")
		return true
	}
	c.say("FAIL: %s", strings.Join(failures, "; "))
	return false
}

// run is the check. Its error is a check that could not run (a read that did not answer, an
// ancestry that git could not read); a check that ran answers its verdict.
func (c continuationCheck) run(ctx context.Context) (bool, error) {
	project := url.QueryEscape(c.project)
	h, err := c.client.healthz(ctx)
	if err != nil {
		return false, err
	}
	c.say("GET /healthz: commit %s, fleet_commit %s", h.Commit, h.fleet())
	if c.expectUnknown {
		return c.unknown(ctx, project)
	}
	if h.FleetCommit == nil {
		return c.verdict([]string{"fleet_commit null: no announcement that every live process serves one build, so the walk does not start"}), nil
	}
	ok, err := c.carries(c.merge, *h.FleetCommit)
	if err != nil {
		return false, err
	}
	if !ok {
		return c.verdict([]string{fmt.Sprintf("fleet_commit %s does not carry the merge %s, so the walk does not start", *h.FleetCommit, c.merge)}), nil
	}
	// Whether each commit the reads answer carries the merge, so git judges each one once.
	carried := map[string]bool{}
	failure, err := c.fleetReads(ctx, "before the walk", carried)
	if err != nil {
		return false, err
	}
	if failure != "" {
		return c.verdict([]string{failure + ", so the walk does not start"}), nil
	}
	var failures []string
	first := "/api/v2/issues?project=" + project + "&limit=" + strconv.Itoa(continuationLimit) + "&continuation=true"
	walk, err := c.client.walk(ctx, first, "check-walk")
	switch {
	case err != nil && walk.Pages == 0:
		return false, err
	case err != nil:
		failures = append(failures, fmt.Sprintf("the walk of %s stopped: %v", "GET "+first, err))
	default:
		seen := make(map[string]int, len(walk.Keys))
		var repeated []string
		for _, key := range walk.Keys {
			if seen[key]++; seen[key] == 2 {
				repeated = append(repeated, key)
			}
		}
		c.say("the walk of GET %s: %d pages, %d keys, %d distinct, the first page's total %d", first, walk.Pages, len(walk.Keys), len(seen), walk.Total)
		if len(repeated) > 0 {
			failures = append(failures, fmt.Sprintf("%d keys came more than once, among them %s", len(repeated), strings.Join(repeated[:min(5, len(repeated))], ", ")))
		}
		if len(walk.Keys) != walk.Total {
			failures = append(failures, fmt.Sprintf("the walk read %d keys where the first page's total is %d", len(walk.Keys), walk.Total))
		}
	}
	plain := "/api/v2/issues?project=" + project + "&limit=50"
	page, err := c.client.get(ctx, plain, "check-plain")
	if err != nil {
		return false, err
	}
	switch {
	case page.Status != http.StatusOK:
		failures = append(failures, fmt.Sprintf("GET %s answered %s", plain, page.answer()))
	case page.Next != "":
		failures = append(failures, fmt.Sprintf(`GET %s, without continuation, carries a rel="next" link`, plain))
	default:
		c.say(`GET %s: 200 with no rel="next"`, plain)
	}
	failure, err = c.fleetReads(ctx, "after the walk", carried)
	if err != nil {
		return false, err
	}
	if failure != "" {
		failures = append(failures, failure)
	}
	return c.verdict(failures), nil
}

// fleetReads reads /healthz continuationHealthzReads times, each over a new connection, and
// answers the failure of a read whose commit does not carry the merge, "" where each carries it.
// carried holds whether each commit judged so far carries the merge, which fleetReads adds to, so
// each distinct commit is judged once (c.carries, a git merge-base) over all of the check's reads.
func (c continuationCheck) fleetReads(ctx context.Context, when string, carried map[string]bool) (string, error) {
	commits := map[string]int{}
	var lacking []string
	for range continuationHealthzReads {
		h, err := c.client.healthz(ctx)
		if err != nil {
			return "", err
		}
		commits[h.Commit]++
		ok, judged := carried[h.Commit]
		if !judged {
			if ok, err = c.carries(c.merge, h.Commit); err != nil {
				return "", err
			}
			carried[h.Commit] = ok
		}
		if !ok && !slices.Contains(lacking, h.Commit) {
			lacking = append(lacking, h.Commit)
		}
	}
	var counted []string
	for _, commit := range slices.Sorted(maps.Keys(commits)) {
		counted = append(counted, fmt.Sprintf("%s ×%d", commit, commits[commit]))
	}
	c.say("%d reads of /healthz %s answered the commits %s", continuationHealthzReads, when, strings.Join(counted, ", "))
	if len(lacking) > 0 {
		return fmt.Sprintf("reads of /healthz %s answered %s, which does not carry the merge %s", when, strings.Join(lacking, " and "), c.merge), nil
	}
	return "", nil
}

// unknown is the negative control a build before the merge answers: GET /api/v2/issues with
// continuation=true refused 400 QUERY_KEY_UNKNOWN, naming continuation as the key it does not
// declare.
func (c continuationCheck) unknown(ctx context.Context, project string) (bool, error) {
	target := "/api/v2/issues?project=" + project + "&limit=1&continuation=true"
	page, err := c.client.get(ctx, target, "check-unknown")
	if err != nil {
		return false, err
	}
	named := ""
	if page.Key != "" {
		named = " naming " + page.Key
	}
	c.say("GET %s answered %s%s", target, page.answer(), named)
	if page.Status == http.StatusBadRequest && page.Code == "QUERY_KEY_UNKNOWN" && page.Key == "continuation" && !slices.Contains(page.Declared, "continuation") {
		return c.verdict(nil), nil
	}
	return c.verdict([]string{"the build does not refuse continuation=true as a key it does not declare (400 QUERY_KEY_UNKNOWN naming continuation)"}), nil
}

// gitCarries answers whether commit carries merge in the checkout at repo: git merge-base
// --is-ancestor, whose 1 is no and whose other failures (a commit the checkout lacks) are errors.
func gitCarries(repo string) func(merge, commit string) (bool, error) {
	return func(merge, commit string) (bool, error) {
		if commit == "" {
			return false, nil
		}
		err := exec.Command("git", "-C", repo, "merge-base", "--is-ancestor", merge, commit).Run()
		var exit *exec.ExitError
		switch {
		case err == nil:
			return true, nil
		case errors.As(err, &exit) && exit.ExitCode() == 1:
			return false, nil
		}
		return false, fmt.Errorf("git merge-base --is-ancestor %s %s in %s: %w (fetch both commits)", merge, commit, repo, err)
	}
}

// runContinuationCheck is `loadgen continuation-check` (README.md, "The continuation cost run in a
// Job", and plan section 12 of dispatch://INFRA-7641): the walk of one project's list to its end
// against a live deployment behind the fleet gate, or with --expect-unknown the negative control
// of a build before the merge. It prints counts, commits and statuses, never a token, and exits
// non-zero on a failed verdict.
func runContinuationCheck(args []string) error {
	fs := flag.NewFlagSet("continuation-check", flag.ExitOnError)
	base := fs.String("base-url", "", "the deployment's base URL (DISPATCH_URL)")
	tokenFile := fs.String("token-file", "", "file holding the caller's bearer (DISPATCH_TOKEN_FILE)")
	project := fs.String("project", "", "the project of the walked list (?project=)")
	expectUnknown := fs.Bool("expect-unknown", false, "the negative control of a build before the merge: continuation=true must be refused 400 QUERY_KEY_UNKNOWN")
	merge := fs.String("merge", "", "the merge commit that fleet_commit and each read's commit must carry (required without --expect-unknown)")
	repo := fs.String("repo", ".", "a checkout holding the merge and the deployment's commits, for git merge-base --is-ancestor")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *base == "" || *project == "" || (!*expectUnknown && *merge == "") {
		return errors.New("continuation-check takes --base-url, --token-file, --project and, without --expect-unknown, --merge")
	}
	var token string
	if err := readRequiredCredentials(credentialFile{"--token", "--token-file", *tokenFile, &token}); err != nil {
		return err
	}
	check := continuationCheck{
		client: newContinuationClient(*base, token), project: *project, merge: *merge, expectUnknown: *expectUnknown,
		carries: gitCarries(*repo), out: os.Stdout,
	}
	passed, err := check.run(context.Background())
	if err != nil {
		return err
	}
	if !passed {
		return errContinuationVerdict
	}
	return nil
}
