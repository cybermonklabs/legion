//go:build testhooks

package projects_test

const keyedMemberTerms = `members_seed as (
		select ($1::text[])[i] as key, ($2::text[])[i] as priority
		from generate_subscripts($1::text[], 1) as seed(i)
	), members_spread as (
		select s.key, s.priority, 0 as depth from members_seed s
		union all
		select c.key, m.priority, m.depth + 1
		from members_spread m
		cross join lateral (
			select c.key from issues c where c.parent_key = m.key offset 0
		) c
		where m.depth < 32
	), members as (
		select distinct key, priority from members_spread
	)`

const priorityNewestEventKeyedWalkQuery = `with recursive ` + keyedMemberTerms + `, member_event as materialized (
		select member_issue.key, last_seq_event.created_at
		from (select distinct key from members) member_issue
		cross join lateral (
			select i.key, i.last_seq, i.project_key from issues i where i.key = member_issue.key offset 0
		) i
		cross join lateral (
			select last_seq_event.created_at
			from events last_seq_event
			where last_seq_event.issue_key = i.key and last_seq_event.seq = i.last_seq
			limit 1
		) last_seq_event
		where (cardinality($3::text[]) = 0 or i.project_key = any($3::text[]))
	)
	select m.priority, max(member_event.created_at)
	from members m
	join member_event on member_event.key = m.key
	group by m.priority`

const newestEventWalkCTE = "CTE members_spread"
