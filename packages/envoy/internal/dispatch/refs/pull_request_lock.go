package refs

// PullRequestHeadLockKeyPrefix and PullRequestHeadLockKeySuffix enclose the repository's expression in
// PullRequestHeadLockKeyOf. An owner store's statement is a constant, so it is composed from them.
const (
	PullRequestHeadLockKeyPrefix = `hashtextextended('pull-request-link-read:' || lower(`
	PullRequestHeadLockKeySuffix = `) || '#' || number::text, 0)`
)

func PullRequestHeadLockKeyOf(repo string) string {
	return PullRequestHeadLockKeyPrefix + repo + PullRequestHeadLockKeySuffix
}

var PullRequestHeadLockKey = PullRequestHeadLockKeyOf("$1")

var PullRequestHeadsLock = `
	select pg_advisory_xact_lock(key)
	from (select distinct ` + PullRequestHeadLockKey + ` as key
		from unnest($2::bigint[]) as pr(number) order by key offset 0) keys`
