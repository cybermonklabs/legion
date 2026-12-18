package refs

// PullRequestHeadLockKeyOf is the head publication and backlog-move namespace's key over a repository
// expression, beside a column named number: the transaction advisory lock the head write, the
// move to backlog and the walk of the stored merged pull requests (delivery.AttributePullRequests) all take
// for one pull request, so no two of them move it at once. Hash the lowercased repository and
// number, as the deploy program's lock hashes its own. Read in a statement after taking it.
func PullRequestHeadLockKeyOf(repo string) string {
	return `hashtextextended('pull-request-link-read:' || lower(` + repo + `) || '#' || number::text, 0)`
}

// PullRequestHeadLockKey is that key over the first bound parameter.
var PullRequestHeadLockKey = PullRequestHeadLockKeyOf("$1")

var PullRequestHeadLock = `select pg_advisory_xact_lock(` + PullRequestHeadLockKey + `) from (values ($2::bigint)) pr(number)`

// PullRequestHeadsLock takes multiple publication locks in the canonical key order.
var PullRequestHeadsLock = `
	select pg_advisory_xact_lock(key)
	from (select distinct ` + PullRequestHeadLockKey + ` as key
		from unnest($2::bigint[]) as pr(number) order by key offset 0) keys`
