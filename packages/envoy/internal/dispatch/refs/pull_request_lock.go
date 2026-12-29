package refs

func PullRequestHeadLockKeyOf(repo string) string {
	return `hashtextextended('pull-request-link-read:' || regexp_replace(lower(` + repo + `), '\.git$', '') || '#' || number::text, 0)`
}

var PullRequestHeadLockKey = PullRequestHeadLockKeyOf("$1")

var PullRequestHeadLock = `select pg_advisory_xact_lock(` + PullRequestHeadLockKey + `) from (values ($2::bigint)) pr(number)`

var PullRequestHeadsLock = `
	select pg_advisory_xact_lock(key)
	from (select distinct ` + PullRequestHeadLockKey + ` as key
		from unnest($2::bigint[]) as pr(number) order by key offset 0) keys`

// PullRequestWritersMark retains the items whose advisory locks this transaction holds.
const PullRequestWritersMark = `
	select set_config('dispatch.pull_request_item_writers',
		coalesce(jsonb_agg(item order by item collate "C"), '[]'::jsonb)::text, true)
	from (
		select jsonb_array_elements_text(
			coalesce(nullif(current_setting('dispatch.pull_request_item_writers', true), ''), '[]')::jsonb) as item
		union
		select regexp_replace(lower(pr.repo), '\.git$', '') || '#' || pr.number::text
		from unnest($1::text[], $2::bigint[]) pr(repo, number)
	) items`
