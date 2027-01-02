// Package githubsend keeps, for every Dispatch process, how many requests to GitHub each share of
// them used in each minute of the database's clock (github_send_allowances). A share is a key, a
// limit and a window: delivery's commit-pulls reads of one GitHub App installation are the share
// commit-pulls:<installation>, with 2,000 in 63 minutes (delivery.CommitPullShare).
//
// A use is one request of one share, or what the share's owner counts in its place: a use of the CI
// repair's share ci-repair-passes is a pass that sends. Take adds a use of each share of a set, or of
// none: where a share has no room for its use, Take answers that share and adds nothing to any share
// of the set. A refusal is an answer, not an SQL error, so the caller's transaction stays usable.
// Count adds a use of each share without a limit, CountUses adds several, Used answers how many a
// share's window holds, and GiveBack takes a use of each share back.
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

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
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

var errSharedTwice = errors.New("a set names each share once")

// check refuses a set whose shares are not whole, or that names a share twice, before the set
// reaches the database.
func check(shares []Share) error {
	keys := make(map[string]bool, len(shares))
	for _, share := range shares {
		if err := share.check(); err != nil {
			return err
		}
		if keys[share.Key] {
			return fmt.Errorf("%w: %s", errSharedTwice, share.Key)
		}
		keys[share.Key] = true
	}
	return nil
}

// Lock takes the locks of keys in tx, held until tx ends, in the order of their hashes, the same in
// every process. A transaction that writes more than once passes every key it will write in one call.
func Lock(ctx context.Context, tx pgx.Tx, keys ...string) error {
	if _, err := advisorystore.LockGitHubSendAllowances(keys).Exec(ctx, tx); err != nil {
		return fmt.Errorf("lock the GitHub send shares %s: %w", strings.Join(keys, ", "), err)
	}
	return nil
}

func lock(ctx context.Context, tx pgx.Tx, shares []Share) error {
	keys := make([]string, len(shares))
	for i, share := range shares {
		keys[i] = share.Key
	}
	return Lock(ctx, tx, keys...)
}

// Minute answers the minute of the database's clock.
func Minute(ctx context.Context, tx pgx.Tx) (time.Time, error) {
	var minute time.Time
	if err := tx.QueryRow(ctx, `select date_trunc('minute', clock_timestamp())`).Scan(&minute); err != nil {
		return time.Time{}, fmt.Errorf("read the database's minute: %w", err)
	}
	return minute, nil
}

// Take adds a use of each share in minute where every share has room for it: where the share's minutes
// from the first minute of its window that ends in minute on, a later minute too (as after a backward
// step of the database's clock), hold fewer uses than its Limit. Where a share has no room, Take
// answers the shares that have none, in the order of shares, and adds nothing to any share of the set;
// it reads and does not write, so tx stays usable. Each use it adds also deletes its share's minutes
// before that window. After an error, the caller rolls tx back.
func Take(ctx context.Context, tx pgx.Tx, minute time.Time, shares ...Share) ([]Share, error) {
	if err := check(shares); err != nil {
		return nil, err
	}
	if err := lock(ctx, tx, shares); err != nil {
		return nil, err
	}
	var refused []Share
	for _, share := range shares {
		// The database compares the sum, so a window that Count has filled past any int64 still
		// answers a refusal.
		var full bool
		if err := tx.QueryRow(ctx, `
			select coalesce(sum(used), 0) >= $3::bigint from github_send_allowances where share = $1 and minute >= $2
		`, share.Key, share.since(minute), share.Limit).Scan(&full); err != nil {
			return nil, fmt.Errorf("read the GitHub send share %s: %w", share.Key, err)
		}
		if full {
			refused = append(refused, share)
		}
	}
	if len(refused) > 0 {
		return refused, nil
	}
	return nil, add(ctx, tx, minute, 1, shares)
}

// Count adds a use of each share in minute, however many uses the share's window holds. It also
// deletes each share's minutes before that window.
func Count(ctx context.Context, tx pgx.Tx, minute time.Time, shares ...Share) error {
	return CountUses(ctx, tx, minute, 1, shares...)
}

// CountUses is Count with uses uses of each share, at least one.
func CountUses(ctx context.Context, tx pgx.Tx, minute time.Time, uses int64, shares ...Share) error {
	if uses < 1 {
		return fmt.Errorf("count %d uses of a GitHub send share, want at least one", uses)
	}
	if err := check(shares); err != nil {
		return err
	}
	if err := lock(ctx, tx, shares); err != nil {
		return err
	}
	return add(ctx, tx, minute, uses, shares)
}

// Used answers how many uses the window of share that ends in minute holds, and those of a later
// minute, as Take counts them.
func Used(ctx context.Context, tx pgx.Tx, minute time.Time, share Share) (uses int64, err error) {
	if err := share.check(); err != nil {
		return 0, err
	}
	if err := Lock(ctx, tx, share.Key); err != nil {
		return 0, err
	}
	if err := tx.QueryRow(ctx, `
		select coalesce(sum(used), 0)::bigint from github_send_allowances where share = $1 and minute >= $2
	`, share.Key, share.since(minute)).Scan(&uses); err != nil {
		return 0, fmt.Errorf("read the uses of the GitHub send share %s: %w", share.Key, err)
	}
	return uses, nil
}

func add(ctx context.Context, tx pgx.Tx, minute time.Time, uses int64, shares []Share) error {
	for _, share := range shares {
		if _, err := tx.Exec(ctx, `
			insert into github_send_allowances (share, minute, used) values ($1, $2, $3)
			on conflict (share, minute) do update set used = github_send_allowances.used + excluded.used
		`, share.Key, minute, uses); err != nil {
			return fmt.Errorf("add uses of the GitHub send share %s: %w", share.Key, err)
		}
		if _, err := tx.Exec(ctx, `
			delete from github_send_allowances where share = $1 and minute < $2
		`, share.Key, share.since(minute)); err != nil {
			return fmt.Errorf("delete the minutes before the window of the GitHub send share %s: %w", share.Key, err)
		}
	}
	return nil
}

// GiveBack takes back a use of each share, added in minute. Where that minute of a share holds no use,
// as once it has left the share's window, it takes back nothing.
func GiveBack(ctx context.Context, tx pgx.Tx, minute time.Time, shares ...Share) error {
	if err := check(shares); err != nil {
		return err
	}
	if err := lock(ctx, tx, shares); err != nil {
		return err
	}
	for _, share := range shares {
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
	}
	return nil
}
