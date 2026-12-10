package prioritystore

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rank"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The order a priority holds is a fractional key, written as the issue board's rank is
// (api/issue_rank.go), with the project dropped: a priority belongs to none, so the whole store
// is one order. The helpers below are that file's, reading the key off the node row's attributes
// rather than off a column of its own.

// rankKey is a priority's order key as every read that orders or compares one takes it: ordered
// as bytes, which is the order rank.Between builds a key in. The `collate "C"` is there because
// the key is read out of `attributes`, a jsonb column, and text taken out of jsonb carries no
// collation of its own, so a comparison or an `order by` on it falls to the database's default
// collation — ICU en-US on this deployment's server and on its test databases, where `a` sorts
// before `Z`. Left to that collation, lastRank answers `Z` once the seventh key (`a`, the one
// rank.Between writes after `Z`) is written, so the eighth create and every create after it
// takes `a` again and the listing's order is not the key's. The issue board's own key needs no
// clause of this kind only because its column is declared with one (`issues.rank`,
// store/migrations/0049_issue_rank_c_collation.up.sql). Take the clause out and the duplicate
// keys come back: TestEveryPriorityAppendedTakesADistinctKeyAndTheListingFollowsIt reads them.
const rankKey = `attributes->>'` + AttributeRank + `' collate "C"`

// RankAt answers the order key one priority takes between two of its neighbours, and takes the
// allocation lock first (lockRankAllocation), so two creates cannot read one gap and write two
// keys into it. It is a create's first lock, so a create holds RankAllocationKey before its
// transaction begins (api/priorities.go) and the lock here is granted at once. Each neighbour is
// named by its priority id or is empty, which means unbounded: before is the priority this one
// lands above, after the one it lands below, as `rank.before` and `rank.after` name them on the
// issue board. Naming neither puts it last.
//
// The id is the priority being moved, which is left out of its own neighbourhood: a move that
// named it would read its own key as the bound and never leave where it is. It need not be a
// priority the store holds, so a caller that is about to create one asks for the key with the id
// it is about to write.
func RankAt(ctx context.Context, tx pgx.Tx, id, before, after string) (string, error) {
	if err := lockRankAllocation(ctx, tx); err != nil {
		return "", err
	}
	return rankBetween(ctx, tx, id, before, after)
}

// rankBetween is RankAt's key, read under the allocation lock the caller holds.
func rankBetween(ctx context.Context, tx pgx.Tx, id, before, after string) (string, error) {
	var (
		previous string
		next     string
		err      error
	)
	if after != "" {
		previous, err = rankBoundary(ctx, tx, id, after)
		if err != nil {
			return "", err
		}
	}
	if before != "" {
		next, err = rankBoundary(ctx, tx, id, before)
		if err != nil {
			return "", err
		}
	}
	if previous != "" && next != "" && previous >= next {
		return "", fmt.Errorf("%w: %s and %s are not in that order", ErrRankNeighbor, after, before)
	}
	if previous != "" {
		next, err = nextRank(ctx, tx, id, previous, next)
	} else if next != "" {
		previous, err = previousRank(ctx, tx, id, next)
	} else {
		previous, err = lastRank(ctx, tx, id)
	}
	if err != nil {
		return "", err
	}
	return rank.Between(previous, next), nil
}

// Move writes one priority's order: the key RankAt answers for the neighbours named, onto the
// node row and into the log, in the caller's one transaction. It answers the key it wrote, which
// is what the route hands back. An id the store does not hold is ErrNoPriority, and a neighbour
// it does not hold is ErrRankNeighbor.
//
// A patch that moves a priority waits for nothing inside its transaction (api/priorities.go): it
// takes the priority's node row first without waiting (LockNodeNowait), and Move tries the
// allocation lock where the move has always taken it, answering ErrRankAllocationBusy where another
// transaction holds it. Where the lock is held the caller rolls back and holds RankAllocationKey
// before it begins again; where the row is held it rolls back and waits for the row outside any
// transaction (AwaitNode). So every patch takes the row before the lock, whatever it names, and a
// build before this one, which waits for the lock holding the row (a patch naming another
// attribute) or for the row holding the lock (a move alone), never waits on this one while this
// one waits on it.
func Move(ctx context.Context, tx pgx.Tx, id, before, after string, actor model.Actor, at time.Time) (string, error) {
	if err := tryRankAllocation(ctx, tx); err != nil {
		return "", err
	}
	key, err := rankBetween(ctx, tx, id, before, after)
	if err != nil {
		return "", err
	}
	if err := SetAttributes(ctx, tx, id, AttributesPatch{Rank: &key}, actor, at); err != nil {
		return "", err
	}
	return key, nil
}

// ErrRankAllocationBusy is a move's try of the allocation lock finding another transaction
// holding it (Move).
var ErrRankAllocationBusy = errors.New("another transaction holds the priorities' rank allocation lock")

// ErrNodeBusy is LockNodeNowait finding the priority's node row locked by another transaction.
var ErrNodeBusy = errors.New("another transaction holds the priority's node row")

// rankAllocationLock is the argument of the allocation lock: one key for the whole order, as
// lockProjectRankAllocation's is one key for one project's board. There is one lock and not one
// per project, because a priority is in no project: every move reads the same neighbourhood.
const rankAllocationLock = `hashtext('priority-rank')`

// RankAllocationKey is the allocation lock in the spellings a hold takes it in
// (store.Pool.BeginHolding): a create holds it before its transaction begins, since RankAt takes it
// first, and a move holds it only once its try met another holder (Move). Its Xact is the
// statement lockRankAllocation runs, so the transaction's own lock is granted at once.
func RankAllocationKey() store.AdvisoryKey {
	return store.AdvisoryKey{
		What:    "the priorities' rank allocation",
		Session: `select pg_advisory_lock(` + rankAllocationLock + `)`,
		Xact:    `select pg_advisory_xact_lock(` + rankAllocationLock + `)`,
		Unlock:  `select pg_advisory_unlock(` + rankAllocationLock + `)`,
	}
}

// lockRankAllocation serialises the whole order: two allocations cannot read one gap and write two
// keys into it.
func lockRankAllocation(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, RankAllocationKey().Xact); err != nil {
		return fmt.Errorf("lock priority rank allocation: %w", err)
	}
	return nil
}

// tryRankAllocation takes the allocation lock where no other transaction holds it, and answers
// ErrRankAllocationBusy where one does. A transaction that began holding RankAllocationKey holds
// the lock already, which the try is granted again.
func tryRankAllocation(ctx context.Context, tx pgx.Tx) error {
	var taken bool
	if err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock(`+rankAllocationLock+`)`).Scan(&taken); err != nil {
		return fmt.Errorf("try priority rank allocation: %w", err)
	}
	if !taken {
		return ErrRankAllocationBusy
	}
	return nil
}

// LockNodeNowait locks priority id's node row, whatever its state, until tx ends, or answers
// ErrNodeBusy at once where another transaction holds it (SQLSTATE 55P03, lock_not_available). It
// is the first statement of every patch of a priority (api/priorities.go), so no patch waits for
// the row inside its transaction: one that finds it held rolls back and waits for it outside
// (AwaitNode). An id no row carries locks nothing; the patch's own write refuses it.
func LockNodeNowait(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, nodeLock+` nowait`, id)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "55P03" {
		return ErrNodeBusy
	}
	if err != nil {
		return fmt.Errorf("lock priority %s: %w", id, err)
	}
	return nil
}

// nodeLock locks the node row of the priority $1 names, whatever its state.
const nodeLock = `select 1 from priority_nodes where kind = '` + KindPriority + `' and id = $1 for update`

// Batcher is what AwaitNode sends its tries through: the pool.
type Batcher interface {
	SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults
}

// nodeTryBound sets a row-readiness try's bound, $1 milliseconds, as both its lock_timeout, which
// bounds each lock wait apart, and its statement_timeout, which bounds the whole statement. Both
// are local to the batch's implicit transaction, so the connection's own settings are back once the
// try ends.
const nodeTryBound = `select set_config('lock_timeout', $1, true), set_config('statement_timeout', $1, true)`

// AwaitNode waits, with no transaction open, until no other transaction holds priority id's node
// row: each try is one implicit transaction that locks the row and gives it back as it ends,
// bounded whole by its own statement_timeout and lock_timeout (nodeTryBound) of store.SessionLockTry,
// or what is left before ctx's deadline where that is less, so a try ends at its own bound, never at
// ctx's. A row statement can wait on a table lock, on a tuple lock behind an earlier waiter and on
// each transaction that holds the row in turn, and lock_timeout bounds each of those waits apart;
// statement_timeout bounds the whole try. A try Postgres ends at either timeout (55P03 or 57014) is
// followed by the next while ctx lasts, from the back of the row's queue.
func AwaitNode(ctx context.Context, db Batcher, id string) error {
	deadline, bounded := ctx.Deadline()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		bound := store.SessionLockTry
		if bounded {
			left := time.Until(deadline)
			if left <= 0 {
				<-ctx.Done()
				return ctx.Err()
			}
			bound = min(bound, left)
		}
		try := &pgx.Batch{}
		try.Queue(nodeTryBound, strconv.FormatInt(store.StatementTimeout(bound).Milliseconds(), 10))
		try.Queue(nodeLock, id)
		err := db.SendBatch(ctx, try).Close()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if pgErr := (*pgconn.PgError)(nil); err == nil || !errors.As(err, &pgErr) || (pgErr.Code != "55P03" && pgErr.Code != "57014") {
			if err != nil {
				return fmt.Errorf("wait for priority %s: %w", id, err)
			}
			return nil
		}
	}
}

// nextRank is the key of the first priority after previous, bounded above by next where the
// caller named one: the upper bound of the gap the move lands in.
func nextRank(ctx context.Context, q store.Queryer, id, previous, next string) (string, error) {
	var key string
	err := q.QueryRow(ctx, `
		select `+rankKey+` from priority_nodes
		where kind = '`+KindPriority+`' and id <> $1
			and `+rankKey+` > $2::text
			and ($3::text = '' or `+rankKey+` < $3::text)
		order by `+rankKey+`
		limit 1
	`, id, previous, next).Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) {
		return next, nil
	}
	if err != nil {
		return "", fmt.Errorf("read the priority after %s: %w", previous, err)
	}
	return key, nil
}

// previousRank is the key of the last priority before next: the lower bound of the gap, empty
// where next is the first priority of the order.
func previousRank(ctx context.Context, q store.Queryer, id, next string) (string, error) {
	var key string
	err := q.QueryRow(ctx, `
		select `+rankKey+` from priority_nodes
		where kind = '`+KindPriority+`' and id <> $1
			and `+rankKey+` < $2::text
		order by `+rankKey+` desc
		limit 1
	`, id, next).Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the priority before %s: %w", next, err)
	}
	return key, nil
}

// lastRank is the key of the last priority of the order, empty where the store holds no other:
// the lower bound of a move that names no neighbour, which lands at the end.
func lastRank(ctx context.Context, q store.Queryer, id string) (string, error) {
	var key string
	err := q.QueryRow(ctx, `
		select `+rankKey+` from priority_nodes
		where kind = '`+KindPriority+`' and id <> $1
			and attributes->>'`+AttributeRank+`' is not null
		order by `+rankKey+` desc
		limit 1
	`, id).Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the last priority of the order: %w", err)
	}
	return key, nil
}

// rankBoundary reads one neighbour's key. A neighbour that is this priority, one the store does
// not hold, one whose state is gone, or one carrying no order of its own, is ErrRankNeighbor:
// each would be a move to a place the order does not have.
//
// The state is read because List answers the live priorities alone, so a gone one is in no order
// a caller can see and naming it would place this priority against a key nobody reads. The gap
// readers above keep reading every row, gone ones included: a deleted priority's key still sits
// in the order's byte range, and a gap that ignored it would hand out a key equal to one already
// written.
func rankBoundary(ctx context.Context, q store.Queryer, id, neighbor string) (string, error) {
	if neighbor == id {
		return "", fmt.Errorf("%w: %s must name another priority", ErrRankNeighbor, neighbor)
	}
	var key string
	err := q.QueryRow(ctx, `
		select coalesce(`+rankKey+`, '') from priority_nodes
		where kind = '`+KindPriority+`' and id = $1 and state = '`+StateLive+`'
	`, neighbor).Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("%w: %s is no priority", ErrRankNeighbor, neighbor)
	}
	if err != nil {
		return "", fmt.Errorf("read the order of priority %s: %w", neighbor, err)
	}
	if key == "" {
		return "", fmt.Errorf("%w: %s holds no order", ErrRankNeighbor, neighbor)
	}
	return key, nil
}
