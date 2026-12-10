package refs

// PullRequestHeadLockKey is the existing head publication/parking namespace.
const PullRequestHeadLockKey = `hashtextextended('pull-request-link-read:' || lower($1) || '#' || number::text, 0)`

const PullRequestHeadLock = `select pg_advisory_xact_lock(` + PullRequestHeadLockKey + `) from (values ($2::bigint)) pr(number)`

// PullRequestHeadsLock takes multiple publication locks in the canonical key order.
const PullRequestHeadsLock = `
	select pg_advisory_xact_lock(key)
	from (select distinct ` + PullRequestHeadLockKey + ` as key
		from unnest($2::bigint[]) as pr(number) order by key offset 0) keys`
