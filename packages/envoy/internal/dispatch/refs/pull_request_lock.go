package refs

func PullRequestHeadLockKeyOf(repo string) string {
	return `pg_catalog.hashtextextended('pull-request-link-read:' OPERATOR(pg_catalog.||) pg_catalog.lower(` + repo + `) OPERATOR(pg_catalog.||) '#' OPERATOR(pg_catalog.||) number::pg_catalog.text, 0)`
}

var PullRequestHeadLockKey = PullRequestHeadLockKeyOf("$1")

var PullRequestHeadLock = `select pg_catalog.pg_advisory_xact_lock(` + PullRequestHeadLockKey + `) from (values ($2::pg_catalog.int8)) pr(number)`

var PullRequestHeadsLock = `
	select pg_catalog.pg_advisory_xact_lock(key)
	from (select distinct ` + PullRequestHeadLockKey + ` as key
		from pg_catalog.unnest($2::pg_catalog.int8[]) as pr(number) order by key offset 0) keys`
