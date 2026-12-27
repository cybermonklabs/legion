package store

const fillIssueSessionsFirstBatchQuery = `
	with batch as materialized (
		select issue_key, seq, actor, created_at
		  from events
		 where issue_key is not null
		 order by issue_key, seq
		 limit $1
	), ` + fillIssueSessionsBatchTail

const fillIssueSessionsNextBatchQuery = `
	with batch as materialized (
		select issue_key, seq, actor, created_at
		  from events
		 where (issue_key, seq) > ($1, $2)
		 order by issue_key, seq
		 limit $3
	), ` + fillIssueSessionsBatchTail

const fillIssueSessionsBatchTail = `pairs as (
		select issue_key, actor->>'id' as session_id, min(created_at) as first_at
		  from batch
		 where actor->>'kind' = 'session' and actor->>'id' is not null
		 group by issue_key, actor->>'id'
	), parents as materialized (
		select issue.key
		  from public.issues issue
		 where issue.key in (select issue_key from pairs)
		 order by issue.key
		   for key share of issue nowait
	), filled as (
		insert into issue_sessions (issue_key, session_id, first_at)
		select pairs.issue_key, pairs.session_id, pairs.first_at
		  from pairs join parents on parents.key = pairs.issue_key
		on conflict (issue_key, session_id) do update
		   set first_at = excluded.first_at
		 where excluded.first_at < issue_sessions.first_at
		returning 1
	), last_row as (
		select issue_key, seq
		  from batch
		 order by issue_key desc, seq desc
		 limit 1
	)
	select (select count(*) from filled),
	       (select issue_key from last_row),
	       (select seq from last_row)
`

type Store struct{}

func (s *Store) tryFillIssueSessionsBatch(query func(string, ...any)) {
	query(fillIssueSessionsFirstBatchQuery, 5000)
	query(fillIssueSessionsNextBatchQuery, "ISSUE-1", 1, 5000)
	query(fillIssueSessionsFirstBatchQuery, 5000)
	query("" + // want `^ownerlocks: the statement in Store\.tryFillIssueSessionsBatch takes a row lock on`
		`
	with batch as materialized (
		select issue_key, seq, actor, created_at
		  from events
		 where issue_key is not null
		 order by issue_key, seq
		 limit $1
	), pairs as (
		select issue_key, actor->>'id' as session_id, min(created_at) as first_at
		  from batch
		 where actor->>'kind' = 'Session' and actor->>'id' is not null
		 group by issue_key, actor->>'id'
	), parents as materialized (
		select issue.key
		  from public.issues issue
		 where issue.key in (select issue_key from pairs)
		 order by issue.key
		   for key share of issue nowait
	), filled as (
		insert into issue_sessions (issue_key, session_id, first_at)
		select pairs.issue_key, pairs.session_id, pairs.first_at
		  from pairs join parents on parents.key = pairs.issue_key
		on conflict (issue_key, session_id) do update
		   set first_at = excluded.first_at
		 where excluded.first_at < issue_sessions.first_at
		returning 1
	), last_row as (
		select issue_key, seq
		  from batch
		 order by issue_key desc, seq desc
		 limit 1
	)
	select (select count(*) from filled),
	       (select issue_key from last_row),
	       (select seq from last_row)
`)
	query("" + // want `^ownerlocks: the statement in Store\.tryFillIssueSessionsBatch takes a row lock on`
		`
	with batch as materialized (
		select issue_key, seq, actor, created_at
		  from events
		 where issue_key is not null
		 order by issue_key, seq
		 limit $1
	), pairs as (
		select issue_key, actor->>'id' as session_id, min(created_at) as first_at
		  from batch
		 where actor->>'kind' = 'session' and actor->>'id' is not null
		 group by issue_key, actor->>'id'
	), parents as materialized (
		select issue.key
		  from public.issues issue
		 where issue.key in (select issue_key from pairs)
		 order by issue.key
		   for key share of issue
	), filled as (
		insert into issue_sessions (issue_key, session_id, first_at)
		select pairs.issue_key, pairs.session_id, pairs.first_at
		  from pairs join parents on parents.key = pairs.issue_key
		on conflict (issue_key, session_id) do update
		   set first_at = excluded.first_at
		 where excluded.first_at < issue_sessions.first_at
		returning 1
	), last_row as (
		select issue_key, seq
		  from batch
		 order by issue_key desc, seq desc
		 limit 1
	)
	select (select count(*) from filled),
	       (select issue_key from last_row),
	       (select seq from last_row)
`)
}
