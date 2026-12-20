\set ON_ERROR_STOP on
set plan_cache_mode = force_custom_plan;
set statement_timeout = '60s';
set work_mem = '32MB';
prepare issue_list_form as with recursive v2_cut_roots as (
		select unnest(array(
			select c.key
			from issues p cross join lateral (select * from issues c where c.parent_key = p.key offset 0) c
			where not (/* project access: EveryProjectClause */ coalesce(not exists (select from public.projects every_project where not /* project access: ProjectClause */ coalesce((coalesce(($19::jsonb->>'all')::boolean, false) or ($19::jsonb->'sees') ? (every_project.key)), false)), false)) and (select coalesce(sum(p.next_number) filter (where not /* project access: ProjectClause */ coalesce((coalesce(($19::jsonb->>'all')::boolean, false) or ($19::jsonb->'sees') ? (p.key)), false)), 0)
			<= coalesce(sum(p.next_number) filter (where /* project access: ProjectClause */ coalesce((coalesce(($19::jsonb->>'all')::boolean, false) or ($19::jsonb->'sees') ? (p.key)), false)), 0) from projects p) and p.project_key = any(array(select p.key from projects p where not /* project access: ProjectClause */ coalesce((coalesce(($19::jsonb->>'all')::boolean, false) or ($19::jsonb->'sees') ? (p.key)), false)))
			  and c.project_key = any(array(select p.key from projects p where /* project access: ProjectClause */ coalesce((coalesce(($19::jsonb->>'all')::boolean, false) or ($19::jsonb->'sees') ? (p.key)), false)))
			union all
			select c.key
			from issues c
			join issues p on p.key = c.parent_key
			where not (/* project access: EveryProjectClause */ coalesce(not exists (select from public.projects every_project where not /* project access: ProjectClause */ coalesce((coalesce(($19::jsonb->>'all')::boolean, false) or ($19::jsonb->'sees') ? (every_project.key)), false)), false)) and not (select coalesce(sum(p.next_number) filter (where not /* project access: ProjectClause */ coalesce((coalesce(($19::jsonb->>'all')::boolean, false) or ($19::jsonb->'sees') ? (p.key)), false)), 0)
			<= coalesce(sum(p.next_number) filter (where /* project access: ProjectClause */ coalesce((coalesce(($19::jsonb->>'all')::boolean, false) or ($19::jsonb->'sees') ? (p.key)), false)), 0) from projects p) and c.project_key = any(array(select p.key from projects p where /* project access: ProjectClause */ coalesce((coalesce(($19::jsonb->>'all')::boolean, false) or ($19::jsonb->'sees') ? (p.key)), false)))
			  and p.project_key = any(array(select p.key from projects p where not /* project access: ProjectClause */ coalesce((coalesce(($19::jsonb->>'all')::boolean, false) or ($19::jsonb->'sees') ? (p.key)), false)))
		)) as key
	), advances_tainted as (
		select c.key, m.priority_id as priority, 0 as depth
		from v2_cut_roots c
		join priority_members m on m.issue_key = c.key
		join priority_nodes live on live.kind = 'priority' and live.id = m.priority_id
			and live.state = 'live'
		where m.priority_id = any(case when $12::boolean or $13::boolean then array(select p.id from priority_nodes p where p.kind = 'priority' and p.state = 'live') else $11::text[] end) and not m.own
		union all
		select c.key, t.priority, t.depth + 1
		from advances_tainted t cross join lateral (select * from issues c where c.parent_key = t.key offset 0) c
		where t.depth < 32 and c.project_key = any(array(select p.key from projects p where /* project access: ProjectClause */ coalesce((coalesce(($19::jsonb->>'all')::boolean, false) or ($19::jsonb->'sees') ? (p.key)), false)))
		  and not exists (
			select 1 from priority_members s
			where s.priority_id = t.priority and s.issue_key = c.key and s.own
		  )
	), advancing as (
		select m.issue_key as key, m.priority_id = any($11::text[]) as named
		from priority_members m
		join priority_nodes live on live.kind = 'priority' and live.id = m.priority_id
			and live.state = 'live'
		where /* project access: EveryProjectClause */ coalesce(not exists (select from public.projects every_project where not /* project access: ProjectClause */ coalesce((coalesce(($19::jsonb->>'all')::boolean, false) or ($19::jsonb->'sees') ? (every_project.key)), false)), false) and not $15::boolean and m.priority_id = any(case when $12::boolean or $13::boolean then array(select p.id from priority_nodes p where p.kind = 'priority' and p.state = 'live') else $11::text[] end)
		union all
		select m.issue_key, m.priority_id = any($11::text[])
		from priority_members m
		join priority_nodes live on live.kind = 'priority' and live.id = m.priority_id
			and live.state = 'live'
		where not (/* project access: EveryProjectClause */ coalesce(not exists (select from public.projects every_project where not /* project access: ProjectClause */ coalesce((coalesce(($19::jsonb->>'all')::boolean, false) or ($19::jsonb->'sees') ? (every_project.key)), false)), false)) and not $15::boolean and m.priority_id = any(case when $12::boolean or $13::boolean then array(select p.id from priority_nodes p where p.kind = 'priority' and p.state = 'live') else $11::text[] end)
		  and not exists (select 1 from advances_tainted t where t.key = m.issue_key and t.priority = m.priority_id)
	), advances_originating as (
		select m.issue_key as key, m.priority_id = any($11::text[]) as named
		from priority_members m
		join priority_nodes live on live.kind = 'priority' and live.id = m.priority_id
			and live.state = 'live'
		where /* project access: EveryProjectClause */ coalesce(not exists (select from public.projects every_project where not /* project access: ProjectClause */ coalesce((coalesce(($19::jsonb->>'all')::boolean, false) or ($19::jsonb->'sees') ? (every_project.key)), false)), false) and $15::boolean and m.own and m.priority_id = any(case when $13::boolean then array(select p.id from priority_nodes p where p.kind = 'priority' and p.state = 'live') else $11::text[] end) and not m.inherited
		union all
		select m.issue_key, m.priority_id = any($11::text[])
		from priority_members m
		join priority_nodes live on live.kind = 'priority' and live.id = m.priority_id
			and live.state = 'live'
		where not (/* project access: EveryProjectClause */ coalesce(not exists (select from public.projects every_project where not /* project access: ProjectClause */ coalesce((coalesce(($19::jsonb->>'all')::boolean, false) or ($19::jsonb->'sees') ? (every_project.key)), false)), false)) and $15::boolean and m.own and m.priority_id = any(case when $13::boolean then array(select p.id from priority_nodes p where p.kind = 'priority' and p.state = 'live') else $11::text[] end)
		  and (not m.inherited
		       or exists (select 1 from v2_cut_roots c where c.key = m.issue_key)
		       or exists (
			select 1 from issues p join advances_tainted t on t.key = p.parent_key
			where p.key = m.issue_key and t.priority = m.priority_id
		  ))
	), priority_tainted as (
		select c.key, 0 as depth
		from v2_cut_roots c
		join issue_resolved r on r.issue_key = c.key
		where r.priority_source is not null and (cardinality($7::smallint[]) > 0 or $8::boolean) and r.priority is not null and (r.priority = any($7::smallint[]) or $8::boolean)
		union all
		select c.key, t.depth + 1
		from priority_tainted t cross join lateral (select * from issues c where c.parent_key = t.key offset 0) c
		where c.priority is null and t.depth < 32 and c.project_key = any(array(select p.key from projects p where /* project access: ProjectClause */ coalesce((coalesce(($19::jsonb->>'all')::boolean, false) or ($19::jsonb->'sees') ? (p.key)), false)))
	), priority_keys as (
		select r.issue_key as key
		from issue_resolved r
		where /* project access: EveryProjectClause */ coalesce(not exists (select from public.projects every_project where not /* project access: ProjectClause */ coalesce((coalesce(($19::jsonb->>'all')::boolean, false) or ($19::jsonb->'sees') ? (every_project.key)), false)), false) and (r.priority = any($7::smallint[]) or ($8::boolean and r.priority is null))
		union all
		select r.issue_key
		from issue_resolved r
		left join priority_tainted t on t.key = r.issue_key
		where not (/* project access: EveryProjectClause */ coalesce(not exists (select from public.projects every_project where not /* project access: ProjectClause */ coalesce((coalesce(($19::jsonb->>'all')::boolean, false) or ($19::jsonb->'sees') ? (every_project.key)), false)), false)) and (cardinality($7::smallint[]) > 0 or $8::boolean)
		  and case
			when r.priority_source is null then (r.priority = any($7::smallint[]) or ($8::boolean and r.priority is null))
			when t.key is null then r.priority = any($7::smallint[])
			else $8::boolean
		  end
	)
	select i.key, count(*) over ()
	from issues i
	where (cardinality($1::text[]) = 0 or i.project_key = any($1::text[]))
		  and (cardinality($2::text[]) = 0 or i.status = any($2::text[]))
		  and ($3 = '' or i.parent_key = (select named_parent.key from issues named_parent where named_parent.key = $3 and /* project access: ProjectClause */ coalesce((coalesce(($19::jsonb->>'all')::boolean, false) or ($19::jsonb->'sees') ? (named_parent.project_key)), false)))
		  and ($4::timestamptz is null or i.updated_at >= $4)
		  and ($5::text[] = '{}' or (cardinality(i.labels) > 0 and translate(i.labels::text, $16::text, $17::text)::text[] @> $5))
		  and (not $6::boolean or i.closed_at is null)
		  and ((cardinality($7::smallint[]) = 0 and not $8::boolean) or i.key in (select key from priority_keys))
		  and ($9::timestamptz is null or i.closed_at >= $9)
		  and ($10::timestamptz is null or i.closed_at < $10)
		  and ((cardinality($11::text[]) = 0 and not $12::boolean and not $13::boolean)
		       or (not $15::boolean and (((cardinality($11::text[]) > 0 or $13::boolean) and i.key in (select key from advancing where named or $13::boolean))
		           or ($12::boolean
		               and not exists (select 1 from priority_members m where m.issue_key = i.key and /* project access: EveryProjectClause */ coalesce(not exists (select from public.projects every_project where not /* project access: ProjectClause */ coalesce((coalesce(($19::jsonb->>'all')::boolean, false) or ($19::jsonb->'sees') ? (every_project.key)), false)), false) and not $15::boolean and m.priority_id = any(case when $12::boolean or $13::boolean then array(select p.id from priority_nodes p where p.kind = 'priority' and p.state = 'live') else $11::text[] end))
		               and not exists (select 1 from priority_members m where m.issue_key = i.key and not (/* project access: EveryProjectClause */ coalesce(not exists (select from public.projects every_project where not /* project access: ProjectClause */ coalesce((coalesce(($19::jsonb->>'all')::boolean, false) or ($19::jsonb->'sees') ? (every_project.key)), false)), false)) and not $15::boolean and m.priority_id = any(case when $12::boolean or $13::boolean then array(select p.id from priority_nodes p where p.kind = 'priority' and p.state = 'live') else $11::text[] end)
		                     and not exists (select 1 from advances_tainted t where t.key = m.issue_key and t.priority = m.priority_id)))))
		       or ($15::boolean and i.key in (select key from advances_originating where named or $13::boolean)))
		  and ($18::timestamptz is null or i.updated_at < $18)
		  and /* project access: ProjectClause */ coalesce((coalesce(($19::jsonb->>'all')::boolean, false) or ($19::jsonb->'sees') ? (i.project_key)), false)
		  and ($14::boolean or true)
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
	limit $20 offset $21;
\echo ===WARMUP
explain (analyze, buffers, format json) execute issue_list_form('{}', '{}', '', NULL, '{}', 'f', '{}', 'f', NULL, NULL, '{}', 't', 'f', 'f', 'f', '', '', NULL, '{"all": false, "open": true, "sees": ["LGA", "LGB", "LGC", "LGD", "P01", "P02", "P03", "P04", "P05", "P07", "P08", "P09", "P10", "P11", "P12", "P13", "P14", "P15", "P16", "P17", "P18", "P19", "P20", "P21", "P22", "P23", "P24", "P25"], "lists": [], "person": "person-0", "private": true, "session": null}', '250', '57750');
\echo ===RUN 1
explain (analyze, buffers, format json) execute issue_list_form('{}', '{}', '', NULL, '{}', 'f', '{}', 'f', NULL, NULL, '{}', 't', 'f', 'f', 'f', '', '', NULL, '{"all": false, "open": true, "sees": ["LGA", "LGB", "LGC", "LGD", "P01", "P02", "P03", "P04", "P05", "P07", "P08", "P09", "P10", "P11", "P12", "P13", "P14", "P15", "P16", "P17", "P18", "P19", "P20", "P21", "P22", "P23", "P24", "P25"], "lists": [], "person": "person-0", "private": true, "session": null}', '250', '57750');
\echo ===RUN 2
explain (analyze, buffers, format json) execute issue_list_form('{}', '{}', '', NULL, '{}', 'f', '{}', 'f', NULL, NULL, '{}', 't', 'f', 'f', 'f', '', '', NULL, '{"all": false, "open": true, "sees": ["LGA", "LGB", "LGC", "LGD", "P01", "P02", "P03", "P04", "P05", "P07", "P08", "P09", "P10", "P11", "P12", "P13", "P14", "P15", "P16", "P17", "P18", "P19", "P20", "P21", "P22", "P23", "P24", "P25"], "lists": [], "person": "person-0", "private": true, "session": null}', '250', '57750');
\echo ===RUN 3
explain (analyze, buffers, format json) execute issue_list_form('{}', '{}', '', NULL, '{}', 'f', '{}', 'f', NULL, NULL, '{}', 't', 'f', 'f', 'f', '', '', NULL, '{"all": false, "open": true, "sees": ["LGA", "LGB", "LGC", "LGD", "P01", "P02", "P03", "P04", "P05", "P07", "P08", "P09", "P10", "P11", "P12", "P13", "P14", "P15", "P16", "P17", "P18", "P19", "P20", "P21", "P22", "P23", "P24", "P25"], "lists": [], "person": "person-0", "private": true, "session": null}', '250', '57750');
\echo ===ROWS
execute issue_list_form('{}', '{}', '', NULL, '{}', 'f', '{}', 'f', NULL, NULL, '{}', 't', 'f', 'f', 'f', '', '', NULL, '{"all": false, "open": true, "sees": ["LGA", "LGB", "LGC", "LGD", "P01", "P02", "P03", "P04", "P05", "P07", "P08", "P09", "P10", "P11", "P12", "P13", "P14", "P15", "P16", "P17", "P18", "P19", "P20", "P21", "P22", "P23", "P24", "P25"], "lists": [], "person": "person-0", "private": true, "session": null}', '250', '57750');
\echo ===END
