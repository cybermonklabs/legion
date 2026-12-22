package mergewindow

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// postBudgetLockClass is the first key of an installation's check-write budget lock ("MWRT"), its
// second the hashtext of the installation.
const postBudgetLockClass int32 = 0x4d575254

// postBudgetKey is installation's check-write budget lock in the spellings a hold takes it in. It
// is reserveCheckWrite's first lock, which reserveCheckWrite waits for before its transaction
// begins (store.Pool.BeginHolding), and its Xact is the statement that transaction then runs,
// granted at once.
func postBudgetKey(installation string) store.AdvisoryKey {
	return store.AdvisoryKey{
		What:    "the check-write budget of installation " + installation,
		Session: `select pg_advisory_lock($1,hashtext($2))`,
		Xact:    `select pg_advisory_xact_lock($1,hashtext($2))`,
		Unlock:  `select pg_advisory_unlock($1,hashtext($2))`,
		Args:    []any{postBudgetLockClass, installation},
	}
}

// ReserveCheckWrite shares the window's installation quota, taking time from the database.
// A zero id with no error is a refused reservation; no caller may send that write.
func ReserveCheckWrite(ctx context.Context, pool *store.Pool, installation string) (int64, time.Time, error) {
	if pool == nil {
		return 0, time.Time{}, errors.New("check-write budget has no database")
	}
	return windowJournal.reserveCheckWrite(ctx, pool, installation, nil, PostsPerMinute, PostsPerHour)
}

// The window supplies its own clock and cap-wait limits; other writers use database time.
// It waits for the installation's budget lock before its transaction begins, as long as ctx lasts.
// The transaction ends before any caller sends its HTTP request.
func (j publicationJournal) reserveCheckWrite(ctx context.Context, pool *store.Pool, installation string, at *time.Time, perMinute, perHour int) (int64, time.Time, error) {
	if installation == "" {
		return 0, time.Time{}, errors.New("check-write token has no installation scope")
	}
	budget := postBudgetKey(installation)
	tx, err := pool.BeginHolding(ctx, pgx.TxOptions{}, store.HoldKeys(budget))
	if err != nil {
		return 0, time.Time{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err = tx.Exec(ctx, budget.Xact, budget.Args...); err != nil {
		return 0, time.Time{}, err
	}
	var now time.Time
	if at != nil {
		now = *at
	} else if err = tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		return 0, time.Time{}, err
	}
	if _, err = tx.Exec(ctx, `delete from merge_window_post_attempts where installation=$1 and attempted_at <= $2 and not unresolved`, installation, now.Add(-time.Hour)); err != nil {
		return 0, time.Time{}, err
	}
	if _, err = tx.Exec(ctx, `delete from check_run_post_attempts where installation=$1 and attempted_at <= $2 and not unresolved`, installation, now.Add(-time.Hour)); err != nil {
		return 0, time.Time{}, err
	}
	var hour, minute *time.Time
	err = tx.QueryRow(ctx, `with attempts as (
		select attempted_at from merge_window_post_attempts where installation=$1 and attempted_at>$2
		union all
		select attempted_at from check_run_post_attempts where installation=$1 and attempted_at>$2
	) select
		(select attempted_at from attempts order by attempted_at desc offset $4 limit 1),
		(select attempted_at from attempts where attempted_at>$3 order by attempted_at desc offset $5 limit 1)`,
		installation, now.Add(-time.Hour), now.Add(-time.Minute), perHour-1, perMinute-1).Scan(&hour, &minute)
	if err != nil {
		return 0, time.Time{}, err
	}
	var due time.Time
	if hour != nil {
		due = hour.Add(time.Hour)
	}
	if minute != nil {
		if frees := minute.Add(time.Minute); frees.After(due) {
			due = frees
		}
	}
	if !due.IsZero() {
		return 0, due, tx.Commit(ctx)
	}
	var id int64
	if j.named() {
		err = tx.QueryRow(ctx, `insert into check_run_post_attempts(installation,attempted_at,check_name) values($1,$2,$3) returning id`, installation, now, j.checkName).Scan(&id)
	} else {
		err = tx.QueryRow(ctx, `insert into merge_window_post_attempts(installation,attempted_at) values($1,$2) returning id`, installation, now).Scan(&id)
	}
	if err != nil {
		return 0, time.Time{}, err
	}
	return id, time.Time{}, tx.Commit(ctx)
}
