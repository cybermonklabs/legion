package refs

const (
	PullRequestHeadLockKeyPrefix = `hashtextextended('pull-request-link-read:' || lower(`
	PullRequestHeadLockKeySuffix = `) || '#' || number::text, 0)`
)

func PullRequestHeadLockKeyOf(repo string) string {
	return PullRequestHeadLockKeyPrefix + repo + PullRequestHeadLockKeySuffix
}

const PullRequestHeadLockKey = PullRequestHeadLockKeyPrefix + "$1" + PullRequestHeadLockKeySuffix

const PullRequestHeadLock = `select pg_advisory_xact_lock(` + PullRequestHeadLockKey + `) from (values ($2::bigint)) pr(number)`

const PullRequestHeadsLock = `
	select pg_advisory_xact_lock(key)
	from (select distinct ` + PullRequestHeadLockKey + ` as key
		from unnest($2::bigint[]) as pr(number) order by key offset 0) keys`
