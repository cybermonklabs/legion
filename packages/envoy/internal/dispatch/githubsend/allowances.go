// Package githubsend keeps, for every Dispatch process, how many requests to GitHub each share of
// them used in each minute of the database's clock (github_send_allowances). A share is a key, a
// limit and a window: delivery's commit-pulls reads of one GitHub App installation are the share
// commit-pulls:<installation>, with 2,000 in 63 minutes (delivery.CommitPullShare).
//
// A use is a quantity of one share's requests. Take adds the uses of a set of shares, all or none:
// where a share has no room for its use, Take answers that share and adds nothing to any share of
// the set. A refusal is an answer, not an SQL error, so the caller's transaction stays usable.
// Count adds uses without a limit, and GiveBack takes uses back.
//
// Each write runs in the caller's own transaction and first takes the advisory lock of each of its
// shares, held to the end of that transaction, so the writes of one share are ordered across
// processes. Lock takes the locks of a set in one order in every process, so two transactions that
// each take all their locks in one call do not wait on each other in a cycle. A caller that writes
// more than once in a transaction, or reads the database's minute (Minute), first passes Lock every
// share it will write, in one call: a take that waited then charges the minute it was granted in, and
// a later write asks no lock the transaction does not hold.
package githubsend

import (
	"context"
	"errors"
	"fmt"
	"strings"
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

// Use is N requests of Share. N zero is one request, the default.
type Use struct {
	Share Share
	N     int64
}

func (u Use) quantity() int64 {
	if u.N == 0 {
		return 1
	}
	return u.N
}

var errUses = errors.New("a set of uses names each share once, with a quantity of at least one")

// check refuses a set whose shares are not whole, or that names a share twice, or that asks a
// quantity below one, before the set reaches the database.
func check(uses []Use) error {
	keys := make(map[string]bool, len(uses))
	for _, use := range uses {
		if err := use.Share.check(); err != nil {
			return err
		}
		if use.N < 0 || keys[use.Share.Key] {
			return fmt.Errorf("%w: %s, %d", errUses, use.Share.Key, use.N)
		}
		keys[use.Share.Key] = true
	}
	return nil
}

// Lock takes the locks of keys in tx, held until tx ends, in the order of their hashes, the same in
// every process. A transaction that writes more than once passes every key it will write in one call.
func Lock(ctx context.Context, tx pgx.Tx, keys ...string) error {
	if _, err := tx.Exec(ctx, `
		select pg_advisory_xact_lock(hashtext('github_send_allowances'), locks.h)
		from (select distinct hashtext(k) as h from unnest($1::text[]) as k order by h) as locks
	`, keys); err != nil {
		return fmt.Errorf("lock the GitHub send shares %s: %w", strings.Join(keys, ", "), err)
	}
	return nil
}

func lock(ctx context.Context, tx pgx.Tx, uses []Use) error {
	keys := make([]string, len(uses))
	for i, use := range uses {
		keys[i] = use.Share.Key
	}
	return Lock(ctx, tx, keys...)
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

// Take adds every use in minute where each use's share has room for it: where the share's minutes
// from the first minute of its window that ends in minute on, a later minute too (as after a backward
// step of the database's clock), hold at most its Limit less the use's quantity. Where a share has no
// room, Take answers the shares that have none, in the order of uses, and adds nothing to any share
// of the set; it reads and does not write, so tx stays usable. Each use it adds also deletes its
// share's minutes before that window. After an error, the caller rolls tx back.
func Take(ctx context.Context, tx pgx.Tx, minute time.Time, uses ...Use) ([]Share, error) {
	if err := check(uses); err != nil {
		return nil, err
	}
	if err := lock(ctx, tx, uses); err != nil {
		return nil, err
	}
	var refused []Share
	for _, use := range uses {
		// The database compares the sum, so a window that Count has filled past any int64 still
		// answers a refusal; Limit less a quantity of at least one does not overflow.
		var full bool
		if err := tx.QueryRow(ctx, `
			select coalesce(sum(used), 0) > $3::bigint from github_send_allowances where share = $1 and minute >= $2
		`, use.Share.Key, use.Share.since(minute), use.Share.Limit-use.quantity()).Scan(&full); err != nil {
			return nil, fmt.Errorf("read the GitHub send share %s: %w", use.Share.Key, err)
		}
		if full {
			refused = append(refused, use.Share)
		}
	}
	if len(refused) > 0 {
		return refused, nil
	}
	return nil, add(ctx, tx, minute, uses)
}

// Count adds every use in minute, however many uses the window of its share holds. It also deletes
// each share's minutes before that window.
func Count(ctx context.Context, tx pgx.Tx, minute time.Time, uses ...Use) error {
	if err := check(uses); err != nil {
		return err
	}
	if err := lock(ctx, tx, uses); err != nil {
		return err
	}
	return add(ctx, tx, minute, uses)
}

func add(ctx context.Context, tx pgx.Tx, minute time.Time, uses []Use) error {
	for _, use := range uses {
		if _, err := tx.Exec(ctx, `
			insert into github_send_allowances (share, minute, used) values ($1, $2, $3)
			on conflict (share, minute) do update set used = github_send_allowances.used + excluded.used
		`, use.Share.Key, minute, use.quantity()); err != nil {
			return fmt.Errorf("add %d uses of the GitHub send share %s: %w", use.quantity(), use.Share.Key, err)
		}
		if _, err := tx.Exec(ctx, `
			delete from github_send_allowances where share = $1 and minute < $2
		`, use.Share.Key, use.Share.since(minute)); err != nil {
			return fmt.Errorf("delete the minutes before the window of the GitHub send share %s: %w", use.Share.Key, err)
		}
	}
	return nil
}

// GiveBack takes back every use, added in minute. Where that minute of a share holds fewer uses
// than the use's quantity, or none, as once it has left the share's window, it takes back what the
// minute holds.
func GiveBack(ctx context.Context, tx pgx.Tx, minute time.Time, uses ...Use) error {
	if err := check(uses); err != nil {
		return err
	}
	if err := lock(ctx, tx, uses); err != nil {
		return err
	}
	for _, use := range uses {
		kept, err := tx.Exec(ctx, `
			update github_send_allowances set used = used - $3 where share = $1 and minute = $2 and used > $3
		`, use.Share.Key, minute, use.quantity())
		if err == nil && kept.RowsAffected() == 0 {
			_, err = tx.Exec(ctx, `
				delete from github_send_allowances where share = $1 and minute = $2 and used <= $3
			`, use.Share.Key, minute, use.quantity())
		}
		if err != nil {
			return fmt.Errorf("give back %d uses of the GitHub send share %s: %w", use.quantity(), use.Share.Key, err)
		}
	}
	return nil
}
