// Package githubsend keeps, for every Dispatch process, how many requests to GitHub each share of
// them used in each minute of the database's clock (github_send_allowances). A share is a key, a
// limit and a window: delivery's commit-pulls reads of one GitHub App installation are the share
// commit-pulls:<installation>, with 2,000 in 63 minutes (delivery.CommitPullShare).
//
// A use is one request of one share, or what the share's owner counts in its place: a use of the CI
// repair's share ci-repair-passes is a pass that sends. Take adds a use where the share has room for
// it, Count adds one without a limit, and GiveBack takes one back. A refusal is an answer, not an SQL
// error, so the caller's transaction stays usable.
//
// Each write runs in the caller's own transaction and first takes the advisory lock of its share,
// held to the end of that transaction, so the writes of one share are ordered across processes. A
// caller that reads the database's minute (Minute) first passes the share to Lock: a take that
// waited then charges the minute it was granted in.
package githubsend

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Share is one allowance of requests to GitHub. Key names it. Take adds a use only where the share's
// minutes from the first minute of the Window that ends in the use's minute on leave room for it
// under Limit; Count adds a use whatever they hold. Window is a whole number of minutes, at least one.
type Share struct {
	Key    string
	Limit  int64
	Window time.Duration
}

var errShare = errors.New("a share needs a key, a limit of at least zero and a window of whole minutes")

func (s Share) check() error {
	if s.Key == "" || s.Limit < 0 || s.Window < time.Minute || s.Window%time.Minute != 0 {
		return fmt.Errorf("%w: %q, %d in %s", errShare, s.Key, s.Limit, s.Window)
	}
	return nil
}

// since is the first minute of s's window that ends in minute.
func (s Share) since(minute time.Time) time.Time {
	return minute.Add(-(s.Window - time.Minute))
}

// Lock takes the lock of share in tx, held until tx ends. It refuses a share that is not whole.
func Lock(ctx context.Context, tx pgx.Tx, share Share) error {
	if err := share.check(); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('github_send_allowances'), hashtext($1))`, share.Key); err != nil {
		return fmt.Errorf("lock the GitHub send share %s: %w", share.Key, err)
	}
	return nil
}

// Minute answers the minute of the database's clock.
func Minute(ctx context.Context, tx pgx.Tx) (time.Time, error) {
	var minute time.Time
	if err := tx.QueryRow(ctx, `select date_trunc('minute', clock_timestamp())`).Scan(&minute); err != nil {
		return time.Time{}, fmt.Errorf("read the database's minute: %w", err)
	}
	return minute, nil
}

// Take adds a use of share in minute where the share has room for it: where its minutes from the first
// minute of its window that ends in minute on, a later minute too (as after a backward step of the
// database's clock), hold fewer uses than its Limit. It reports whether it added the use. Where the
// share has no room, it reads and does not write, so tx stays usable. A use it adds also deletes the
// share's minutes before that window. After an error, the caller rolls tx back.
func Take(ctx context.Context, tx pgx.Tx, minute time.Time, share Share) (bool, error) {
	if err := Lock(ctx, tx, share); err != nil {
		return false, err
	}
	// The database compares the sum, so a window that Count has filled past any int64 still answers
	// a refusal.
	var full bool
	if err := tx.QueryRow(ctx, `
		select coalesce(sum(used), 0) >= $3::bigint from github_send_allowances where share = $1 and minute >= $2
	`, share.Key, share.since(minute), share.Limit).Scan(&full); err != nil {
		return false, fmt.Errorf("read the GitHub send share %s: %w", share.Key, err)
	}
	if full {
		return false, nil
	}
	if err := add(ctx, tx, minute, share); err != nil {
		return false, err
	}
	return true, nil
}

// Count adds a use of share in minute, however many uses the share's window holds. It also deletes
// the share's minutes before that window.
func Count(ctx context.Context, tx pgx.Tx, minute time.Time, share Share) error {
	if err := Lock(ctx, tx, share); err != nil {
		return err
	}
	return add(ctx, tx, minute, share)
}

func add(ctx context.Context, tx pgx.Tx, minute time.Time, share Share) error {
	if _, err := tx.Exec(ctx, `
		insert into github_send_allowances (share, minute, used) values ($1, $2, 1)
		on conflict (share, minute) do update set used = github_send_allowances.used + excluded.used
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

// GiveBack takes back a use of share, added in minute. Where that minute of the share holds no use, as
// once it has left the share's window, it takes back nothing.
func GiveBack(ctx context.Context, tx pgx.Tx, minute time.Time, share Share) error {
	if err := Lock(ctx, tx, share); err != nil {
		return err
	}
	kept, err := tx.Exec(ctx, `
		update github_send_allowances set used = used - 1 where share = $1 and minute = $2 and used > 1
	`, share.Key, minute)
	if err == nil && kept.RowsAffected() == 0 {
		_, err = tx.Exec(ctx, `
			delete from github_send_allowances where share = $1 and minute = $2 and used <= 1
		`, share.Key, minute)
	}
	if err != nil {
		return fmt.Errorf("give back a use of the GitHub send share %s: %w", share.Key, err)
	}
	return nil
}
