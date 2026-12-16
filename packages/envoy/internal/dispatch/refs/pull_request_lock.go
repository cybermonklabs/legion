package refs

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// PullRequestHeadLockKey is the lock of the pull request $1#number, number a column of its
// statement, that orders a head's publication against the link reads owed for it even when no head
// or owed row exists: the delivery's head write, the merge window's park and the merge bot's
// retirement of a split half (mergebotstore.Store.RetireStagingHalf) take it before they read
// either. It hashes the lowercased repository and number in a namespace reserved for this lock, as
// the deploy lock does for deploys. The head write tries it in its transaction
// (TryPullRequestHeadLock), and the park holds it before its transaction begins
// (PullRequestHeadKey), each waiting for a held one outside any transaction. The CI reconcile's
// stamp of a head (delivery.LockPullRequestHead) and the drop of a pull request's row stored under
// a second spelling (delivery's rekeyAndDropHead) wait for it inside their transactions
// (PullRequestHeadLock).
const PullRequestHeadLockKey = `hashtextextended('pull-request-link-read:' || lower($1) || '#' || number::text, 0)`

// PullRequestHeadLock takes the lock of the pull request $1#$2 for the rest of its transaction,
// waiting inside it for a holder.
const PullRequestHeadLock = `select pg_advisory_xact_lock(` + PullRequestHeadLockKey + `) from (values ($2::bigint)) pr(number)`

// PullRequestHeadsLock takes multiple publication locks in the canonical key order.
const PullRequestHeadsLock = `
	select pg_advisory_xact_lock(key)
	from (select distinct ` + PullRequestHeadLockKey + ` as key
		from unnest($2::bigint[]) as pr(number) order by key offset 0) keys`

// pullRequestHeadOf is PullRequestHeadLockKey for the pull request $1#$2 ($2 a bigint).
const pullRequestHeadOf = `hashtextextended('pull-request-link-read:' || lower($1) || '#' || $2::bigint::text, 0)`

// TryPullRequestHeadLock tries the lock of the pull request $1#$2 for the rest of its transaction,
// and answers whether it took it.
const TryPullRequestHeadLock = `select pg_try_advisory_xact_lock(` + pullRequestHeadOf + `)`

// PullRequestHeadKey is the lock of repo#number as a hold takes it, waited for outside any
// transaction (store.Pool.BeginHolding) by a writer that found it held.
func PullRequestHeadKey(repo string, number int64) store.AdvisoryKey {
	return store.AdvisoryKey{
		What:    fmt.Sprintf("the head link read lock of %s#%d", repo, number),
		Session: `select pg_advisory_lock(` + pullRequestHeadOf + `)`,
		Xact:    `select pg_advisory_xact_lock(` + pullRequestHeadOf + `)`,
		Unlock:  `select pg_advisory_unlock(` + pullRequestHeadOf + `)`,
		Args:    []any{repo, number},
	}
}
