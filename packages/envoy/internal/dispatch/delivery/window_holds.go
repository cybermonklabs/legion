package delivery

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Event intake and the reconcile's lease holder both write the window's rows. Repository keys
// exclude multi-pull writers from single-pull writers without taking every pull's key. All writes
// take repository keys first, ordered by the lowered names they hash, then a pull's key if needed.
// Earlier builds hold only rows, so writes also take those rows NOWAIT inside and wait for a held
// one outside the transaction, or use TryWrite's rollback-only probe for an insert.

// windowRepoKey is the key of the merge window rows of repo, shared or exclusive.
func windowRepoKey(repo string, shared bool) store.AdvisoryKey {
	mode, what := "", "the merge window rows of "+repo
	if shared {
		mode, what = "_shared", what+" for share"
	}
	call := func(function string) string {
		return `select ` + function + mode + `(hashtextextended('pull_request_window_facts:' || lower($1), 0))`
	}
	return store.AdvisoryKey{What: what, Session: call("pg_advisory_lock"), Xact: call("pg_advisory_xact_lock"),
		Unlock: call("pg_advisory_unlock"), Args: []any{repo}}
}

// windowPullKey is the key of the merge window rows of repo's pull request number.
func windowPullKey(repo string, number int) store.AdvisoryKey {
	call := func(function string) string {
		return `select ` + function + `(hashtextextended('pull_request_window_facts:' || lower($1) || '#' || $2::bigint::text, 0))`
	}
	return store.AdvisoryKey{What: "the merge window rows of " + repo + " pull request " + strconv.Itoa(number),
		Session: call("pg_advisory_lock"), Xact: call("pg_advisory_xact_lock"), Unlock: call("pg_advisory_unlock"),
		Args: []any{repo, int64(number)}}
}

const (
	windowFactsRow  = `select 1 from pull_request_window_facts where repo = $1 and number = $2 for update`
	windowChecksRow = `select 1 from pull_request_window_checks where repo = $1 and number = $2 and head_sha = $3 for update`
)

// windowPullHold is the hold of a write of the facts and reviews of repo's pull request number.
func windowPullHold(repo string, number int) []store.HoldStep {
	return []store.HoldStep{store.HoldKeys(windowRepoKey(repo, true), windowPullKey(repo, number)).
		AwaitingRows(windowFactsRow, windowFactsRow+` nowait`, repo, number)}
}

// windowChecksHold is the hold of a write of the checks of repo's pull request number at head, and
// of its facts row too where facts is set.
func windowChecksHold(repo string, number int, head string, facts bool) []store.HoldStep {
	step := store.HoldKeys(windowRepoKey(repo, true), windowPullKey(repo, number)).
		AwaitingRows(windowChecksRow, windowChecksRow+` nowait`, repo, number, head)
	if facts {
		step = step.AwaitingRows(windowFactsRow, windowFactsRow+` nowait`, repo, number)
	}
	return []store.HoldStep{step}
}

// windowGroupsHold is the hold of a write of repo's merge groups alone.
func windowGroupsHold(repo string) []store.HoldStep {
	return []store.HoldStep{store.HoldKeys(windowRepoKey(repo, true))}
}

// windowReposHold is the hold of a write of several pull requests' rows of repos, rows being the
// select of them, `for update`, with its args.
func windowReposHold(repos []string, rows string, args ...any) []store.HoldStep {
	return []store.HoldStep{store.HoldKeys(windowReposKeys(repos)...).AwaitingRows(rows, rows+` nowait`, args...)}
}

// windowReposKeys is the exclusive keys of repos in the order a write takes them: by the lowered
// name each key hashes, once each, so two writers that spell a repository in different cases take
// its key at the same place.
func windowReposKeys(repos []string) []store.AdvisoryKey {
	names := make([]string, 0, len(repos))
	for _, repo := range repos {
		names = append(names, strings.ToLower(repo))
	}
	slices.Sort(names)
	names = slices.Compact(names)
	keys := make([]store.AdvisoryKey, 0, len(names))
	for _, name := range names {
		keys = append(keys, windowRepoKey(name, false))
	}
	return keys
}

func runWindowWrite[T any](ctx context.Context, pool *store.Pool, steps []store.HoldStep, write func(pgx.Tx) (T, error)) (T, error) {
	var result T
	err := pool.RunHolding(ctx, pgx.TxOptions{}, steps, func(tx pgx.Tx) error {
		var err error
		result, err = write(tx)
		return err
	})
	return result, err
}
