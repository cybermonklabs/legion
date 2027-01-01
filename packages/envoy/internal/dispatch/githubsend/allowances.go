// Package githubsend keeps, for every Dispatch process, how many requests to GitHub each share of
// them used in each minute of the database's clock (github_send_allowances). A share is a key, a
// limit and a window: delivery's commit-pulls reads of one GitHub App installation are the share
// commit-pulls:<installation>, with 2,000 in 63 minutes (delivery.TakeCommitPullRead).
//
// Each write runs in the caller's own transaction and first takes the share's advisory lock, held
// to the end of that transaction, so takes of one share are ordered across processes. A caller that
// reads the database's minute (Minute) takes the lock first (Lock), so a take that waited charges
// the minute it was granted in.
package githubsend

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Share is one allowance of requests to GitHub. Key names it. Take lets a use start only while the
// minutes of Window up to the use's minute hold fewer than Limit uses; Count adds a use whatever
// they hold. Window is a whole number of minutes, at least one.
type Share struct {
	Key    string
	Limit  int64
	Window time.Duration
}

var errShare = errors.New("a share needs a key and a window of whole minutes")

func (s Share) check() error {
	if s.Key == "" || s.Window < time.Minute || s.Window%time.Minute != 0 {
		return fmt.Errorf("%w: %q, %s", errShare, s.Key, s.Window)
	}
	return nil
}

// since is the first minute of s's window that ends in minute.
func (s Share) since(minute time.Time) time.Time {
	return minute.Add(-(s.Window - time.Minute))
}

// Lock takes key's lock in tx, held until tx ends.
func Lock(ctx context.Context, tx pgx.Tx, key string) error {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('github_send_allowances'), hashtext($1))`, key); err != nil {
		return fmt.Errorf("lock the GitHub send share %s: %w", key, err)
	}
	return nil
}

// Minute answers the minute of the database's clock, or the minute of at where at is not zero.
func Minute(ctx context.Context, tx pgx.Tx, at time.Time) (time.Time, error) {
	var literal any
	if !at.IsZero() {
		literal = at
	}
	var minute time.Time
	if err := tx.QueryRow(ctx, `select date_trunc('minute', coalesce($1::timestamptz, clock_timestamp()))`, literal).Scan(&minute); err != nil {
		return time.Time{}, fmt.Errorf("read the database's minute: %w", err)
	}
	return minute, nil
}

// Take adds one use of share in minute where the minutes of its window up to minute hold fewer than
// share.Limit uses, and reports whether it did. A use it adds also deletes share's minutes before
// that window.
func Take(ctx context.Context, tx pgx.Tx, share Share, minute time.Time) (bool, error) {
	if err := share.check(); err != nil {
		return false, err
	}
	if err := Lock(ctx, tx, share.Key); err != nil {
		return false, err
	}
	var used int64
	if err := tx.QueryRow(ctx, `
		select coalesce(sum(used), 0) from github_send_allowances where share = $1 and minute >= $2
	`, share.Key, share.since(minute)).Scan(&used); err != nil {
		return false, fmt.Errorf("read the GitHub send share %s: %w", share.Key, err)
	}
	if used >= share.Limit {
		return false, nil
	}
	if err := add(ctx, tx, share, minute); err != nil {
		return false, err
	}
	return true, nil
}

// Count adds one use of share in minute, however many uses its window holds. It also deletes
// share's minutes before that window.
func Count(ctx context.Context, tx pgx.Tx, share Share, minute time.Time) error {
	if err := share.check(); err != nil {
		return err
	}
	if err := Lock(ctx, tx, share.Key); err != nil {
		return err
	}
	return add(ctx, tx, share, minute)
}

func add(ctx context.Context, tx pgx.Tx, share Share, minute time.Time) error {
	if _, err := tx.Exec(ctx, `
		insert into github_send_allowances (share, minute, used) values ($1, $2, 1)
		on conflict (share, minute) do update set used = github_send_allowances.used + 1
	`, share.Key, minute); err != nil {
		return fmt.Errorf("add a use of the GitHub send share %s: %w", share.Key, err)
	}
	if _, err := tx.Exec(ctx, `
		delete from github_send_allowances where share = $1 and minute < $2
	`, share.Key, share.since(minute)); err != nil {
		return fmt.Errorf("delete the minutes before the window of the GitHub send share %s: %w", share.Key, err)
	}
	return nil
}

// GiveBack takes back one use of key that was added in minute. Where that minute holds no use, as
// once it has left the share's window, it takes back nothing.
func GiveBack(ctx context.Context, tx pgx.Tx, key string, minute time.Time) error {
	if err := Lock(ctx, tx, key); err != nil {
		return err
	}
	kept, err := tx.Exec(ctx, `
		update github_send_allowances set used = used - 1 where share = $1 and minute = $2 and used > 1
	`, key, minute)
	if err == nil && kept.RowsAffected() == 0 {
		_, err = tx.Exec(ctx, `
			delete from github_send_allowances where share = $1 and minute = $2 and used = 1
		`, key, minute)
	}
	if err != nil {
		return fmt.Errorf("give back a use of the GitHub send share %s: %w", key, err)
	}
	return nil
}
