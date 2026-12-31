with kept (forms, total, hidden) as (
	select array['v1-page-50', 'v1-page-250', 'v1-moved-page', 'v1-rank-page', 'v1-all', 'v1-moved', 'v1-rank'], count(*), count(*) filter (where project_key = :'private_project') from issues
	union all
	select array['v1-updated-page', 'v1-updated'], count(*), count(*) filter (where project_key = :'private_project') from issues where updated_at >= '2026-05-15T00:00:00Z'
	union all
	select array['v1-project-page-50', 'v1-project-page-250', 'v1-project-last-page-50', 'v1-project-last-page-250', 'v1-project', 'v1-slow-readers'],
		count(*), count(*) filter (where project_key = :'private_project') from issues where project_key = :'big_project'
	union all
	select array['v1-project-done-page-50', 'v1-project-done-page-250'], count(*), count(*) filter (where project_key = :'private_project') from issues where project_key = :'big_project' and status = 'done'
	union all
	select array['v1-project-todo-page-50', 'v1-project-todo-page-250', 'v1-project-todo'], count(*), count(*) filter (where project_key = :'private_project') from issues where project_key = :'big_project' and status = 'todo'
	union all
	select array['v1-smallest-project'], count(*), count(*) filter (where project_key = :'private_project') from issues where project_key = :'smallest_project'
	union all
	select array['v1-done'], count(*), count(*) filter (where project_key = :'private_project') from issues where status = 'done'
	union all
	select array['v1-rank-todo-page'], count(*), count(*) filter (where project_key = :'private_project') from issues where status = 'todo'
	union all
	select array['v1-label-page', 'v1-rank-label-page', 'v1-label'], count(*), count(*) filter (where project_key = :'private_project') from issues i
	where exists (select 1 from unnest(i.labels) as label where lower(label) = 'api')
	union all
	select array['v1-parent-page', 'v1-rank-parent-page', 'v1-parent'], count(*), count(*) filter (where project_key = :'private_project') from issues where parent_key = :'parent'
	union all
	select array['v1-closed-since-page', 'v1-closed-since'], count(*), count(*) filter (where project_key = :'private_project') from issues where closed_at >= '2026-05-15T00:00:00Z'
	union all
	select array['v1-closed-before-page', 'v1-closed-before'], count(*), count(*) filter (where project_key = :'private_project') from issues where closed_at < '2026-11-29T00:00:00Z'
	union all
	select array['v1-open-page', 'v1-open'], count(*), count(*) filter (where project_key = :'private_project') from issues where closed_at is null
	union all
	select array['v1-pinned-page', 'v1-pinned'], count(*), count(*) filter (where project_key = :'private_project') from issues i
	where exists (select 1 from user_issue_state s where s.issue_key = i.key and s.login = :'pinned_by' and s.pinned)
	union all
	select array['v1-route-unknown-page', 'v1-route-unknown'], 0, 0
	union all
	select array['v1-route-no-holder-page', 'v1-route-no-holder'], count(*), count(*) filter (where project_key = :'private_project') from issues i
	where i.closed_at is null and i.route is not null
		and not (i.route like 'session:%' and substr(i.route, 9) = any(:'reached_sessions'::text[]))
		and not (i.route like 'role:%' and substr(i.route, 6) = any(:'held_roles'::text[]))
)
select form, case when form = any(:'token_forms'::text[]) then total - hidden else total end as total from kept cross join unnest(forms) as form;

with recursive climb as (
	select i.key as start, i.project_key, i.parent_key, i.priority, 0 as depth from issues i
	union all
	select c.start, c.project_key, p.parent_key, p.priority, c.depth + 1
	from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32
), resolved as (
	select priority, count(*) as total, count(*) filter (where project_key = :'private_project') as hidden from climb where priority is not null group by priority
), kept (forms, total, hidden) as (
	select array['v1-priority-page', 'v1-rank-priority-page', 'v1-priority', 'v1-rank-priority'],
		coalesce(sum(total) filter (where priority = 3), 0), coalesce(sum(hidden) filter (where priority = 3), 0) from resolved
	union all
	select array['v1-priority-none-page', 'v1-priority-none'], (select count(*) from issues) - coalesce(sum(total), 0),
		(select count(*) from issues where project_key = :'private_project') - coalesce(sum(hidden), 0) from resolved
	union all
	select array['check:most-issues-resolve-priority-3'], count(*), 0 from resolved
	where total > (select coalesce(max(total), 0) from resolved where priority = 3)
)
select form, (case when form = any(:'token_forms'::text[]) then total - hidden else total end)::bigint as total from kept cross join unnest(forms) as form;

with recursive stated as (
	select distinct on (t.from_id, t.to_id) t.from_id as key, t.to_id as priority, t.asserted
	from priority_tuples t where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority'
	order by t.from_id, t.to_id, t.seq desc
), seeds as (
	select s.key, s.priority from stated s
	where s.asserted and exists (select 1 from priority_nodes n where n.kind = 'priority' and n.id = s.priority and n.state = 'live')
), below as (
	select key, priority, 0 as depth from seeds
	union all
	select c.key, b.priority, b.depth + 1 from below b join issues c on c.parent_key = b.key where b.depth < 32
), members as (
	select distinct b.key, b.priority, i.project_key from below b join issues i on i.key = b.key
), above as (
	select s.key, s.priority, i.parent_key as above, 1 as depth from seeds s join issues i on i.key = s.key
	where i.parent_key is not null
	union all
	select a.key, a.priority, p.parent_key, a.depth + 1 from above a join issues p on p.key = a.above
	where p.parent_key is not null and a.depth < 32
), lists as (
	select p.place, count(m.key) as total, count(*) filter (where project_key = :'private_project') as hidden
	from unnest(:'priorities'::text[]) with ordinality as p (id, place) left join members m on m.priority = p.id
	group by p.place
), kept (forms, total, hidden) as (
	select array['v1-one-priority-' || place], total, hidden from lists
	union all
	select array['v1-advances-page'], total, hidden from lists where place = 1
	union all
	select array['v1-advances-any-page', 'v1-advances-any'], count(distinct key), count(distinct key) filter (where project_key = :'private_project') from members
	union all
	select array['v1-advances-none-page', 'v1-advances-none'], (select count(*) from issues) - count(distinct key),
		(select count(*) from issues where project_key = :'private_project') - count(distinct key) filter (where project_key = :'private_project') from members
	union all
	select array['v1-advances-own-page', 'v1-advances-own'], count(distinct s.key), count(distinct s.key) filter (where i.project_key = :'private_project')
	from seeds s join issues i on i.key = s.key
	where not exists (select 1 from above a join seeds u on u.key = a.above and u.priority = a.priority where a.key = s.key and a.priority = s.priority)
	union all
	select array['check:most-issues-advance-the-first-priority'], count(*), 0 from lists
	where total > (select total from lists where place = 1)
)
select form, case when form = any(:'token_forms'::text[]) then total - hidden else total end as total from kept cross join unnest(forms) as form;

select 'check:most-issues-carry-the-label-api' as form, count(*) as total from (
	select count(*) as total from issues, unnest(labels) as label group by lower(label)
) carried where total > (select count(*) from issues i where exists (select 1 from unnest(i.labels) as label where lower(label) = 'api'));

select 'check:the-parent-has-the-most-children' as form, count(*) as total from (
	select count(*) as total from issues where parent_key is not null group by parent_key
) parents where total > (select count(*) from issues where parent_key = :'parent');

select 'check:no-project-with-an-issue-is-smaller' as form, count(*) as total from (
	select count(*) as total from issues group by project_key
) projects where total < (select count(*) from issues where project_key = :'smallest_project');

select 'check:no-project-is-larger' as form, count(*) as total from (
	select count(*) as total from issues group by project_key
) projects where total > (select count(*) from issues where project_key = :'big_project');

select 'check:the-moments-keep-every-update-and-close' as form, count(*) as total from issues
where updated_at < '2026-05-15T00:00:00Z' or closed_at < '2026-05-15T00:00:00Z' or closed_at >= '2026-11-29T00:00:00Z';
