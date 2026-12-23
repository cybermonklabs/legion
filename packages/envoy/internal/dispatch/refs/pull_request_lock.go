package refs

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// PullRequestHeadLockKeyOf is the lock of the pull request named by the repository expression repo
// and a column named number, that orders a head's publication against the link reads owed for it
// even when no head or owed row exists, and keeps two writers from moving one pull request's issue
// at once: the delivery's head write, the merge window's park, the walk of the stored pull requests
// (delivery.AttributePullRequests), the store of a completed pull request and the merge bot's
// retirement of a split half (mergebotstore.Store.RetireStagingHalf) take it before they read
// either. It hashes the lowercased repository and number in a namespace reserved for this lock, as
// the deploy lock does for deploys. The head write, whose drop of a row stored under a second
// spelling runs under it, and the store of a completed pull request try it in their transactions
// (TryPullRequestHeadLock) and wait for a held one outside them (PullRequestHeadKey); the walk
// tries each of its pull requests' locks and leaves a pull request whose lock is held for a later
// pass; the park and the CI reconcile's write of what GitHub answered (delivery.HoldPullRequestHead)
// hold it before any transaction of theirs begins (PullRequestHeadKey), waiting for a held one
// outside any transaction.
func PullRequestHeadLockKeyOf(repo string) string {
	return `hashtextextended('pull-request-link-read:' || lower(` + repo + `) || '#' || number::text, 0)`
}

// PullRequestHeadLockKey is that key over the first bound parameter.
var PullRequestHeadLockKey = PullRequestHeadLockKeyOf("$1")

// PullRequestHeadLock waits for the lock of the pull request $1#$2 for the rest of its transaction.
var PullRequestHeadLock = `select pg_advisory_xact_lock(` + PullRequestHeadLockKey + `) from (values ($2::bigint)) pr(number)`

// PullRequestHeadsLock takes multiple publication locks in the canonical key order.
var PullRequestHeadsLock = `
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
