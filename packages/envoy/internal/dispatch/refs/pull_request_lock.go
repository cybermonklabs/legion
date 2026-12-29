package refs

// PullRequestHeadLockKeyOf is the SQL of the link-read key of repo as it is spelled, in lower case. Every running build
// and the lock registry (store/advisorystore) take this key, so a trailing .git stays in it.
func PullRequestHeadLockKeyOf(repo string) string {
	return `hashtextextended('pull-request-link-read:' || lower(` + repo + `) || '#' || number::text, 0)`
}

var PullRequestHeadLockKey = PullRequestHeadLockKeyOf("$1")

var PullRequestHeadLock = `select pg_advisory_xact_lock(` + PullRequestHeadLockKey + `) from (values ($2::bigint)) pr(number)`

var PullRequestHeadsLock = `
	select pg_advisory_xact_lock(key)
	from (select distinct ` + PullRequestHeadLockKey + ` as key
		from unnest($2::bigint[]) as pr(number) order by key offset 0) keys`

// PullRequestWritersMark retains the names whose link-read keys this transaction holds. An item settles in the
// transaction only where its own name is among them.
const PullRequestWritersMark = `
	select set_config('dispatch.pull_request_item_writers',
		coalesce(jsonb_agg(item order by item collate "C"), '[]'::jsonb)::text, true)
	from (
		select jsonb_array_elements_text(
			coalesce(nullif(current_setting('dispatch.pull_request_item_writers', true), ''), '[]')::jsonb) as item
		union
		select lower(pr.repo) || '#' || pr.number::text
		from unnest($1::text[], $2::bigint[]) pr(repo, number)
	) items`
