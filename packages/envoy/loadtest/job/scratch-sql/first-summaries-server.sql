\set ON_ERROR_STOP on
set plan_cache_mode = force_custom_plan;
set statement_timeout = '60s';
set work_mem = '32MB';
prepare issue_list_form as with recursive candidates as materialized (
		select i.key, i.project_key, i.parent_key, i.status, i.priority, i.rank, i.labels, i.repo, i.route, i.updated_at, i.created_at, i.closed_at
		from unnest($20::text[]) as req(key)
		join issues i on i.key = req.key
	), base_matched as materialized (
		select i.*
		from candidates i
		where (cardinality($1::text[]) = 0 or i.project_key = any($1::text[]))
		  and /* project access: ProjectClause */ coalesce((coalesce(($19::jsonb->>'all')::boolean, false) or ($19::jsonb->'sees') ? (i.project_key)), false)
		  and (cardinality($2::text[]) = 0 or i.status = any($2::text[]))
		  and ($3 = '' or i.parent_key = (select named_parent.key from issues named_parent where named_parent.key = $3 and /* project access: ProjectClause */ coalesce((coalesce(($19::jsonb->>'all')::boolean, false) or ($19::jsonb->'sees') ? (named_parent.project_key)), false)))
		  and ($4::timestamptz is null or i.updated_at >= $4)
		  and ($18::timestamptz is null or i.updated_at < $18)
		  and ($5::text[] = '{}' or (cardinality(i.labels) > 0 and translate(i.labels::text, $16::text, $17::text)::text[] @> $5))
		  and (not $6::boolean or i.closed_at is null)
		  and ($9::timestamptz is null or i.closed_at >= $9)
		  and ($10::timestamptz is null or i.closed_at < $10)
	), filter_chain as (
		select i.key as start, i.key, i.parent_key, i.project_key, i.priority, i.repo,
		       true as in_project, true as repo_open, true as priority_open, 0 as depth, /* project access: ProjectClause */ coalesce((coalesce(($19::jsonb->>'all')::boolean, false) or ($19::jsonb->'sees') ? (i.project_key)), false) as seen_open
		from base_matched i where (cardinality($7::smallint[]) > 0 or $8::boolean or cardinality($11::text[]) > 0 or $12::boolean or $13::boolean)
		union all
		select c.start, p.key, p.parent_key, c.project_key, p.priority, p.repo,
		       c.in_project and p.project_key = c.project_key,
		       c.repo_open and c.repo is null and p.project_key = c.project_key,
		       c.priority_open and c.priority is null,
		       c.depth + 1,
		       c.seen_open and /* project access: ProjectClause */ coalesce((coalesce(($19::jsonb->>'all')::boolean, false) or ($19::jsonb->'sees') ? (p.project_key)), false)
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
		where c.priority_open and c.seen_open and (cardinality($7::smallint[]) > 0 or $8::boolean)
	), filter_priority as (
		select c.start as key, max(c.priority) as priority
		from filter_priority_chain c
		where c.priority is not null
		group by c.start
	), filter_advances_chain as not materialized (
		select c.start collate "C" as start, c.key as issue_key, c.depth
		from filter_chain c
		where c.seen_open and (cardinality($11::text[]) > 0 or $12::boolean or $13::boolean)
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
	), filtered as materialized (
		select i.key, i.status, i.rank, i.created_at, i.route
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
		select i.key from filtered i
		order by case i.status
		when 'triage' then 1
		when 'icebox' then 2
		when 'backlog' then 3
		when 'todo' then 4
		when 'in_progress' then 5
		when 'testing' then 6
		when 'needs_review' then 7
		when 'retro' then 8
		when 'done' then 9
		end, i.rank asc, i.created_at asc, i.key asc
		limit $21 offset $22
	), subjects as (
		select key from page
	), subjects_chain as (
		select i.key as start, i.key, i.parent_key, i.project_key, i.priority, i.repo,
		       true as in_project, true as repo_open, true as priority_open, 0 as depth, /* project access: ProjectClause */ coalesce((coalesce(($19::jsonb->>'all')::boolean, false) or ($19::jsonb->'sees') ? (i.project_key)), false) as seen_open
		from subjects s join issues i on i.key = s.key
		union all
		select c.start, p.key, p.parent_key, c.project_key, p.priority, p.repo,
		       c.in_project and p.project_key = c.project_key,
		       c.repo_open and c.repo is null and p.project_key = c.project_key,
		       c.priority_open and c.priority is null,
		       c.depth + 1,
		       c.seen_open and /* project access: ProjectClause */ coalesce((coalesce(($19::jsonb->>'all')::boolean, false) or ($19::jsonb->'sees') ? (p.project_key)), false)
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
		where c.seen_open
	), advances as materialized (
		select c.start as issue_key,
		       coalesce(array_agg(distinct cu.to_id collate "C" order by cu.to_id collate "C")
		                filter (where cu.asserted and live.id is not null and c.depth = 0), '{}') as ids,
		       coalesce(max(cu.seq) filter (where c.depth = 0), 0) as revision,
		       coalesce(array_agg(distinct cu.to_id collate "C" order by cu.to_id collate "C")
		                filter (where cu.asserted and live.id is not null and c.depth > 0), '{}') as inherited
		from advances_chain c
		left join lateral (
			select distinct on (t.from_id, t.to_id) t.from_id, t.to_id, t.seq, t.asserted
		from priority_tuples t
		where t.from_kind = 'issue' and t.kind = 'advances'
			and t.to_kind = 'priority'
			and t.from_id = c.issue_key
		order by t.from_id, t.to_id, t.seq desc
		) cu on true
		left join priority_nodes live on live.kind = 'priority' and live.id = cu.to_id
			and live.state = 'live'
		group by c.start
	), comp_chain as (
		select c.start, c.project_key, c.key, c.parent_key, c.depth
		from subjects_chain c
		where c.in_project
	), comp_owner as (
		select distinct on (c.start collate "C") c.start as key, c.key as owner_key, ic.mode, ic.reason
		from comp_chain c
		cross join lateral (
			select ic.mode, ic.reason from issue_components ic where ic.issue_key = c.key limit 1
		) ic
		order by c.start collate "C", c.depth
	), comp as materialized (
		select o.key, o.owner_key, o.mode, o.reason, cm.ids, cm.unknown
		from comp_owner o
		cross join lateral (
			select coalesce(array_agg(m.component_id order by m.component_id) filter (where x.id is not null), '{}'::text[]) as ids,
		       coalesce(array_agg(m.component_id order by m.component_id) filter (where m.component_id is not null and x.id is null), '{}'::text[]) as unknown
			from issue_component_members m
			left join components x on x.project_key = m.project_key and x.id = m.component_id
			where m.issue_key = o.owner_key
		) cm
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
		where c.priority_open and c.seen_open
	), priority_resolved as (
		select c.start as key, max(c.priority) as priority,
		       max(c.key) filter (where c.depth > 0) as source
		from priority_resolved_chain c
		where c.priority is not null
		group by c.start
	), parent_seen as (
		select c.start as key, c.key as parent_key
		from subjects_chain c
		where c.depth = 1 and c.seen_open
	)
	select (select count(*) from filtered) as total,
	       i.key, i.title, i.status, i.priority, i.rank, i.labels, parent_seen.parent_key,
	       coalesce(blockers.keys, '{}'),
	       coalesce(advances.ids, '{}'), coalesce(advances.revision, 0), coalesce(advances.inherited, '{}'),
	       moved.created_at, moved.actor,
	       priority_resolved.priority, priority_resolved.source,
	       i.assignee, i.route, i.updated_at, i.last_seq, coalesce((select revision from delivery_rank_issue_revisions where issue_key = i.key), 0), i.created_by, i.created_at,
	       coalesce(spec.id, ''),
	       i.claimed_by, i.claimed_at,
	       case when i.closed_at is null then coalesce(open_asks.total, 0) else 0 end,
	       i.tasks_done, i.tasks_total, coalesce(progress.children_done, 0), coalesce(progress.children_total, 0),
	       comp.owner_key, comp.mode, comp.reason, comp.ids, comp.unknown,
	       i.repo, coalesce(repo.owned, repo_default.default_repo), coalesce(repo.too_deep, false),
	       to_char(i.due_date, 'YYYY-MM-DD'),
	       i.closed_at,
	       (select l.last_event_id from issue_last_event l where l.key = i.key) as last_event_id
	from page join issues i on i.key = page.key
	left join lateral (
		select array_agg(l.target_key order by l.target_key) as keys
		from issue_links l
		cross join lateral (
			select blocker.project_key from issues blocker where blocker.key = l.target_key limit 1
		) b
		where l.issue_key = i.key and l.kind = 'blocked_by' and /* project access: ProjectClause */ coalesce((coalesce(($19::jsonb->>'all')::boolean, false) or ($19::jsonb->'sees') ? (b.project_key)), false)
	) blockers on true
	left join lateral (
		select a.id::text as id
		from artifacts a
		where a.issue_key = i.key and a.is_primary
	) spec on true
	left join lateral (
		select count(*) as total
		from asks a
		where a.issue_key = i.key and a.state = 'open'
	) open_asks on true
	left join lateral (
		select count(*) filter (where c.status = 'done') as children_done, count(*) as children_total
		from issues c where c.parent_key = i.key and /* project access: ProjectClause */ coalesce((coalesce(($19::jsonb->>'all')::boolean, false) or ($19::jsonb->'sees') ? (c.project_key)), false)
	) progress on true
	left join advances on advances.issue_key = i.key collate "C"
	left join comp on comp.key = i.key
	left join repo on repo.key = i.key
	left join projects repo_default on repo_default.key = i.project_key
	left join priority_resolved on priority_resolved.key = i.key
	left join parent_seen on parent_seen.key = i.key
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
	order by case i.status
		when 'triage' then 1
		when 'icebox' then 2
		when 'backlog' then 3
		when 'todo' then 4
		when 'in_progress' then 5
		when 'testing' then 6
		when 'needs_review' then 7
		when 'retro' then 8
		when 'done' then 9
		end, i.rank asc, i.created_at asc, i.key asc;
\echo ===WARMUP
explain (analyze, buffers, format json) execute issue_list_form('{}', '{}', '', NULL, '{}', 'f', '{}', 'f', NULL, NULL, '{}', 'f', 'f', 'f', 'f', '', '', NULL, '{"all": false, "open": false, "sees": ["P01"], "lists": [], "person": "person-11", "private": true, "session": null}', '{P01-119,P01-180,P01-226,P01-288,P01-616,P01-661,P01-735,P01-796,P01-908,P01-936,P01-976,P01-1020,P01-1051,P01-1200,P01-1231,P01-1275,P01-1304,P01-1321,P01-1558,P01-1576,P01-1606,P01-1675,P01-1692,P01-1705,P01-1717,P01-1740,P01-2279,P01-2325,P01-2338,P01-2416,P01-2446,P01-2623,P01-2790,P01-2864,P01-2938,P01-2968,P01-3234,P01-3253,P01-3389,P01-3433,P01-3580,P01-3881,P01-3972,P01-4484,P01-4632,P01-4897,P01-4909,P01-5083,P01-5173,P01-5248,P01-5352,P01-5627,P01-5652,P01-5682,P01-5998,P01-6041,P01-6147,P01-6191,P01-6207,P01-6312,P01-6422,P01-6462,P01-6867,P01-6881,P01-6971,P01-7046,P01-7060,P01-7090,P01-7211,P01-7286,P01-7316,P01-7385,P01-7456,P01-7526,P01-7593,P01-7691,P01-7719,P01-7802,P01-7841,P01-7864,P01-7896,P01-7977,P01-8036,P01-8065,P01-8096,P01-8246,P01-8260,P01-8350,P01-8397,P01-8545,P01-8725,P01-8873,P01-8891,P01-8918,P01-8949,P01-8979,P01-8995,P01-9025,P01-9056,P01-9190,P01-9322,P01-9384,P01-9487,P01-9686,P01-9729,P01-9776,P01-9790,P01-9818,P01-9872,P01-9913,P01-9954,P01-9969,P01-9984,P01-9995,P01-10018,P01-10049,P01-10105,P01-10196,P01-10308,P01-10840,P01-10869,P01-11004,P01-11029,P01-11108,P01-11168,P01-11393,P01-11633,P01-11663,P01-11917,P01-11945,P01-11958,P01-12038,P01-12158,P01-12202,P01-12383,P01-12457,P01-12667,P01-12771,P01-13012,P01-13097,P01-13171,P01-13195,P01-13245,P01-13253,P01-13298,P01-13461,P01-13477,P01-13491,P01-13974,P01-14076,P01-14205,P01-14257,P01-14301,P01-14361,P01-14408,P01-14435,P01-14451,P01-14615,P01-14662,P01-14705,P01-14736,P01-14753,P01-14810,P01-14887,P01-14916,P01-14961,P01-14977,P01-15007,P01-15185,P01-15330,P01-15472,P01-15576,P01-15829,P01-15981,P01-15995,P01-16011,P01-16309,P01-16466,P01-16549,P01-17059,P01-17180,P01-17283,P01-17300,P01-17403,P01-17601,P01-17654,P01-17705,P01-17718,P01-17735,P01-17749,P01-17795,P01-18079,P01-18237,P01-18378,P01-18618,P01-18722,P01-18752,P01-18812,P01-18872,P01-18919,P01-18963,P01-18993,P01-19098,P01-19239,P01-19368,P01-19441,P01-19532,P01-19598,P01-20365,P01-20419,P01-20567,P01-20597,P01-20717,P01-20972,P01-21032,P01-21048,P01-21063,P01-21256,P01-21303,P01-21467,P01-21485,P01-21541,P01-21587,P01-21648,P01-21992,P01-22126,P01-22143,P01-22307,P01-22337,P01-22367,P01-22411,P01-22501,P01-23147,P01-23311,P01-23552,P01-23669,P01-23686,P01-23699,P01-24015,P01-24044,P01-24151,P01-24278,P01-24390,P01-24498,P01-24562,P01-24586,P01-24617,P01-24686,P01-24750,P01-25508}', '250', '0');
\echo ===RUN 1
explain (analyze, buffers, format json) execute issue_list_form('{}', '{}', '', NULL, '{}', 'f', '{}', 'f', NULL, NULL, '{}', 'f', 'f', 'f', 'f', '', '', NULL, '{"all": false, "open": false, "sees": ["P01"], "lists": [], "person": "person-11", "private": true, "session": null}', '{P01-119,P01-180,P01-226,P01-288,P01-616,P01-661,P01-735,P01-796,P01-908,P01-936,P01-976,P01-1020,P01-1051,P01-1200,P01-1231,P01-1275,P01-1304,P01-1321,P01-1558,P01-1576,P01-1606,P01-1675,P01-1692,P01-1705,P01-1717,P01-1740,P01-2279,P01-2325,P01-2338,P01-2416,P01-2446,P01-2623,P01-2790,P01-2864,P01-2938,P01-2968,P01-3234,P01-3253,P01-3389,P01-3433,P01-3580,P01-3881,P01-3972,P01-4484,P01-4632,P01-4897,P01-4909,P01-5083,P01-5173,P01-5248,P01-5352,P01-5627,P01-5652,P01-5682,P01-5998,P01-6041,P01-6147,P01-6191,P01-6207,P01-6312,P01-6422,P01-6462,P01-6867,P01-6881,P01-6971,P01-7046,P01-7060,P01-7090,P01-7211,P01-7286,P01-7316,P01-7385,P01-7456,P01-7526,P01-7593,P01-7691,P01-7719,P01-7802,P01-7841,P01-7864,P01-7896,P01-7977,P01-8036,P01-8065,P01-8096,P01-8246,P01-8260,P01-8350,P01-8397,P01-8545,P01-8725,P01-8873,P01-8891,P01-8918,P01-8949,P01-8979,P01-8995,P01-9025,P01-9056,P01-9190,P01-9322,P01-9384,P01-9487,P01-9686,P01-9729,P01-9776,P01-9790,P01-9818,P01-9872,P01-9913,P01-9954,P01-9969,P01-9984,P01-9995,P01-10018,P01-10049,P01-10105,P01-10196,P01-10308,P01-10840,P01-10869,P01-11004,P01-11029,P01-11108,P01-11168,P01-11393,P01-11633,P01-11663,P01-11917,P01-11945,P01-11958,P01-12038,P01-12158,P01-12202,P01-12383,P01-12457,P01-12667,P01-12771,P01-13012,P01-13097,P01-13171,P01-13195,P01-13245,P01-13253,P01-13298,P01-13461,P01-13477,P01-13491,P01-13974,P01-14076,P01-14205,P01-14257,P01-14301,P01-14361,P01-14408,P01-14435,P01-14451,P01-14615,P01-14662,P01-14705,P01-14736,P01-14753,P01-14810,P01-14887,P01-14916,P01-14961,P01-14977,P01-15007,P01-15185,P01-15330,P01-15472,P01-15576,P01-15829,P01-15981,P01-15995,P01-16011,P01-16309,P01-16466,P01-16549,P01-17059,P01-17180,P01-17283,P01-17300,P01-17403,P01-17601,P01-17654,P01-17705,P01-17718,P01-17735,P01-17749,P01-17795,P01-18079,P01-18237,P01-18378,P01-18618,P01-18722,P01-18752,P01-18812,P01-18872,P01-18919,P01-18963,P01-18993,P01-19098,P01-19239,P01-19368,P01-19441,P01-19532,P01-19598,P01-20365,P01-20419,P01-20567,P01-20597,P01-20717,P01-20972,P01-21032,P01-21048,P01-21063,P01-21256,P01-21303,P01-21467,P01-21485,P01-21541,P01-21587,P01-21648,P01-21992,P01-22126,P01-22143,P01-22307,P01-22337,P01-22367,P01-22411,P01-22501,P01-23147,P01-23311,P01-23552,P01-23669,P01-23686,P01-23699,P01-24015,P01-24044,P01-24151,P01-24278,P01-24390,P01-24498,P01-24562,P01-24586,P01-24617,P01-24686,P01-24750,P01-25508}', '250', '0');
\echo ===RUN 2
explain (analyze, buffers, format json) execute issue_list_form('{}', '{}', '', NULL, '{}', 'f', '{}', 'f', NULL, NULL, '{}', 'f', 'f', 'f', 'f', '', '', NULL, '{"all": false, "open": false, "sees": ["P01"], "lists": [], "person": "person-11", "private": true, "session": null}', '{P01-119,P01-180,P01-226,P01-288,P01-616,P01-661,P01-735,P01-796,P01-908,P01-936,P01-976,P01-1020,P01-1051,P01-1200,P01-1231,P01-1275,P01-1304,P01-1321,P01-1558,P01-1576,P01-1606,P01-1675,P01-1692,P01-1705,P01-1717,P01-1740,P01-2279,P01-2325,P01-2338,P01-2416,P01-2446,P01-2623,P01-2790,P01-2864,P01-2938,P01-2968,P01-3234,P01-3253,P01-3389,P01-3433,P01-3580,P01-3881,P01-3972,P01-4484,P01-4632,P01-4897,P01-4909,P01-5083,P01-5173,P01-5248,P01-5352,P01-5627,P01-5652,P01-5682,P01-5998,P01-6041,P01-6147,P01-6191,P01-6207,P01-6312,P01-6422,P01-6462,P01-6867,P01-6881,P01-6971,P01-7046,P01-7060,P01-7090,P01-7211,P01-7286,P01-7316,P01-7385,P01-7456,P01-7526,P01-7593,P01-7691,P01-7719,P01-7802,P01-7841,P01-7864,P01-7896,P01-7977,P01-8036,P01-8065,P01-8096,P01-8246,P01-8260,P01-8350,P01-8397,P01-8545,P01-8725,P01-8873,P01-8891,P01-8918,P01-8949,P01-8979,P01-8995,P01-9025,P01-9056,P01-9190,P01-9322,P01-9384,P01-9487,P01-9686,P01-9729,P01-9776,P01-9790,P01-9818,P01-9872,P01-9913,P01-9954,P01-9969,P01-9984,P01-9995,P01-10018,P01-10049,P01-10105,P01-10196,P01-10308,P01-10840,P01-10869,P01-11004,P01-11029,P01-11108,P01-11168,P01-11393,P01-11633,P01-11663,P01-11917,P01-11945,P01-11958,P01-12038,P01-12158,P01-12202,P01-12383,P01-12457,P01-12667,P01-12771,P01-13012,P01-13097,P01-13171,P01-13195,P01-13245,P01-13253,P01-13298,P01-13461,P01-13477,P01-13491,P01-13974,P01-14076,P01-14205,P01-14257,P01-14301,P01-14361,P01-14408,P01-14435,P01-14451,P01-14615,P01-14662,P01-14705,P01-14736,P01-14753,P01-14810,P01-14887,P01-14916,P01-14961,P01-14977,P01-15007,P01-15185,P01-15330,P01-15472,P01-15576,P01-15829,P01-15981,P01-15995,P01-16011,P01-16309,P01-16466,P01-16549,P01-17059,P01-17180,P01-17283,P01-17300,P01-17403,P01-17601,P01-17654,P01-17705,P01-17718,P01-17735,P01-17749,P01-17795,P01-18079,P01-18237,P01-18378,P01-18618,P01-18722,P01-18752,P01-18812,P01-18872,P01-18919,P01-18963,P01-18993,P01-19098,P01-19239,P01-19368,P01-19441,P01-19532,P01-19598,P01-20365,P01-20419,P01-20567,P01-20597,P01-20717,P01-20972,P01-21032,P01-21048,P01-21063,P01-21256,P01-21303,P01-21467,P01-21485,P01-21541,P01-21587,P01-21648,P01-21992,P01-22126,P01-22143,P01-22307,P01-22337,P01-22367,P01-22411,P01-22501,P01-23147,P01-23311,P01-23552,P01-23669,P01-23686,P01-23699,P01-24015,P01-24044,P01-24151,P01-24278,P01-24390,P01-24498,P01-24562,P01-24586,P01-24617,P01-24686,P01-24750,P01-25508}', '250', '0');
\echo ===RUN 3
explain (analyze, buffers, format json) execute issue_list_form('{}', '{}', '', NULL, '{}', 'f', '{}', 'f', NULL, NULL, '{}', 'f', 'f', 'f', 'f', '', '', NULL, '{"all": false, "open": false, "sees": ["P01"], "lists": [], "person": "person-11", "private": true, "session": null}', '{P01-119,P01-180,P01-226,P01-288,P01-616,P01-661,P01-735,P01-796,P01-908,P01-936,P01-976,P01-1020,P01-1051,P01-1200,P01-1231,P01-1275,P01-1304,P01-1321,P01-1558,P01-1576,P01-1606,P01-1675,P01-1692,P01-1705,P01-1717,P01-1740,P01-2279,P01-2325,P01-2338,P01-2416,P01-2446,P01-2623,P01-2790,P01-2864,P01-2938,P01-2968,P01-3234,P01-3253,P01-3389,P01-3433,P01-3580,P01-3881,P01-3972,P01-4484,P01-4632,P01-4897,P01-4909,P01-5083,P01-5173,P01-5248,P01-5352,P01-5627,P01-5652,P01-5682,P01-5998,P01-6041,P01-6147,P01-6191,P01-6207,P01-6312,P01-6422,P01-6462,P01-6867,P01-6881,P01-6971,P01-7046,P01-7060,P01-7090,P01-7211,P01-7286,P01-7316,P01-7385,P01-7456,P01-7526,P01-7593,P01-7691,P01-7719,P01-7802,P01-7841,P01-7864,P01-7896,P01-7977,P01-8036,P01-8065,P01-8096,P01-8246,P01-8260,P01-8350,P01-8397,P01-8545,P01-8725,P01-8873,P01-8891,P01-8918,P01-8949,P01-8979,P01-8995,P01-9025,P01-9056,P01-9190,P01-9322,P01-9384,P01-9487,P01-9686,P01-9729,P01-9776,P01-9790,P01-9818,P01-9872,P01-9913,P01-9954,P01-9969,P01-9984,P01-9995,P01-10018,P01-10049,P01-10105,P01-10196,P01-10308,P01-10840,P01-10869,P01-11004,P01-11029,P01-11108,P01-11168,P01-11393,P01-11633,P01-11663,P01-11917,P01-11945,P01-11958,P01-12038,P01-12158,P01-12202,P01-12383,P01-12457,P01-12667,P01-12771,P01-13012,P01-13097,P01-13171,P01-13195,P01-13245,P01-13253,P01-13298,P01-13461,P01-13477,P01-13491,P01-13974,P01-14076,P01-14205,P01-14257,P01-14301,P01-14361,P01-14408,P01-14435,P01-14451,P01-14615,P01-14662,P01-14705,P01-14736,P01-14753,P01-14810,P01-14887,P01-14916,P01-14961,P01-14977,P01-15007,P01-15185,P01-15330,P01-15472,P01-15576,P01-15829,P01-15981,P01-15995,P01-16011,P01-16309,P01-16466,P01-16549,P01-17059,P01-17180,P01-17283,P01-17300,P01-17403,P01-17601,P01-17654,P01-17705,P01-17718,P01-17735,P01-17749,P01-17795,P01-18079,P01-18237,P01-18378,P01-18618,P01-18722,P01-18752,P01-18812,P01-18872,P01-18919,P01-18963,P01-18993,P01-19098,P01-19239,P01-19368,P01-19441,P01-19532,P01-19598,P01-20365,P01-20419,P01-20567,P01-20597,P01-20717,P01-20972,P01-21032,P01-21048,P01-21063,P01-21256,P01-21303,P01-21467,P01-21485,P01-21541,P01-21587,P01-21648,P01-21992,P01-22126,P01-22143,P01-22307,P01-22337,P01-22367,P01-22411,P01-22501,P01-23147,P01-23311,P01-23552,P01-23669,P01-23686,P01-23699,P01-24015,P01-24044,P01-24151,P01-24278,P01-24390,P01-24498,P01-24562,P01-24586,P01-24617,P01-24686,P01-24750,P01-25508}', '250', '0');
\echo ===ROWS
execute issue_list_form('{}', '{}', '', NULL, '{}', 'f', '{}', 'f', NULL, NULL, '{}', 'f', 'f', 'f', 'f', '', '', NULL, '{"all": false, "open": false, "sees": ["P01"], "lists": [], "person": "person-11", "private": true, "session": null}', '{P01-119,P01-180,P01-226,P01-288,P01-616,P01-661,P01-735,P01-796,P01-908,P01-936,P01-976,P01-1020,P01-1051,P01-1200,P01-1231,P01-1275,P01-1304,P01-1321,P01-1558,P01-1576,P01-1606,P01-1675,P01-1692,P01-1705,P01-1717,P01-1740,P01-2279,P01-2325,P01-2338,P01-2416,P01-2446,P01-2623,P01-2790,P01-2864,P01-2938,P01-2968,P01-3234,P01-3253,P01-3389,P01-3433,P01-3580,P01-3881,P01-3972,P01-4484,P01-4632,P01-4897,P01-4909,P01-5083,P01-5173,P01-5248,P01-5352,P01-5627,P01-5652,P01-5682,P01-5998,P01-6041,P01-6147,P01-6191,P01-6207,P01-6312,P01-6422,P01-6462,P01-6867,P01-6881,P01-6971,P01-7046,P01-7060,P01-7090,P01-7211,P01-7286,P01-7316,P01-7385,P01-7456,P01-7526,P01-7593,P01-7691,P01-7719,P01-7802,P01-7841,P01-7864,P01-7896,P01-7977,P01-8036,P01-8065,P01-8096,P01-8246,P01-8260,P01-8350,P01-8397,P01-8545,P01-8725,P01-8873,P01-8891,P01-8918,P01-8949,P01-8979,P01-8995,P01-9025,P01-9056,P01-9190,P01-9322,P01-9384,P01-9487,P01-9686,P01-9729,P01-9776,P01-9790,P01-9818,P01-9872,P01-9913,P01-9954,P01-9969,P01-9984,P01-9995,P01-10018,P01-10049,P01-10105,P01-10196,P01-10308,P01-10840,P01-10869,P01-11004,P01-11029,P01-11108,P01-11168,P01-11393,P01-11633,P01-11663,P01-11917,P01-11945,P01-11958,P01-12038,P01-12158,P01-12202,P01-12383,P01-12457,P01-12667,P01-12771,P01-13012,P01-13097,P01-13171,P01-13195,P01-13245,P01-13253,P01-13298,P01-13461,P01-13477,P01-13491,P01-13974,P01-14076,P01-14205,P01-14257,P01-14301,P01-14361,P01-14408,P01-14435,P01-14451,P01-14615,P01-14662,P01-14705,P01-14736,P01-14753,P01-14810,P01-14887,P01-14916,P01-14961,P01-14977,P01-15007,P01-15185,P01-15330,P01-15472,P01-15576,P01-15829,P01-15981,P01-15995,P01-16011,P01-16309,P01-16466,P01-16549,P01-17059,P01-17180,P01-17283,P01-17300,P01-17403,P01-17601,P01-17654,P01-17705,P01-17718,P01-17735,P01-17749,P01-17795,P01-18079,P01-18237,P01-18378,P01-18618,P01-18722,P01-18752,P01-18812,P01-18872,P01-18919,P01-18963,P01-18993,P01-19098,P01-19239,P01-19368,P01-19441,P01-19532,P01-19598,P01-20365,P01-20419,P01-20567,P01-20597,P01-20717,P01-20972,P01-21032,P01-21048,P01-21063,P01-21256,P01-21303,P01-21467,P01-21485,P01-21541,P01-21587,P01-21648,P01-21992,P01-22126,P01-22143,P01-22307,P01-22337,P01-22367,P01-22411,P01-22501,P01-23147,P01-23311,P01-23552,P01-23669,P01-23686,P01-23699,P01-24015,P01-24044,P01-24151,P01-24278,P01-24390,P01-24498,P01-24562,P01-24586,P01-24617,P01-24686,P01-24750,P01-25508}', '250', '0');
\echo ===END
