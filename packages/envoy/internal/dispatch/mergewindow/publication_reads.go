package mergewindow

const windowPendingPublicationsSQL = `select a.head_sha,
		coalesce(array_agg(a.id) filter (where a.received_run_id>0 and a.creates_run),'{}'::bigint[]),
		coalesce(array_agg(a.received_run_id) filter (where a.received_run_id>0 and a.creates_run),'{}'::bigint[]),
		coalesce(array_agg(a.id) filter (where a.received_run_id>0),'{}'::bigint[]),
		coalesce(array_agg(a.id) filter (where a.received_run_id=0 and a.creates_run),'{}'::bigint[]),
		coalesce(array_agg(a.id) filter (where a.attempted_at<=$5 and not(a.creates_run and a.received_run_id>0)),'{}'::bigint[]),
		exists (select 1 from merge_window_post_attempts h where h.repo=$1 and h.head_sha=a.head_sha and h.unresolved
			and h.received_run_id=0 and h.success_held_until>$3)
		from merge_window_post_attempts a
		where a.repo=$1 and a.head_sha=any($2::text[]) and a.unresolved and (a.observe_after is null or a.observe_after<=$3)
		group by a.head_sha order by min(coalesce(a.observe_after,'-infinity'::timestamptz)),a.head_sha limit $4`

const namedPendingPublicationsSQL = `select a.head_sha,
		coalesce(array_agg(a.id) filter (where a.received_run_id>0 and a.creates_run),'{}'::bigint[]),
		coalesce(array_agg(a.received_run_id) filter (where a.received_run_id>0 and a.creates_run),'{}'::bigint[]),
		coalesce(array_agg(a.id) filter (where a.received_run_id>0),'{}'::bigint[]),
		coalesce(array_agg(a.id) filter (where a.received_run_id=0 and a.creates_run),'{}'::bigint[]),
		coalesce(array_agg(a.id) filter (where a.attempted_at<=$5 and not(a.creates_run and a.received_run_id>0)),'{}'::bigint[]),
		exists (select 1 from check_run_post_attempts h where h.repo=$1 and h.head_sha=a.head_sha and h.unresolved and h.check_name=$6
			and h.received_run_id=0 and h.success_held_until>$3)
		from check_run_post_attempts a
		where a.repo=$1 and a.head_sha=any($2::text[]) and a.unresolved and a.check_name=$6 and (a.observe_after is null or a.observe_after<=$3)
		group by a.head_sha order by min(coalesce(a.observe_after,'-infinity'::timestamptz)),a.head_sha limit $4`

const windowUnreadPublicationsSQL = `select distinct head_sha from merge_window_post_attempts
		where repo=$1 and head_sha=any($2::text[]) and unresolved`

const namedUnreadPublicationsSQL = `select distinct head_sha from check_run_post_attempts
		where repo=$1 and head_sha=any($2::text[]) and unresolved and check_name=$3`
