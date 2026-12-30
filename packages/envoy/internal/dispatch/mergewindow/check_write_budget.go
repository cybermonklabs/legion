package mergewindow

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func ReserveCheckWrite(ctx context.Context, pool *store.Pool, installation string) (int64, time.Time, error) {
	if pool == nil {
		return 0, time.Time{}, errors.New("check-write budget has no database")
	}
	id, due, _, err := windowJournal.reserveCheckWrite(ctx, pool, installation, nil, PostsPerMinute, PostsPerHour)
	return id, due, err
}

const checkAttempts = `with attempts as (
		select attempted_at from merge_window_post_attempts where installation=$1 and attempted_at>$2
		union all
		select attempted_at from check_run_post_attempts where installation=$1 and attempted_at>$2
	)`

// CheckWritesFit reports whether a future batch would fit the current budget.
// Each actual post still reserves its own slot.
func CheckWritesFit(ctx context.Context, pool *store.Pool, installation string, posts int) (bool, error) {
	if posts > PostsPerMinute {
		return false, nil
	}
	if pool == nil || installation == "" || posts < 1 {
		return false, errors.New("check-write budget has no database, installation or posts")
	}
	var now time.Time
	if err := pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		return false, err
	}
	var spent attemptsSpent
	err := pool.QueryRow(ctx, checkAttempts+` select count(*) filter (where attempted_at>$3), count(*) from attempts`,
		installation, now.Add(-time.Hour), now.Add(-time.Minute)).Scan(&spent.minute, &spent.hour)
	return err == nil && posts+spent.minute <= PostsPerMinute && posts+spent.hour <= PostsPerHour, err
}

type attemptsSpent struct{ minute, hour int }

func (j publicationJournal) reserveCheckWrite(ctx context.Context, pool *store.Pool, installation string, at *time.Time, perMinute, perHour int) (int64, time.Time, attemptsSpent, error) {
	var spent attemptsSpent
	if installation == "" {
		return 0, time.Time{}, spent, errors.New("check-write token has no installation scope")
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, time.Time{}, spent, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err = lockPostBudget(ctx, tx, installation); err != nil {
		return 0, time.Time{}, spent, err
	}
	var now time.Time
	if at != nil {
		now = *at
	} else if err = tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		return 0, time.Time{}, spent, err
	}
	if _, err = tx.Exec(ctx, `delete from merge_window_post_attempts where installation=$1 and attempted_at <= $2 and not unresolved`, installation, now.Add(-time.Hour)); err != nil {
		return 0, time.Time{}, spent, err
	}
	if _, err = tx.Exec(ctx, `delete from check_run_post_attempts where installation=$1 and attempted_at <= $2 and not unresolved`, installation, now.Add(-time.Hour)); err != nil {
		return 0, time.Time{}, spent, err
	}
	var hour, minute *time.Time
	err = tx.QueryRow(ctx, checkAttempts+` select
		(select attempted_at from attempts order by attempted_at desc offset $4 limit 1),
		(select attempted_at from attempts where attempted_at>$3 order by attempted_at desc offset $5 limit 1),
		(select count(*) from attempts where attempted_at>$3),
		(select count(*) from attempts)`,
		installation, now.Add(-time.Hour), now.Add(-time.Minute), perHour-1, perMinute-1).Scan(&hour, &minute, &spent.minute, &spent.hour)
	if err != nil {
		return 0, time.Time{}, spent, err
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
		return 0, due, spent, tx.Commit(ctx)
	}
	var id int64
	if j.named() {
		err = tx.QueryRow(ctx, `insert into check_run_post_attempts(installation,attempted_at,check_name) values($1,$2,$3) returning id`, installation, now, j.checkName).Scan(&id)
	} else {
		err = tx.QueryRow(ctx, `insert into merge_window_post_attempts(installation,attempted_at) values($1,$2) returning id`, installation, now).Scan(&id)
	}
	if err != nil {
		return 0, time.Time{}, spent, err
	}
	return id, time.Time{}, spent, tx.Commit(ctx)
}
