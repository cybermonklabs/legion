
		with written as materialized (
			select event.id, event.type, event.issue_key, event.actor ->> 'id' as session
			from events event
			where event.actor ->> 'id' = any($1::text[])
			  and event.actor ->> 'kind' = 'session'
			  and event.issue_key is not null
		)
		select false as filed, issue.project_key, issue.key, '' as session, '' as role, '' as filer, 0::bigint as id
		from written
		join issues issue on issue.key = written.issue_key
		join issue_facts fact on fact.project_key = issue.project_key and fact.issue_key = issue.key
		where written.session = any($3::text[])
		union
		select false, issue.project_key, issue.key, '', '', '', 0
		from issues issue
		where issue.key = any($2::text[])
		union all
		select true, coalesce(filing.project_key, ''), written.issue_key, written.session,
		       coalesce(filing.filer_role, ''), coalesce(filing.filer_issue, ''), written.id
		from written
		left join issue_filings filing on filing.issue_key = written.issue_key
		where written.type = 'issue.created'
		order by filed, key, id
	