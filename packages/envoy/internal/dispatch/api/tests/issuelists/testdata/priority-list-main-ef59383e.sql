with recursive priority_page as materialized (
		select p.key, p.own, p.inherited, p.place,
		       spec.id as spec_id,
		       r.priority, r.priority_source, r.repo, r.repo_too_deep, r.component_owner
		from (select m.issue_key as key, m.own, m.inherited,
		       row_number() over (order by case m.status
		when 'triage' then 1
		when 'icebox' then 2
		when 'backlog' then 3
		when 'todo' then 4
		when 'in_progress' then 5
		when 'testing' then 6
		when 'needs_review' then 7
		when 'retro' then 8
		when 'done' then 9
		else 10
		end, m.rank, m.created_at, m.issue_key) as place
		from priority_members m
		where m.priority_id = $1 and (not $2::boolean or m.closed_at is null) and exists (select from priority_nodes live where live.kind = 'priority'
			and live.id = $1 and live.state = 'live')) p
		left join artifacts spec on spec.is_primary and spec.issue_key = p.key collate "C"
		left join issue_resolved r on r.issue_key = p.key collate "C"
	), issues_scan as materialized (
		select i.key, i.project_key, i.title, i.status, i.priority, i.rank, i.labels, i.parent_key,
		       i.repo, i.due_date, i.assignee, i.route, i.updated_at, i.last_seq, i.created_by, i.created_at,
		       i.claimed_by, i.claimed_at, i.tasks_done, i.tasks_total, i.closed_at
		from issues i
		where i.key collate "C" in (select key collate "C" from priority_page)
		   or i.parent_key collate "C" in (select key collate "C" from priority_page)
	), comp_owner as (
		select p.key, p.component_owner as owner_key, ic.mode, ic.reason
		from priority_page p
		join issue_components ic on ic.issue_key = p.component_owner collate "C"
	), comp_members as (
		select m.issue_key collate "C" as owner_key,
		       coalesce(array_agg(m.component_id order by m.component_id) filter (where x.id is not null), '{}'::text[]) as ids,
		       coalesce(array_agg(m.component_id order by m.component_id) filter (where m.component_id is not null and x.id is null), '{}'::text[]) as unknown
		from issue_component_members m
		left join components x on x.project_key = m.project_key and x.id = m.component_id
		where m.issue_key in (select owner_key from comp_owner)
		group by 1
	), comp as (
		select o.key, o.owner_key, o.mode, o.reason, coalesce(cm.ids, '{}'::text[]) as ids, coalesce(cm.unknown, '{}'::text[]) as unknown
		from comp_owner o left join comp_members cm on cm.owner_key = o.owner_key
	)
	select (select count(*) from priority_page) as total,
	       false as more,
	       true as in_page,
	       n.place,
	       i.key, i.title, i.status, i.priority, i.rank, i.labels, i.parent_key,
	       n.blockers_keys,
	       n.adv_ids, n.adv_revision, n.adv_inherited,
	       null::timestamptz, null::jsonb,
	       n.res_priority, n.res_priority_source,
	       i.assignee, i.route, i.updated_at, i.last_seq, coalesce((select revision from delivery_rank_issue_revisions where issue_key = i.key), 0), i.created_by, i.created_at,
	       coalesce(n.spec_id::text, ''),
	       i.claimed_by, i.claimed_at,
	       case when i.closed_at is null then n.open_asks_total else 0 end,
	       i.tasks_done, i.tasks_total, n.children_done, n.children_total,
	       n.comp_owner_key, n.comp_mode, n.comp_reason, n.comp_ids, n.comp_unknown,
	       i.repo, coalesce(n.res_repo, repo_default.default_repo), coalesce(n.res_repo_too_deep, false),
	       to_char(i.due_date, 'YYYY-MM-DD'),
	       i.closed_at
	from (
		select p.key, p.place,
		       coalesce(blockers.keys, '{}') as blockers_keys,
		       case
		           when other_adv.ids is null then case when p.own then array[$1::text collate "C"] else '{}'::text[] end
		           when p.own then array_prepend($1::text collate "C", other_adv.ids)
		           else other_adv.ids
		       end as adv_ids,
		       coalesce(adv_rev.revision, 0) as adv_revision,
		       case
		           when other_adv.inherited is null then case when p.inherited then array[$1::text collate "C"] else '{}'::text[] end
		           when p.inherited then array_prepend($1::text collate "C", other_adv.inherited)
		           else other_adv.inherited
		       end as adv_inherited,
		       p.priority as res_priority, p.priority_source as res_priority_source,
		       p.repo as res_repo, p.repo_too_deep as res_repo_too_deep,
		       p.spec_id,
		       coalesce(open_asks.total, 0) as open_asks_total,
		       coalesce(progress.children_done, 0) as children_done,
		       coalesce(progress.children_total, 0) as children_total,
		       comp.owner_key as comp_owner_key, comp.mode as comp_mode, comp.reason as comp_reason,
		       comp.ids as comp_ids, comp.unknown as comp_unknown
		from priority_page p
		left join (
			select l.issue_key collate "C" as issue_key, array_agg(l.target_key order by l.target_key) as keys
			from issue_links l
			where l.kind = 'blocked_by'
			  and l.issue_key collate "C" in (select key collate "C" from priority_page)
			group by 1
		) blockers on blockers.issue_key = p.key collate "C"
		left join (
			select a.issue_key collate "C" as issue_key, count(*) as total
			from asks a
			where a.state = 'open'
			  and a.issue_key collate "C" in (select key collate "C" from priority_page)
			group by 1
		) open_asks on open_asks.issue_key = p.key collate "C"
		left join (
			select c.parent_key collate "C" as parent_key,
			       count(*) filter (where c.status = 'done') as children_done,
			       count(*) as children_total
			from issues_scan c
			where c.parent_key is not null
			group by 1
		) progress on progress.parent_key = p.key collate "C"
		left join (
			select m.issue_key collate "C" as issue_key,
			       array_agg(m.priority_id collate "C") filter (where m.own) as ids,
			       array_agg(m.priority_id collate "C") filter (where m.inherited) as inherited
			from priority_members m
			join priority_nodes live on live.kind = 'priority' and live.id = m.priority_id
			and live.state = 'live'
			where m.priority_id <> $1
			  and m.issue_key collate "C" in (select key collate "C" from priority_page)
			group by 1
		) other_adv on other_adv.issue_key = p.key collate "C"
		left join (
			select t.from_id collate "C" as issue_key, max(t.seq) as revision
			from priority_tuples t
			where t.from_kind = 'issue' and t.kind = 'advances'
			  and t.to_kind = 'priority'
			  and t.from_id collate "C" in (select key collate "C" from priority_page)
			group by 1
		) adv_rev on adv_rev.issue_key = p.key collate "C"
		left join comp on comp.key = p.key collate "C"
		offset 0
	) n
	join issues_scan i on i.key = n.key collate "C"
	left join projects repo_default on repo_default.key = i.project_key
