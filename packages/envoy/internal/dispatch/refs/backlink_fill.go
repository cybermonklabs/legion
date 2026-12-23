package refs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	backlinkFillAloneLinks = 20_000
	backlinkFillAloneTotal = 228_000
)

const backlinkIssueLinksSQL = `
	with links (key, n) as (
		select coalesce(r.key, b.key), coalesce(r.n, 0) + coalesce(b.n, 0)
		from (select to_id, pg_catalog.count(*) from public.refs where to_kind = 'issue' group by to_id) r (key, n)
		full join (select to_id, pg_catalog.count(*) from public.block_refs where to_kind = 'issue' group by to_id) b (key, n)
		on b.key = r.key
	)`

var backlinkFillRankSQL = backlinkIssueLinksSQL + `, ranked (key, n, total) as (
		select i.key, coalesce(links.n, 0),
			pg_catalog.sum(coalesce(links.n, 0)) over (order by coalesce(links.n, 0) desc, i.key collate "C" rows unbounded preceding)
		from public.issues i
		left join links on links.key = i.key
	)
	select r.key, r.n >= ` + strconv.Itoa(backlinkFillAloneLinks) + ` and r.total <= ` + strconv.Itoa(backlinkFillAloneTotal) + `
	from ranked r
	where not exists (select 1 from public.issue_backlink_counts c where c.issue_key = r.key and c.definition_id = $1 and c.part = '')
	order by r.n desc, r.key collate "C"`

const backlinkFillSlotNamespace int32 = 0x46494C4C

const backlinkFillSlotSQL = `
	select s.slot from pg_catalog.generate_series(0, $3::int - 1) s (slot)
	where case when pg_catalog.pg_try_advisory_xact_lock_shared($1, pg_catalog.hashtext($2::text || ':gate'))
		then pg_catalog.pg_try_advisory_xact_lock($1, pg_catalog.hashtext($2::text || ':' || s.slot::text)) end
	limit 1`

const backlinkFillReserveSQL = `select pg_catalog.pg_try_advisory_xact_lock($1, pg_catalog.hashtext($2::text || ':reserve'))`

const backlinkFillGateSQL = `select pg_catalog.pg_advisory_xact_lock($1, pg_catalog.hashtext($2::text || ':gate'))`

const backlinkFillEverySlotSQL = `
	select pg_catalog.count(*)::int from pg_catalog.generate_series(0, $3::int - 1) s (slot)
	where pg_catalog.pg_try_advisory_xact_lock($1, pg_catalog.hashtext($2::text || ':' || s.slot::text))`

const backlinkFillBackOff = 250 * time.Millisecond

const backlinkFillEndedSQL = `select fill_ended_at is not null from public.issue_backlink_count_definitions where id = $1`

const backlinkFillReadySQL = `select public.issue_backlink_fill_ready($1, $2)`

type backlinkFillProbe struct {
	issues []backlinkFillIssue
	next   int
	keys   []string
}

func (p *backlinkFillProbe) ready(ctx context.Context, worker *BacklinkWorker) (bool, error) {
	if len(p.issues) == 0 {
		return true, nil
	}
	p.keys = p.keys[:0]
	for range min(len(p.issues), backlinkFillClaimChunk) {
		issue := p.issues[p.next].key
		p.next = (p.next + 1) % len(p.issues)
		cut := worker.cut[issue]
		if !backlinkIssueHeld(issue) && (cut == nil || !cut.due.After(worker.now())) {
			p.keys = append(p.keys, issue)
		}
	}
	if len(p.keys) == 0 {
		return false, nil
	}
	var ready bool
	if err := worker.Pool.QueryRow(ctx, backlinkFillReadySQL, worker.Definition, p.keys).Scan(&ready); err != nil {
		return false, fmt.Errorf("probe missing counts of backlink definition %s: %w", worker.Definition, err)
	}
	return ready, nil
}

// RunBacklinkFill runs the fill of identity's definition until ctx ends, each round with passes
// passes at once: for each definition the process holds whose fill has not ended, a round of the
// fill at once, again at once after a round that counted an issue, or that counted or cut the
// issue it retried and left another whose retry is due (below), and did not end the fill, and at
// each of these:
//
//   - the registration of a definition the process did not hold (BacklinkIdentity.Refresh), which
//     is how soon it starts the fill of a definition the process comes to hold, and the one signal
//     it waits for once the fill has ended;
//   - after a round that counted nothing and did not end the fill, and only then, the release of a
//     claim (a notice on BacklinkCountsChannel or BacklinkClaimsChannel,
//     BacklinkIdentity.CountCommitted, a pass of this process's mark loop that counted an issue, or
//     a change of the registry's members, which the mark loop passes on, RunBacklinkMarks) or of
//     the issue hold (ReleaseBacklinkIssues): the issues the round skipped are held by count
//     passes, which let their claims go as they commit or as their process ends, or by the hold,
//     and each round reads every issue's links again (backlinkFillRankSQL), so it runs one only
//     once something it skipped may be free; a round that skipped nothing and left only issues
//     whose retry is not yet due (below) waits for none of these;
//   - after such a zero-progress round, a BacklinkProbeTick timer probes at most
//     backlinkFillClaimChunk remembered keys through their primary keys, rotating through them.
//     A freed claim, a count stored elsewhere, or a removed issue starts another round without
//     relying on a notice. A probe that finds every key still held ranks no links.
//   - after a round that failed, which it logs, or whose end a later commit refused (endFill), and
//     only then, a wait that starts at backlinkRetryFirst and doubles with each such round in a
//     row up to backlinkRetryMax;
//   - after a round that counted nothing and left an issue whose retry is not yet due, and only
//     then, the moment the first such retry is due.
//
// A round goes on past an issue whose count, or whose wait at the fill's gate, the count's
// statement bound ended (SQLSTATE 57014), which keeps its marks and has no count stored. The
// worker tries that issue again no sooner than its retry is due (cutAt), one such issue a round,
// listed after every other issue, so that it ranks the issues again between two of them; those
// waits are the worker's own. A retried issue that another worker's claim or the issue hold holds
// is skipped as any other issue is, and the fill waits for a release before it retries the next.
// A round whose rank no longer holds such an issue, since a count of it is stored, forgets it.
//
// The end of each round that counted an issue, each of whose counts committed and let its issue's
// claim go, wakes a mark loop whose last pass skipped an issue a claim held (RunBacklinkMarks), as
// a count's release notice does, whether or not the hub's connection is up. Each round that finds
// the fill ended, by its own end or by an end before it, wakes a sweep loop whose last attempt the
// unended fill held (RunBacklinkSweep), so the day's sweep starts at the fill's end. A round
// refused because the definition is no longer registered (ErrBacklinkCatalogMoved) wakes the
// identity loop (RunBacklinkIdentity). While the process holds no definition it fills nothing.
func RunBacklinkFill(ctx context.Context, identity *BacklinkIdentity, passes int) {
	runBacklinkFillOn(ctx, clock.Real(), identity, passes)
}

func runBacklinkFillOn(ctx context.Context, c clock.Clock, identity *BacklinkIdentity, passes int) {
	retry := duty.Backoff{First: backlinkRetryFirst, Max: backlinkRetryMax}
	var worker *BacklinkWorker
	var cutRetry clock.Timer
	var probeTimer clock.Timer
	probe := backlinkFillProbe{keys: make([]string, 0, backlinkFillClaimChunk)}
	defer func() {
		if cutRetry != nil {
			cutRetry.Stop()
		}
		if probeTimer != nil {
			probeTimer.Stop()
		}
	}()
	for {
		identity.fillRegistered.clear()
		identity.fillCommitted.clear()
		freed := backlinkHoldFreed.wait()
		var committed, unheld <-chan struct{}
		var again, due, probing <-chan time.Time
		if definition, ok := identity.Current(); ok {
			if worker == nil || worker.Definition != definition.ID {
				worker = identity.worker(definition)
				worker.clock = c
			}
			round, err := worker.fill(ctx, passes)
			if ctx.Err() != nil {
				return
			}
			if round.counted > 0 {
				identity.released.signal()
			}
			if round.ended {
				identity.filled.signal()
			}
			switch {
			case err != nil:
				worker.logger().Error("dispatch: backlink count fill", "definition", worker.Definition, "error", err)
				identity.catalogMovedBy(err)
				again = time.After(retry.Next())
			case round.ended:
				retry.Reset()
			case round.counted > 0 || round.cutDue:
				retry.Reset()
				continue
			case round.refused:
				again = time.After(retry.Next())
			default:
				retry.Reset()
				if round.cut == 0 || round.skipped > 0 {
					committed, unheld = identity.fillCommitted, freed
					probe.issues, probe.next = round.unfinished, 0
					probeTimer = c.NewTimer(BacklinkProbeTick)
					probing = probeTimer.C()
				}
				if round.cut > 0 {
					cutRetry = c.NewTimerAt(round.due)
					due = cutRetry.C()
				}
			}
		}
	wait:
		for {
			select {
			case <-ctx.Done():
				return
			case <-identity.fillRegistered:
			case <-committed:
			case <-unheld:
			case <-again:
			case <-due:
			case <-probing:
				ready, err := probe.ready(ctx, worker)
				if err != nil {
					worker.logger().Error("dispatch: backlink fill liveness probe", "definition", worker.Definition, "error", err)
				}
				if err == nil && !ready {
					probeTimer.Reset(BacklinkProbeTick)
					continue
				}
			}
			break wait
		}
		if probeTimer != nil {
			probeTimer.Stop()
			probeTimer = nil
		}
		if cutRetry != nil {
			cutRetry.Stop()
			cutRetry = nil
		}
	}
}

type backlinkFillRound struct {
	counted, cut, skipped int
	due                   time.Time
	cutDue                bool
	ended, refused        bool
	unfinished            []backlinkFillIssue
}

func (r *backlinkFillRound) leaveCut(due time.Time) {
	if r.cut == 0 || due.Before(r.due) {
		r.due = due
	}
	r.cut++
}

func (w *BacklinkWorker) fill(ctx context.Context, passes int) (backlinkFillRound, error) {
	var round backlinkFillRound
	switch err := w.Pool.QueryRow(ctx, backlinkFillEndedSQL, w.Definition).Scan(&round.ended); {
	case errors.Is(err, pgx.ErrNoRows):
		return round, fmt.Errorf("fill backlink count definition %s: %w", w.Definition, ErrBacklinkCatalogMoved)
	case err != nil:
		return round, fmt.Errorf("read the fill of backlink count definition %s: %w", w.Definition, err)
	case round.ended:
		return round, nil
	}
	if _, err := w.Pool.Exec(ctx, `
		update public.issue_backlink_count_definitions set fill_started_at = pg_catalog.clock_timestamp()
		where id = $1 and fill_started_at is null
	`, w.Definition); err != nil {
		return round, fmt.Errorf("start the fill of backlink count definition %s: %w", w.Definition, err)
	}
	issues, err := w.fillRank(ctx)
	if err != nil {
		return round, err
	}
	issues, retry := w.fillOrder(issues, &round)
	passCtx, stop := context.WithCancel(ctx)
	defer stop()
	cursor := &backlinkFillCursor{issues: issues, retry: retry}
	var counted atomic.Int64
	var failure error
	var failed sync.Once
	var running sync.WaitGroup
	for range passes {
		running.Go(func() {
			n, err := w.fillPass(passCtx, passes, cursor)
			counted.Add(int64(n))
			if err != nil {
				failed.Do(func() {
					failure = err
					stop()
				})
			}
		})
	}
	running.Wait()
	round.counted = int(counted.Load())
	round.skipped = len(issues) - round.counted - len(cursor.cut)
	if round.counted == 0 && round.skipped > 0 {
		round.unfinished = issues
	}
	for _, cut := range cursor.cut {
		round.leaveCut(w.cutAt(cut.issue, cut.at))
	}
	round.cutDue = round.cutDue && cursor.retrySpent
	if failure != nil {
		return round, failure
	}
	if round.ended, round.refused, err = w.endFill(ctx); err != nil {
		return round, err
	}
	if round.ended {
		w.logger().Info("dispatch: backlink count fill ended", "process", w.Process, "definition", w.Definition)
	}
	return round, nil
}

// fillOrder is the round's list of issues: the ranked issues in their order, then the first of
// those whose count the count's statement bound ended in an earlier round and whose retry is due,
// which it answers too. It leaves out each other such issue, whose retry is not yet due or which a
// later round tries (cutDue), and forgets each the rank no longer holds.
func (w *BacklinkWorker) fillOrder(issues []backlinkFillIssue, round *backlinkFillRound) ([]backlinkFillIssue, string) {
	if len(w.cut) == 0 {
		return issues, ""
	}
	now := w.now()
	ordered := make([]backlinkFillIssue, 0, len(issues))
	var retried []backlinkFillIssue
	ranked := make(map[string]bool, len(w.cut))
	for _, issue := range issues {
		cut, ok := w.cut[issue.key]
		if !ok {
			ordered = append(ordered, issue)
			continue
		}
		ranked[issue.key] = true
		switch {
		case cut.due.After(now):
			round.leaveCut(cut.due)
		case len(retried) > 0:
			round.cutDue = true
		default:
			retried = append(retried, issue)
		}
	}
	maps.DeleteFunc(w.cut, func(key string, _ *backlinkCut) bool { return !ranked[key] })
	if len(retried) == 0 {
		return ordered, ""
	}
	return append(ordered, retried[0]), retried[0].key
}

type backlinkFillIssue struct {
	key   string
	alone bool
}

const backlinkFillSortedSQL = `set local enable_hashagg = off`

func (w *BacklinkWorker) fillRank(ctx context.Context) ([]backlinkFillIssue, error) {
	tx, err := w.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("begin the rank of the issues backlink count definition %s fills: %w", w.Definition, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, backlinkSerialSQL); err != nil {
		return nil, fmt.Errorf("keep the rank of backlink count definition %s serial: %w", w.Definition, err)
	}
	if _, err := tx.Exec(ctx, backlinkFillSortedSQL); err != nil {
		return nil, fmt.Errorf("keep the rank of backlink count definition %s to sorted counts: %w", w.Definition, err)
	}
	rows, err := tx.Query(ctx, backlinkFillRankSQL, w.Definition)
	if err != nil {
		return nil, fmt.Errorf("rank the issues backlink count definition %s fills: %w", w.Definition, err)
	}
	issues, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (backlinkFillIssue, error) {
		var issue backlinkFillIssue
		err := row.Scan(&issue.key, &issue.alone)
		return issue, err
	})
	if err != nil {
		return nil, fmt.Errorf("rank the issues backlink count definition %s fills: %w", w.Definition, err)
	}
	if err := w.reach(ctx, backlinkFillRanked, tx, ""); err != nil {
		return nil, err
	}
	return issues, tx.Commit(ctx)
}

const backlinkFillClaimChunk = 256

func (w *BacklinkWorker) makeClaims(ctx context.Context, issues []backlinkFillIssue) error {
	keys := make([]string, len(issues))
	for i, issue := range issues {
		keys[i] = issue.key
	}
	if _, err := w.Pool.Exec(ctx, `
		insert into public.issue_backlink_count_claims (issue_key)
		select k.key from unnest($1::text[]) k (key)
		where not exists (select 1 from public.issue_backlink_count_claims c where c.issue_key = k.key)
		order by k.key collate "C"
		on conflict do nothing
	`, keys); err != nil {
		return fmt.Errorf("make the claim rows of the issues backlink count definition %s fills: %w", w.Definition, err)
	}
	return nil
}

func (w *BacklinkWorker) fillClaims(ctx context.Context, cursor *backlinkFillCursor) (int, error) {
	cursor.claiming.Lock()
	defer cursor.claiming.Unlock()
	cursor.mu.Lock()
	next := cursor.next
	cursor.mu.Unlock()
	if next < cursor.claimed || cursor.claimed == len(cursor.issues) {
		return cursor.claimed, nil
	}
	end := min(cursor.claimed+backlinkFillClaimChunk, len(cursor.issues))
	if err := w.makeClaims(ctx, cursor.issues[cursor.claimed:end]); err != nil {
		return 0, err
	}
	cursor.claimed = end
	return end, nil
}

type backlinkFillCursor struct {
	mu         sync.Mutex
	issues     []backlinkFillIssue
	next       int
	cut        []backlinkFillCutAt
	retry      string
	retrySpent bool

	claiming sync.Mutex
	claimed  int
}

func (c *backlinkFillCursor) take(bound int) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.next >= bound {
		return "", false
	}
	c.next++
	return c.issues[c.next-1].key, true
}

func (c *backlinkFillCursor) peek(bound int) (backlinkFillIssue, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.next >= bound {
		return backlinkFillIssue{}, false
	}
	return c.issues[c.next], true
}

func (c *backlinkFillCursor) skip(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.next < len(c.issues) && c.issues[c.next].key == key {
		c.next++
	}
}

type backlinkFillCutAt struct {
	issue string
	at    time.Time
}

func (c *backlinkFillCursor) recordCut(issue string, at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cut = append(c.cut, backlinkFillCutAt{issue, at})
	c.retrySpent = c.retrySpent || issue == c.retry
}

func (c *backlinkFillCursor) recordCounted(issue string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.retrySpent = c.retrySpent || issue == c.retry
}

func (c *backlinkFillCursor) done() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.next == len(c.issues)
}

type backlinkFillTry int

const (
	backlinkFillNoSlot backlinkFillTry = iota
	backlinkFillSkipped
	backlinkFillCounted
	backlinkFillCut
)

func (w *BacklinkWorker) fillPass(ctx context.Context, slots int, cursor *backlinkFillCursor) (int, error) {
	counted := 0
	for !cursor.done() {
		woken := w.fillWake.wait()
		try, err := w.fillCount(ctx, slots, cursor)
		if err != nil {
			return counted, err
		}
		switch try {
		case backlinkFillCounted:
			counted++
		case backlinkFillNoSlot:
			backOff := time.NewTimer(backlinkFillBackOff)
			select {
			case <-ctx.Done():
				backOff.Stop()
				return counted, ctx.Err()
			case <-woken:
			case <-backOff.C:
			}
			backOff.Stop()
		}
	}
	return counted, nil
}

const backlinkSerialSQL = `set local max_parallel_workers_per_gather = 0`

func lockBacklinkFillGate(ctx context.Context, tx pgx.Tx, definition string) error {
	return store.ExecLockWait(ctx, tx, backlinkFillGateSQL, backlinkFillSlotNamespace, definition)
}

func (w *BacklinkWorker) fillCount(ctx context.Context, slots int, cursor *backlinkFillCursor) (backlinkFillTry, error) {
	release, free := backlinkFillProcessSlot(w.Definition, slots)
	if !free {
		return backlinkFillNoSlot, nil
	}
	defer release()
	claimed, err := w.fillClaims(ctx, cursor)
	if err != nil {
		return 0, err
	}
	began := time.Now()
	tx, err := w.Pool.BeginTx(ctx, pgx.TxOptions{BeginQuery: backlinkCountBegin})
	if err != nil {
		return 0, fmt.Errorf("begin a fill pass of backlink count definition %s: %w", w.Definition, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, backlinkSerialSQL); err != nil {
		return 0, fmt.Errorf("keep a fill pass of backlink count definition %s serial: %w", w.Definition, err)
	}
	if next, ok := cursor.peek(claimed); ok && next.alone {
		var reserved bool
		if err := tx.QueryRow(ctx, backlinkFillReserveSQL, backlinkFillSlotNamespace, w.Definition).Scan(&reserved); err != nil {
			return 0, fmt.Errorf("reserve the fill of backlink count definition %s: %w", w.Definition, err)
		}
		if !reserved {
			return backlinkFillNoSlot, nil
		}
		stored, err := w.fillStored(ctx, tx, next.key)
		if err != nil {
			return 0, err
		}
		if stored {
			cursor.skip(next.key)
			return backlinkFillSkipped, nil
		}
		if err := lockBacklinkFillGate(ctx, tx, w.Definition); err != nil {
			if w.boundCut(err, next.key, began) {
				cursor.skip(next.key)
				cursor.recordCut(next.key, w.now())
				return backlinkFillCut, nil
			}
			return 0, fmt.Errorf("wait for the fill gate of backlink count definition %s: %w", w.Definition, err)
		}
		var taken int
		if err := tx.QueryRow(ctx, backlinkFillEverySlotSQL, backlinkFillSlotNamespace, w.Definition, slots).Scan(&taken); err != nil {
			return 0, fmt.Errorf("take every fill slot of backlink count definition %s: %w", w.Definition, err)
		}
		if taken < slots {
			return 0, fmt.Errorf("take every fill slot of backlink count definition %s: took %d of %d with its gate held", w.Definition, taken, slots)
		}
	} else {
		if _, err := tx.Exec(ctx, `select 1`); err != nil {
			return 0, fmt.Errorf("take a fill slot of backlink count definition %s: %w", w.Definition, err)
		}
	}
	issue, ok := cursor.take(claimed)
	if !ok || backlinkIssueHeld(issue) {
		return backlinkFillSkipped, nil
	}
	if err := w.reach(ctx, backlinkFillAfterSlot, tx, issue); err != nil {
		return 0, err
	}
	stored, err := w.fillStored(ctx, tx, issue)
	if err != nil {
		return 0, err
	}
	if stored {
		return backlinkFillSkipped, nil
	}
	counted, err := w.countAndLog(ctx, tx, issue, began)
	switch {
	case errors.Is(err, errBacklinkCountCut):
		cursor.recordCut(issue, w.now())
		return backlinkFillCut, nil
	case err != nil:
		return 0, err
	case counted:
		cursor.recordCounted(issue)
		return backlinkFillCounted, nil
	}
	return backlinkFillSkipped, nil
}

var backlinkFillProcessSlots sync.Map

func backlinkFillProcessSlot(definition string, slots int) (func(), bool) {
	held, _ := backlinkFillProcessSlots.LoadOrStore(definition, make(chan struct{}, slots))
	semaphore := held.(chan struct{})
	select {
	case semaphore <- struct{}{}:
		return func() { <-semaphore }, true
	default:
		return nil, false
	}
}

func (w *BacklinkWorker) fillStored(ctx context.Context, tx pgx.Tx, issue string) (bool, error) {
	var stored bool
	if err := tx.QueryRow(ctx, `
		select exists (select 1 from public.issue_backlink_counts where issue_key = $1 and definition_id = $2 and part = '')
	`, issue, w.Definition).Scan(&stored); err != nil {
		return false, fmt.Errorf("read the stored backlink count of %s: %w", issue, err)
	}
	return stored, nil
}

func (w *BacklinkWorker) endFill(ctx context.Context) (ended, refused bool, err error) {
	tx, err := w.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return false, false, fmt.Errorf("end the fill of backlink count definition %s: %w", w.Definition, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	tag, err := tx.Exec(ctx, `
		update public.issue_backlink_count_definitions d set fill_ended_at = pg_catalog.clock_timestamp()
		where d.id = $1 and d.fill_ended_at is null
		and not exists (select 1 from public.issues i
			where not exists (select 1 from public.issue_backlink_counts c where c.issue_key = i.key and c.definition_id = $1 and c.part = ''))
	`, w.Definition)
	if err == nil {
		err = tx.Commit(ctx)
	}
	switch {
	case err != nil && backlinkRetry(err):
		return false, true, nil
	case err != nil:
		return false, false, fmt.Errorf("end the fill of backlink count definition %s: %w", w.Definition, err)
	}
	return tag.RowsAffected() > 0, false, nil
}
