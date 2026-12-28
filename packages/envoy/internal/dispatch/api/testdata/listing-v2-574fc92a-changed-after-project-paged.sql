with recursive changed_candidates as (
		select i.*, 1 as examined, (case when ((cardinality($1::text[]) = 0 or i.project_key = any($1::text[]))
		  and /* project access: ProjectClause */ coalesce((coalesce(($19::jsonb->>'all')::boolean, false) or ($19::jsonb->'sees') ? (i.project_key)), false)
		  and (cardinality($2::text[]) = 0 or i.status = any($2::text[]))
		  and ($3 = '' or i.parent_key = $3)
		  and ($4::timestamptz is null or i.updated_at >= $4)
		  and ($18::timestamptz is null or i.updated_at < $18)
		  and ($5::text[] = '{}' or (select array_agg(translate(label, $16::text, $17::text)) from unnest(i.labels) as label) @> $5)
		  and (not $6::boolean or i.closed_at is null)
		  and ($9::timestamptz is null or i.closed_at >= $9)
		  and ($10::timestamptz is null or i.closed_at < $10)) then 1 else 0 end) as passed
		from (select i.key, i.project_key, i.parent_key, i.status, i.priority, i.rank, i.labels, i.repo, i.route, i.updated_at, i.created_at, i.closed_at, l.last_event_id
			from (select l.key, l.last_event_id
			from issue_last_event l
			where l.last_event_id > $20 and l.last_event_id <= $21 and l.project_key = any($1::text[])
			order by l.project_key, l.last_event_id, l.key
			limit 1) l
			join issues i on i.key = l.key) i
		union all
		select i.*, w.examined + 1, w.passed + (case when ((cardinality($1::text[]) = 0 or i.project_key = any($1::text[]))
		  and /* project access: ProjectClause */ coalesce((coalesce(($19::jsonb->>'all')::boolean, false) or ($19::jsonb->'sees') ? (i.project_key)), false)
		  and (cardinality($2::text[]) = 0 or i.status = any($2::text[]))
		  and ($3 = '' or i.parent_key = $3)
		  and ($4::timestamptz is null or i.updated_at >= $4)
		  and ($18::timestamptz is null or i.updated_at < $18)
		  and ($5::text[] = '{}' or (select array_agg(translate(label, $16::text, $17::text)) from unnest(i.labels) as label) @> $5)
		  and (not $6::boolean or i.closed_at is null)
		  and ($9::timestamptz is null or i.closed_at >= $9)
		  and ($10::timestamptz is null or i.closed_at < $10)) then 1 else 0 end)
		from changed_candidates w
		cross join lateral (select i.key, i.project_key, i.parent_key, i.status, i.priority, i.rank, i.labels, i.repo, i.route, i.updated_at, i.created_at, i.closed_at, l.last_event_id
			from (select l.key, l.last_event_id
			from issue_last_event l
			where (l.last_event_id, l.key) > (w.last_event_id, w.key) and l.last_event_id <= $21 and l.project_key = any($1::text[])
			order by l.project_key, l.last_event_id, l.key
			limit 1) l
			join issues i on i.key = l.key) i
		where w.examined < 1000
		  and (w.passed < $22 or cardinality($7::smallint[]) > 0 or $8::boolean or cardinality($11::text[]) > 0 or $12::boolean or $13::boolean)
	), base_matched as materialized (
		select i.*
		from changed_candidates i
		where (cardinality($1::text[]) = 0 or i.project_key = any($1::text[]))
		  and /* project access: ProjectClause */ coalesce((coalesce(($19::jsonb->>'all')::boolean, false) or ($19::jsonb->'sees') ? (i.project_key)), false)
		  and (cardinality($2::text[]) = 0 or i.status = any($2::text[]))
		  and ($3 = '' or i.parent_key = $3)
		  and ($4::timestamptz is null or i.updated_at >= $4)
		  and ($18::timestamptz is null or i.updated_at < $18)
		  and ($5::text[] = '{}' or (select array_agg(translate(label, $16::text, $17::text)) from unnest(i.labels) as label) @> $5)
		  and (not $6::boolean or i.closed_at is null)
		  and ($9::timestamptz is null or i.closed_at >= $9)
		  and ($10::timestamptz is null or i.closed_at < $10)
		order by i.last_event_id, i.key
	), filter_chain as (
		select i.key as start, i.key, i.parent_key, i.project_key, i.priority, i.repo,
		       true as in_project, true as repo_open, true as priority_open, 0 as depth
		from base_matched i where (cardinality($7::smallint[]) > 0 or $8::boolean or cardinality($11::text[]) > 0 or $12::boolean or $13::boolean)
		union all
		select c.start, p.key, p.parent_key, c.project_key, p.priority, p.repo,
		       c.in_project and p.project_key = c.project_key,
		       c.repo_open and c.repo is null and p.project_key = c.project_key,
		       c.priority_open and c.priority is null,
		       c.depth + 1
		from filter_chain c cross join lateral (
			select p.key, p.parent_key, p.project_key, p.priority, p.repo
			from issues p
			where p.key = c.parent_key
			limit 1
		) p
		where c.depth < 32
	), filter_priority_chain as (
		select c.start, c.key, c.parent_key, c.priority, c.depth
		from filter_chain c
		where c.priority_open and (cardinality($7::smallint[]) > 0 or $8::boolean)
	), filter_priority as (
		select c.start as key, max(c.priority) as priority
		from filter_priority_chain c
		where c.priority is not null
		group by c.start
	), filter_advances_chain as not materialized (
		select c.start collate "C" as start, c.key as issue_key, c.depth
		from filter_chain c
		where cardinality($11::text[]) > 0 or $12::boolean or $13::boolean
	), filter_advances_current as (
		select distinct on (t.from_id, t.to_id) t.from_id, t.to_id, t.asserted
		from priority_tuples t
		where t.from_kind = 'issue' and t.kind = 'advances'
			and t.to_kind = 'priority'
			and t.from_id in (select issue_key from filter_advances_chain)
		order by t.from_id, t.to_id, t.seq desc
	), filter_advances as (
		select c.start as key,
		       coalesce(array_agg(distinct cu.to_id)
		                filter (where cu.asserted and live.id is not null and c.depth = 0), '{}') as own_ids,
		       coalesce(array_agg(distinct cu.to_id)
		                filter (where cu.asserted and live.id is not null and c.depth > 0), '{}') as inherited_ids
		from filter_advances_chain c
		left join filter_advances_current cu on cu.from_id = c.issue_key
		left join priority_nodes live on live.kind = 'priority' and live.id = cu.to_id
			and live.state = 'live'
		group by c.start
	), filtered as (
		select i.key, i.route, i.last_event_id
		from base_matched i
		where ((cardinality($7::smallint[]) = 0 and not $8::boolean)
		       or i.priority = any($7::smallint[])
		       or i.key in (select key from filter_priority where priority = any($7::smallint[]))
		       or ($8::boolean and i.priority is null and i.key not in (select key from filter_priority)))
		  and ((cardinality($11::text[]) = 0 and not $12::boolean and not $13::boolean)
		       or (not $15::boolean and (
		           i.key in (select key from filter_advances where own_ids && $11::text[] or inherited_ids && $11::text[])
		           or ($13::boolean and i.key in (select key from filter_advances where cardinality(own_ids) > 0 or cardinality(inherited_ids) > 0))
		           or ($12::boolean and i.key not in (select key from filter_advances where cardinality(own_ids) > 0 or cardinality(inherited_ids) > 0))
		       ))
		       or ($15::boolean and i.key in (
		           select fa.key from filter_advances fa
		           where exists (
		               select 1 from unnest(fa.own_ids) as p
		               where not (p = any(fa.inherited_ids))
		                 and ($13::boolean or p = any($11::text[]))
		           )
		       )))
	), page as (
		select i.key, i.last_event_id from filtered i
		order by i.last_event_id, i.key
		limit $22
	), subjects as (
		select key from page
	), subjects_chain as (
		select i.key as start, i.key, i.parent_key, i.project_key, i.priority, i.repo,
		       true as in_project, true as repo_open, true as priority_open, 0 as depth
		from subjects s join issues i on i.key = s.key
		union all
		select c.start, p.key, p.parent_key, c.project_key, p.priority, p.repo,
		       c.in_project and p.project_key = c.project_key,
		       c.repo_open and c.repo is null and p.project_key = c.project_key,
		       c.priority_open and c.priority is null,
		       c.depth + 1
		from subjects_chain c cross join lateral (
			select p.key, p.parent_key, p.project_key, p.priority, p.repo
			from issues p
			where p.key = c.parent_key
			limit 1
		) p
		where c.depth < 32
	), advances_chain as not materialized (
		select c.start collate "C" as start, c.key as issue_key, c.depth
		from subjects_chain c
	), advances_current as (
		select distinct on (t.from_id, t.to_id) t.from_id, t.to_id, t.seq, t.asserted
		from priority_tuples t
		where t.from_kind = 'issue' and t.kind = 'advances'
			and t.to_kind = 'priority'
			and t.from_id in (select issue_key from advances_chain)
		order by t.from_id, t.to_id, t.seq desc
	), advances as (
		select c.start as issue_key,
		       coalesce(array_agg(distinct cu.to_id collate "C" order by cu.to_id collate "C")
		                filter (where cu.asserted and live.id is not null and c.depth = 0), '{}') as ids,
		       coalesce(max(cu.seq) filter (where c.depth = 0), 0) as revision,
		       coalesce(array_agg(distinct cu.to_id collate "C" order by cu.to_id collate "C")
		                filter (where cu.asserted and live.id is not null and c.depth > 0), '{}') as inherited
		from advances_chain c
		left join advances_current cu on cu.from_id = c.issue_key
		left join priority_nodes live on live.kind = 'priority' and live.id = cu.to_id
			and live.state = 'live'
		group by c.start
	), comp_chain as (
		select c.start, c.project_key, c.key, c.parent_key, c.depth
		from subjects_chain c
		where c.in_project
	), comp_owner as (
		select distinct on (c.start collate "C") c.start as key, c.key as owner_key, ic.mode, ic.reason
		from comp_chain c join issue_components ic on ic.issue_key = c.key
		order by c.start collate "C", c.depth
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
	), repo_chain as (
		select c.start, c.project_key, c.parent_key, c.repo, c.depth
		from subjects_chain c
		where c.repo_open
	), repo as (
		select c.start as key,
		       max(c.repo) as owned,
		       bool_or(c.depth = 32 and c.repo is null and c.parent_key is not null) as too_deep
		from repo_chain c
		group by c.start
	), priority_resolved_chain as (
		select c.start, c.key, c.parent_key, c.priority, c.depth
		from subjects_chain c
		where c.priority_open
	), priority_resolved as (
		select c.start as key, max(c.priority) as priority,
		       max(c.key) filter (where c.depth > 0) as source
		from priority_resolved_chain c
		where c.priority is not null
		group by c.start
	)
	select i.key, i.title, i.status, i.priority, i.rank, i.labels, i.parent_key,
	       coalesce(blockers.keys, '{}'),
	       coalesce(advances.ids, '{}'), coalesce(advances.revision, 0), coalesce(advances.inherited, '{}'),
	       moved.created_at, moved.actor,
	       priority_resolved.priority, priority_resolved.source,
	       i.assignee, i.route, i.updated_at, i.last_seq, coalesce((select revision from delivery_rank_issue_revisions where issue_key = i.key), 0),
	       issue_unmet_blockers((select jsonb_object_agg(unmet_link.target_key, jsonb_build_object(
			'status', unmet_target.status,
			'close', unmet_target_delivery.close_disposition,
			'delegated', unmet_target.parent_key = (i.key),
			'integrations', unmet_target_delivery.integrations,
			'qualified', unmet_target_delivery.qualified,
			'owed', unmet_target_delivery.owed))
		from issue_links unmet_link join issues unmet_target on unmet_target.key = unmet_link.target_key left join lateral (
			select count(*) filter (where delivery_slot.merging) as integrations,
			       count(*) filter (where delivery_slot.merging and delivery_slot.delivered) as qualified,
			       count(*) filter (where delivery_slot.merging and not delivery_slot.delivered or delivery_slot.unstamped)
			         + (select count(*) from pull_request_heads delivery_open
			             where delivery_open.issue_key = unmet_target.key and delivery_open.state = 'open'
			               and not exists (select from workflow_task_pull_requests delivery_binding
			                 where lower(delivery_binding.repo) = lower(delivery_open.repo)
			                   and delivery_binding.number = delivery_open.number)
			               and not exists (select from workflow_task_slots delivery_reporter
			                 cross join lateral (select lower(coalesce(bound_report.result_pull_request->>'repository', bound_launch.placement->>'repository')) as repo,
			       coalesce((bound_report.result_pull_request->>'number')::int,
			                nullif((bound_launch.placement->>'pull_request')::int, 0)) as number
			  from (select bound_run.result_pull_request from workflow_run_reports bound_run
			         where bound_run.issue_key = delivery_reporter.issue_key
			           and bound_run.run_id = coalesce(delivery_reporter.attempt, delivery_reporter.result_attempt)
			           and bound_run.state in ('accepted', 'applied')
			         order by bound_run.seq desc limit 1) bound_report
			  left join lateral (select bound_placed.placement from workflow_run_launches bound_placed
			         where bound_placed.issue_key = delivery_reporter.issue_key
			           and bound_placed.run_id = coalesce(delivery_reporter.attempt, delivery_reporter.result_attempt)
			         order by bound_placed.launch desc limit 1) bound_launch on true) delivery_reported
			                 where delivery_reporter.issue_key = unmet_target.key
			                   and delivery_reported.repo = lower(delivery_open.repo)
			                   and delivery_reported.number = delivery_open.number)) as owed,
			       (select delivery_close.payload #>> '{close,disposition}'
			          from events delivery_close
			         where unmet_target.status = 'done' and delivery_close.issue_key = unmet_target.key
			           and delivery_close.type = 'issue.closed'
			           and delivery_close.seq <= unmet_target.last_seq
			         order by delivery_close.seq desc limit 1) as close_disposition
			  from (
			    select delivery_planned.merges and not delivery_planned.cancelled as merging,
			           delivery_planned.merges is null and not delivery_planned.cancelled
			             and delivery_planned.task_id <> delivery_planned.task_key as unstamped,
			           delivery_planned.merges and not delivery_planned.cancelled and exists (
			             select from (
			               select lower(delivery_binding.repo) as repo, delivery_binding.number
			                 from workflow_task_pull_requests delivery_binding
			                where delivery_binding.issue_key = delivery_planned.issue_key
			                  and delivery_binding.task_key = delivery_planned.task_key
			               union all select lower(coalesce(bound_report.result_pull_request->>'repository', bound_launch.placement->>'repository')) as repo,
			       coalesce((bound_report.result_pull_request->>'number')::int,
			                nullif((bound_launch.placement->>'pull_request')::int, 0)) as number
			  from (select bound_run.result_pull_request from workflow_run_reports bound_run
			         where bound_run.issue_key = delivery_planned.issue_key
			           and bound_run.run_id = coalesce(delivery_planned.attempt, delivery_planned.result_attempt)
			           and bound_run.state in ('accepted', 'applied')
			         order by bound_run.seq desc limit 1) bound_report
			  left join lateral (select bound_placed.placement from workflow_run_launches bound_placed
			         where bound_placed.issue_key = delivery_planned.issue_key
			           and bound_placed.run_id = coalesce(delivery_planned.attempt, delivery_planned.result_attempt)
			         order by bound_placed.launch desc limit 1) bound_launch on true
			             ) delivery_bound
			             join pull_request_heads delivery_head
			               on lower(delivery_head.repo) = delivery_bound.repo and delivery_head.number = delivery_bound.number
			            where delivery_head.state = 'merged' and delivery_head.merge_commit_sha <> ''
			              and (select delivery_final.payload @> jsonb_build_object(
			                    'head', delivery_head.head_sha, 'merge', delivery_head.merge_commit_sha,
			                    'base', delivery_head.base_ref, 'protected', true)
			                from events delivery_final
			                where delivery_final.issue_key = unmet_target.key and delivery_final.type = 'pull_request.finalized'
			                  and lower(delivery_final.payload->>'repository') = lower(delivery_head.repo)
			                  and delivery_final.payload @> jsonb_build_object('number', delivery_head.number, 'state', 'merged')
			                order by delivery_final.seq desc limit 1)) as delivered
			      from workflow_task_slots delivery_planned
			     where delivery_planned.issue_key = unmet_target.key
			  ) delivery_slot
			  having issue_planned_blocker_delivery_enabled()
		) unmet_target_delivery on true
		where unmet_link.issue_key = i.key and unmet_link.kind = 'blocked_by')), i.created_by, i.created_at,
	       coalesce(spec.id, ''),
	       i.claimed_by, i.claimed_at,
	       case when i.closed_at is null then coalesce(open_asks.total, 0) else 0 end,
	       i.tasks_done, i.tasks_total, coalesce(progress.children_done, 0), coalesce(progress.children_total, 0),
	       comp.owner_key, comp.mode, comp.reason, comp.ids, comp.unknown,
	       i.repo, coalesce(repo.owned, repo_default.default_repo), coalesce(repo.too_deep, false),
	       to_char(i.due_date, 'YYYY-MM-DD'),
	       i.closed_at,
	       (select hf.status_seq from issue_handover_facts hf where hf.issue_key = i.key) as status_seq, (select hf.legion_label_seq from issue_handover_facts hf where hf.issue_key = i.key) as legion_label_seq, (select hf.legion_label_by from issue_handover_facts hf where hf.issue_key = i.key) as legion_label_by,
	       page.last_event_id
	from page join issues i on i.key = page.key
	left join (
		select l.issue_key, array_agg(l.target_key order by l.target_key) as keys
		from issue_links l
		where l.kind = 'blocked_by' and l.issue_key in (select key from subjects)
		group by l.issue_key
	) blockers on blockers.issue_key = i.key
	left join (
		select a.issue_key, a.id::text as id
		from artifacts a
		where a.is_primary and a.issue_key in (select key from subjects)
	) spec on spec.issue_key = i.key
	left join (
		select a.issue_key, count(*) as total
		from asks a
		where a.state = 'open' and a.issue_key in (select key from subjects)
		group by a.issue_key
	) open_asks on open_asks.issue_key = i.key
	left join lateral (
		select count(*) filter (where c.status = 'done') as children_done, count(*) as children_total
		from issues c where c.parent_key = i.key
	) progress on true
	left join advances on advances.issue_key = i.key collate "C"
	left join comp on comp.key = i.key
	left join repo on repo.key = i.key
	left join projects repo_default on repo_default.key = i.project_key
	left join priority_resolved on priority_resolved.key = i.key
	left join lateral (
			select e.created_at, e.actor
			from events e
			where $14::boolean and i.status in ('icebox', 'backlog')
			and e.issue_key = i.key and e.type = 'issue.updated'
				and e.payload->'changed' @> '"status"'::jsonb
				and e.payload->>'status' in ('icebox', 'backlog')
			order by e.seq desc
			limit 1
		) moved on true
	order by page.last_event_id, page.key
