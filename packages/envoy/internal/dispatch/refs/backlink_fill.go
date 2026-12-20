package refs

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
)

// The fill counts every issue a definition holds no stored count of: after the first deploy of the
// count kept in the background, and after any change of the definition (backlink_definition.go),
// no issue has a stored count of the new definition, and a read answers none of it until the fill
// has counted the issue. It counts the issues with the most links first, so the issues whose live
// count costs most are stored first, then the rest by key.
//
// A round of the fill runs N passes at once, which share one cursor over the round's issues in
// the fill's order, and N bounds the passes of the definition across all its processes, each of
// which runs its own fill: each count transaction of a pass takes one of the definition's N slots
// as its first statement (backlinkFillSlotSQL), and only then the next issue, so a pass that finds
// no free slot takes no issue, and the issue a pass takes is the one with the most links that is
// neither stored nor claimed. It counts the issue in that transaction through the mark loop's own
// claim, count and commit (BacklinkWorker.countIn): the claim keeps the passes, the mark loop and
// every other worker, of any process or definition, off one issue at once, so fresh marks never
// wait for the fill, and a count the fill stores holds every write its snapshot holds, as any
// count does. An issue made during the fill, or one whose claim another worker held, is counted by
// a later round of the fill or by the mark loop, since an issue's insert marks it; the fill ends
// only in a snapshot that finds no issue without a stored count, so its end takes in every issue
// made before it, and an issue made after it is the mark loop's alone and leaves the fill's start
// and end as they were.

// backlinkIssueLinksSQL is the number of rows in refs and block_refs that point at each issue that
// has any (links), the order the fill and the sweep take the issues in, most first.
const backlinkIssueLinksSQL = `
	with links (key, n) as (
		select l.to_id, pg_catalog.count(*) from (
			select r.to_id from public.refs r where r.to_kind = 'issue'
			union all
			select b.to_id from public.block_refs b where b.to_kind = 'issue'
		) l (to_id) group by l.to_id
	)`

// backlinkFillRankSQL is the issues definition $1 holds no stored count of, the issues with the
// most rows in refs and block_refs that point at them first, then by key, so the issues with none
// come last in key order.
const backlinkFillRankSQL = backlinkIssueLinksSQL + `
	select i.key from public.issues i
	left join links on links.key = i.key
	where not exists (select 1 from public.issue_backlink_counts c where c.issue_key = i.key and c.definition_id = $1 and c.part = '')
	order by coalesce(links.n, 0) desc, i.key collate "C"`

// backlinkFillSlotNamespace is the first key of every fill slot ("FILL"), in the two-key form,
// whose key space Postgres keeps apart from the single-key one, and apart from the server's other
// first keys of it: the loop leases' (duty.leaseNamespace, "LOOP"), the copy locks'
// (docs.copiedAsksLockNamespace, "COPY"), the owner locks' (store.OwnerLockNamespace, "OWNR"), the
// owner lock gate's (store.OwnerLockGateNamespace, "OWNG"), a conditional edit's admission's
// (docs.conditionalEditQueueLockNamespace, "QUEU"), the test hooks' (the api package's
// testHookLockNamespace, "HOOK"), a person's marks' (the api package's personMarksLockNamespace,
// "MARK"), the HNSW freeze backend's work guard (hnswfreeze.WorkNamespace, "FRZE"), and the hashtext
// of a name: the issue dependencies' (api's lockProjectIssueDependencies and
// lockDeploymentIssueDependencies) and the registration's here (backlinkDefinitionsLock). So a slot
// waits on none of those, whatever its second key hashes to.
const backlinkFillSlotNamespace int32 = 0x46494C4C

// backlinkFillSlotSQL takes, in the count transaction of a pass of definition $2's fill, the
// first of the definition's $3 slots no other transaction holds, slot s the transaction advisory
// lock ($1, hashtext($2 || ':' || s)), and answers it, or no row where every slot is held. It
// waits for none, and tries the slots in order and no further than the one it takes. The lock is
// the transaction's, so its commit or rollback frees it, a pass that dies with it, and it needs no
// connection beyond the count's own.
const backlinkFillSlotSQL = `
	select s.slot from pg_catalog.generate_series(0, $3::int - 1) s (slot)
	where pg_catalog.pg_try_advisory_xact_lock($1, pg_catalog.hashtext($2::text || ':' || s.slot::text))
	limit 1`

// backlinkFillBackOff is how long a fill pass that found no free slot waits before it looks again,
// unless the fill's wake (BacklinkIdentity.CountCommitted) comes first: it bounds what a slot freed
// with no notice costs, by a rollback, by a count that found the part set stored, or in a process
// that heard no notice, at one short transaction of each waiting pass each time.
const backlinkFillBackOff = 250 * time.Millisecond

// RunBacklinkFill runs the fill of identity's definition until ctx ends, each round with passes
// passes at once: for each definition the process holds whose fill has not ended, a round of the
// fill at once, again at once after a round that counted an issue and did not end the fill, at
// once at the registration of a definition the process did not hold (BacklinkIdentity.Refresh),
// which is how soon it starts the fill of a definition the process comes to hold, and every
// BacklinkFallbackTick otherwise. The end of each round that counted an issue, each of whose
// counts committed and let its issue's claim go, wakes a mark loop whose last pass skipped an
// issue a claim held (RunBacklinkMarks), as a count's notice does (BacklinkIdentity.CountCommitted),
// which a count that found the part set stored does not send. A round that counted nothing waits
// for the tick: each round reads every issue's links again (backlinkFillRankSQL), and the issues it
// skipped are held by count passes that store their counts. While the process holds no definition
// it fills nothing. A failed round is logged and tried again at the next registration or tick.
func RunBacklinkFill(ctx context.Context, identity *BacklinkIdentity, passes int) {
	ticker := time.NewTicker(BacklinkFallbackTick)
	defer ticker.Stop()
	var worker *BacklinkWorker
	for {
		// A registration before this point is one the read below sees.
		identity.fillRegistered.clear()
		if definition, ok := identity.Current(); ok {
			if worker == nil || worker.Definition != definition.ID {
				worker = identity.worker(definition)
			}
			round, err := worker.fill(ctx, passes)
			if ctx.Err() != nil {
				return
			}
			if round.counted > 0 {
				identity.released.signal()
			}
			switch {
			case err != nil:
				worker.logger().Error("dispatch: backlink count fill", "definition", worker.Definition, "error", err)
			case !round.ended && round.counted > 0:
				continue
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-identity.fillRegistered:
		case <-ticker.C:
		}
	}
}

// backlinkFillRound is what one round of the fill did: how many issues it counted, and whether
// the fill has ended, by this round or before it.
type backlinkFillRound struct {
	counted int
	ended   bool
}

// fill is one round of the definition's fill, with passes passes at once, each holding one of the
// definition's passes slots for each of its counts. Where the fill has ended it does nothing.
// Otherwise it records the fill's start where no round did before, reads once the issues the
// definition holds no stored count of, in the fill's order (backlinkFillRankSQL), makes their claim
// rows (makeClaims), and runs the passes over them (fillPass) until each has taken every issue it
// can, then ends the fill where its own snapshot finds no issue without a stored count (endFill).
// An issue whose claim another worker holds, or that the issue hold holds, is left for a later
// round. The first pass to fail ends every pass, and the round answers its error.
func (w *BacklinkWorker) fill(ctx context.Context, passes int) (backlinkFillRound, error) {
	var round backlinkFillRound
	switch err := w.Pool.QueryRow(ctx, `
		select fill_ended_at is not null from public.issue_backlink_count_definitions where id = $1
	`, w.Definition).Scan(&round.ended); {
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
	if err := w.makeClaims(ctx, issues); err != nil {
		return round, err
	}
	passCtx, stop := context.WithCancel(ctx)
	defer stop()
	cursor := &backlinkFillCursor{issues: issues}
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
	if failure != nil {
		return round, failure
	}
	if round.ended, err = w.endFill(ctx); err != nil {
		return round, err
	}
	if round.ended {
		w.logger().Info("dispatch: backlink count fill ended", "process", w.Process, "definition", w.Definition)
	}
	return round, nil
}

// fillRank reads the issues the definition holds no stored count of, in the fill's order
// (backlinkFillRankSQL), with a serial plan (backlinkSerialSQL), and reaches backlinkFillRanked
// in that transaction once it has read them.
func (w *BacklinkWorker) fillRank(ctx context.Context) ([]string, error) {
	tx, err := w.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("begin the rank of the issues backlink count definition %s fills: %w", w.Definition, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, backlinkSerialSQL); err != nil {
		return nil, fmt.Errorf("keep the rank of backlink count definition %s serial: %w", w.Definition, err)
	}
	rows, err := tx.Query(ctx, backlinkFillRankSQL, w.Definition)
	if err != nil {
		return nil, fmt.Errorf("rank the issues backlink count definition %s fills: %w", w.Definition, err)
	}
	issues, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("rank the issues backlink count definition %s fills: %w", w.Definition, err)
	}
	if err := w.reach(ctx, backlinkFillRanked, tx, ""); err != nil {
		return nil, err
	}
	return issues, tx.Commit(ctx)
}

// makeClaims makes the claim row of each of issues where none exists, as makeClaim does for one,
// in one statement, before any pass's snapshot, so each pass's claim finds its issue's row. It
// inserts them in key order, so two processes' rounds that make rows of the same issues at once
// take them in one order and neither waits on the other's in turn.
func (w *BacklinkWorker) makeClaims(ctx context.Context, issues []string) error {
	if len(issues) == 0 {
		return nil
	}
	if _, err := w.Pool.Exec(ctx, `
		insert into public.issue_backlink_count_claims (issue_key)
		select k.key from unnest($1::text[]) k (key)
		where not exists (select 1 from public.issue_backlink_count_claims c where c.issue_key = k.key)
		order by k.key collate "C"
		on conflict do nothing
	`, issues); err != nil {
		return fmt.Errorf("make the claim rows of the issues backlink count definition %s fills: %w", w.Definition, err)
	}
	return nil
}

// backlinkFillCursor is a round's issues in the fill's order, which its passes take one at a time.
type backlinkFillCursor struct {
	mu     sync.Mutex
	issues []string
	next   int
}

// take answers the next issue, and false once every issue is taken.
func (c *backlinkFillCursor) take() (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.next == len(c.issues) {
		return "", false
	}
	c.next++
	return c.issues[c.next-1], true
}

// done says every issue is taken.
func (c *backlinkFillCursor) done() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.next == len(c.issues)
}

// backlinkFillTry is what one count transaction of a fill pass did (fillCount).
type backlinkFillTry int

const (
	// backlinkFillNoSlot found every slot held, and took no issue.
	backlinkFillNoSlot backlinkFillTry = iota
	// backlinkFillSkipped took a slot and no issue it counted: none was left, or the one it took
	// was held (HoldBacklinkIssues), stored, claimed by another worker, or refused at its claim by
	// a later commit.
	backlinkFillSkipped
	// backlinkFillCounted counted the issue it took.
	backlinkFillCounted
)

// fillPass is one pass of a round of the fill: until the round's cursor holds no issue, it counts
// one issue in each transaction it begins (fillCount), and where a transaction found no free slot
// it waits for the fill's wake, which each count's notice signals (BacklinkIdentity.CountCommitted),
// or backlinkFillBackOff, whichever comes first, and begins again. It answers how many issues it
// counted.
func (w *BacklinkWorker) fillPass(ctx context.Context, slots int, cursor *backlinkFillCursor) (int, error) {
	counted := 0
	for !cursor.done() {
		// Taken before the slot is tried, so a commit that frees one after the try wakes the wait.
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

// backlinkSerialSQL keeps a statement of the fill or the sweep to a serial plan: the fill's rank
// and each of its counts, the sweep's rank and each of its comparisons. Both run in the background
// beside the reads: a parallel plan would hold parallel workers and CPU through them (the fill
// alone, about 11 minutes of every parallel worker on production after a deploy) and slow the live
// reads that run beside them.
const backlinkSerialSQL = `set local max_parallel_workers_per_gather = 0`

// fillCount is one count transaction of a fill pass, REPEATABLE READ: after it keeps its plans
// serial (backlinkSerialSQL, which takes no snapshot), its first query takes a free slot of the
// definition's slots (backlinkFillSlotSQL), which takes its snapshot; holding it,
// it takes the next issue from cursor, skips it where the issue hold holds it or where the
// transaction's snapshot finds it stored, and counts it through the claim, count and commit of
// countIn. Its commit or rollback frees the slot. The claim of an issue whose count another worker
// committed after the slot statement's snapshot is refused (40001), as any claim in an older
// snapshot is.
func (w *BacklinkWorker) fillCount(ctx context.Context, slots int, cursor *backlinkFillCursor) (backlinkFillTry, error) {
	release, free := backlinkFillProcessSlot(w.Definition, slots)
	if !free {
		return backlinkFillNoSlot, nil
	}
	defer release()
	tx, err := w.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return 0, fmt.Errorf("begin a fill pass of backlink count definition %s: %w", w.Definition, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, backlinkSerialSQL); err != nil {
		return 0, fmt.Errorf("keep a fill pass of backlink count definition %s serial: %w", w.Definition, err)
	}
	if _, err := tx.Exec(ctx, `select 1`); err != nil {
		return 0, fmt.Errorf("take a fill slot of backlink count definition %s: %w", w.Definition, err)
	}
	issue, ok := cursor.take()
	if !ok || backlinkIssueHeld(issue) {
		return backlinkFillSkipped, nil
	}
	if err := w.reach(ctx, backlinkFillAfterSlot, tx, issue); err != nil {
		return 0, err
	}
	var stored bool
	if err := tx.QueryRow(ctx, `
		select exists (select 1 from public.issue_backlink_counts where issue_key = $1 and definition_id = $2 and part = '')
	`, issue, w.Definition).Scan(&stored); err != nil {
		return 0, fmt.Errorf("read the stored backlink count of %s: %w", issue, err)
	}
	if stored {
		return backlinkFillSkipped, nil
	}
	counted, err := w.countAndLog(ctx, tx, issue)
	switch {
	case err != nil:
		return 0, err
	case counted:
		return backlinkFillCounted, nil
	}
	return backlinkFillSkipped, nil
}

// backlinkFillProcessSlots is control 5's slot bound: each definition's N slots, held in this
// process alone, in place of backlinkFillSlotSQL's advisory locks that every process shares.
var backlinkFillProcessSlots sync.Map

// backlinkFillProcessSlot takes one of this process's slots of definition, and its release, or
// false where the process holds all of them.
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

// endFill records the end of the definition's fill, in one REPEATABLE READ transaction whose
// snapshot finds no issue without a stored count of the definition, and only where no round
// recorded it before: so the end takes in every issue made before that snapshot, and an issue made
// after it cannot move it. It answers whether the fill has ended; false where an issue still holds
// no stored count, or where a commit after its snapshot refused it, for a later round to end.
func (w *BacklinkWorker) endFill(ctx context.Context) (bool, error) {
	tx, err := w.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return false, fmt.Errorf("end the fill of backlink count definition %s: %w", w.Definition, err)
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
		return false, nil
	case err != nil:
		return false, fmt.Errorf("end the fill of backlink count definition %s: %w", w.Definition, err)
	}
	return tag.RowsAffected() > 0, nil
}
