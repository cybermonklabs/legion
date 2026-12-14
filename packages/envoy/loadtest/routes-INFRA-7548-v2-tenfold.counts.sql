-- routes-INFRA-7548-v2-tenfold.counts.sql: the count, by SQL, of the issues that each form of
-- routes-INFRA-7548-v2-tenfold.txt keeps (dispatch://INFRA-7548, c-v2-tenfold), which each page of
-- the form must answer as its total. The Job's v2-tenfold mode (job/issue-list-run.sh, v2_totals)
-- runs it with psql on the stack's database once the window is over, on the rows the window's
-- writes left, with the writes stopped, and compares each page's total with its form's row. Each
-- statement answers one row, form and total:
-- a form of the mix by its name, or a check of the readers, named check:<what>, whose total must
-- be 0. TestTheV2TenfoldCountsHoldOneStatementForEachForm holds the file to one statement for each
-- form of the mix, and TestTheV2TenfoldCountsCountWhatTheFormsKeep runs it on Production's corpus.
--
-- Each statement writes its form's own filter in SQL, as internal/dispatch/api defines the /api/v2
-- filters (issueFiltersV2, issueListFiltersV2 and the terms beside them), over the rows the issues
-- and their parent chains hold, with no text of the server's:
--   status, parent, label  the issue's own row; a label matches as strings.EqualFold does, which
--                          lower() is for the corpus's labels, all of them ASCII;
--   priority               the priority the issue resolves to: its own, else that of the nearest
--                          issue above it that has one, at most 32 links up (refs.IssueDepthCap);
--   advances               the issues whose own row, or that of an issue above them, states the
--                          priority: the newest advances tuple of the pair asserts it and the
--                          priority is live; with own=true, the issues that state it with no issue
--                          above them stating it;
--   open                   no closed_at;
--   moved                  no filter: moved=true adds moved_at and moved_by to the items;
--   pinned                 the issues the reader, person-0, pinned;
--   route_status=no_holder the open issues whose route reaches nobody by the listener's roster:
--                          a route to a session the listener lists live or unresponsive reaches
--                          it, and a route to a role reaches the session that holds it (of the
--                          sessions that list it, the one seen last, then the least id) where that
--                          session is live or unresponsive (api's routeRoster.reach); any other
--                          route, one that does not parse among them, reaches nobody. v2_totals
--                          reads the roster from the listener, which the window's load registered
--                          its sessions with, before the route_status forms' pages and after them,
--                          and fails on a roster that moved between the two reads;
--   the windows            updated_at and closed_at at or after the from and before the to;
--   ancestor               the issues below the anchor, at most 32 links down, the anchor not;
--   changed_after          a null total, which a count would read each change after the cursor
--                          to give, so its row is null;
--   key, ref               the issues named: the 100 keys, and the one issue a native key names.
-- A project's form keeps those of its issues alone; the chains it reads cross projects.
--
-- The reader of every form but the restricted reader's two may read every issue. The corpus has
-- no private project, and the people who read those forms, the personal tokens of person-0 to
-- person-6 and person-0 for the pins, are full members, who then see every project
-- (internal/dispatch/access): so no statement holds an access rule, and the two checks make a
-- database that gains a private project or a restricted member fail the run rather than miscount
-- it. The restricted reader, person-10 (issuelist.go, issueListRestrictedReader), is the one
-- restricted member the check leaves out: loadgen seed-issue-lists lists it on one small project
-- alone, and its forms are changed_after's, whose rows are null and count nothing.
--
-- The psql variables, which v2_totals sets from issue-list-corpus.json, each as the load client's
-- placeholder renders it (issuelist.go, issueListValues) before its URL escape: big_project
-- ({il_big_project}), parent_20 ({il_parent_20}), leaf ({il_leaf}), largest_subtree
-- ({il_largest_subtree}), largest_priority ({il_largest_priority}), updated_from, updated_to,
-- closed_from and closed_to (each moment in RFC 3339 to the second), pinned_by (pinned_by) and keys
-- (the 100 keys as one text[] literal); and from the listener's roster, reached_sessions (the ids
-- of the sessions it lists live or unresponsive) and held_roles (the roles whose holder is one of
-- them), each one text[] literal.

select 'check:private-projects' as form, count(*) as total from projects where visibility <> 'public';

select 'check:restricted-people' as form, count(*) as total from people
where member_kind <> 'full' and email <> 'person-10';

-- GET /api/v2/issues

select 'v2-plain' as form, count(*) as total from issues i;

select 'v2-status' as form, count(*) as total from issues i where i.status = 'in_progress';

select 'v2-parent' as form, count(*) as total from issues i where i.parent_key = :'parent_20';

select 'v2-label' as form, count(*) as total from issues i
where exists (select 1 from unnest(i.labels) as label where lower(label) = 'bug');

with recursive climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1
	from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32
)
select 'v2-priority' as form, count(*) as total from issues i
where i.key in (select start from climb where priority = 0);

with recursive stated as (
	select distinct on (t.from_id) t.from_id as key, t.asserted
	from priority_tuples t
	where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority' and t.to_id = :'largest_priority'
	order by t.from_id, t.seq desc
), seeds as (
	select s.key from stated s
	where s.asserted and exists (
		select 1 from priority_nodes n where n.kind = 'priority' and n.id = :'largest_priority' and n.state = 'live')
), below as (
	select s.key, 0 as depth from seeds s
	union all
	select c.key, b.depth + 1 from below b join issues c on c.parent_key = b.key where b.depth < 32
)
select 'v2-advances' as form, count(*) as total from issues i where i.key in (select key from below);

with recursive stated as (
	select distinct on (t.from_id) t.from_id as key, t.asserted
	from priority_tuples t
	where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority' and t.to_id = :'largest_priority'
	order by t.from_id, t.seq desc
), seeds as (
	select s.key from stated s
	where s.asserted and exists (
		select 1 from priority_nodes n where n.kind = 'priority' and n.id = :'largest_priority' and n.state = 'live')
), above as (
	select s.key as start, i.parent_key as key, 1 as depth
	from seeds s join issues i on i.key = s.key
	where i.parent_key is not null
	union all
	select a.start, p.parent_key, a.depth + 1
	from above a join issues p on p.key = a.key
	where p.parent_key is not null and a.depth < 32
)
select 'v2-advances-own' as form, count(*) as total from issues i
where i.key in (select key from seeds)
	and not exists (select 1 from above a where a.start = i.key and a.key in (select key from seeds));

select 'v2-open' as form, count(*) as total from issues i where i.closed_at is null;

select 'v2-moved' as form, count(*) as total from issues i;

select 'v2-pinned' as form, count(*) as total from issues i
where exists (select 1 from user_issue_state s where s.issue_key = i.key and s.login = :'pinned_by' and s.pinned);

select 'v2-route-status' as form, count(*) as total from issues i
where i.closed_at is null and i.route is not null
	and not (i.route like 'session:%' and substr(i.route, 9) = any(:'reached_sessions'::text[]))
	and not (i.route like 'role:%' and substr(i.route, 6) = any(:'held_roles'::text[]));

select 'v2-updated' as form, count(*) as total from issues i
where i.updated_at >= :'updated_from'::timestamptz and i.updated_at < :'updated_to'::timestamptz;

select 'v2-closed' as form, count(*) as total from issues i
where i.closed_at >= :'closed_from'::timestamptz and i.closed_at < :'closed_to'::timestamptz;

with recursive below as (
	select c.key, 1 as depth from issues c where c.parent_key = :'largest_subtree'
	union all
	select c.key, b.depth + 1 from below b join issues c on c.parent_key = b.key where b.depth < 32
)
select 'v2-ancestor' as form, count(*) as total from issues i
where i.key in (select key from below) and i.key <> :'largest_subtree';

select 'v2-changed-after' as form, null::bigint as total;

select 'v2-keys' as form, count(*) as total from issues i where i.key = any(:'keys'::text[]);

select 'v2-ref' as form, count(*) as total from issues i where i.key = :'leaf';

-- GET /api/v2/projects/{key}/issues on the largest project

select 'v2-project-plain' as form, count(*) as total from issues i where i.project_key = :'big_project';

select 'v2-project-status' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.status = 'in_progress';

select 'v2-project-parent' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.parent_key = :'parent_20';

select 'v2-project-label' as form, count(*) as total from issues i
where i.project_key = :'big_project' and exists (select 1 from unnest(i.labels) as label where lower(label) = 'bug');

with recursive climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i where i.project_key = :'big_project'
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1
	from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32
)
select 'v2-project-priority' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.key in (select start from climb where priority = 0);

with recursive stated as (
	select distinct on (t.from_id) t.from_id as key, t.asserted
	from priority_tuples t
	where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority' and t.to_id = :'largest_priority'
	order by t.from_id, t.seq desc
), seeds as (
	select s.key from stated s
	where s.asserted and exists (
		select 1 from priority_nodes n where n.kind = 'priority' and n.id = :'largest_priority' and n.state = 'live')
), below as (
	select s.key, 0 as depth from seeds s
	union all
	select c.key, b.depth + 1 from below b join issues c on c.parent_key = b.key where b.depth < 32
)
select 'v2-project-advances' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.key in (select key from below);

with recursive stated as (
	select distinct on (t.from_id) t.from_id as key, t.asserted
	from priority_tuples t
	where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority' and t.to_id = :'largest_priority'
	order by t.from_id, t.seq desc
), seeds as (
	select s.key from stated s
	where s.asserted and exists (
		select 1 from priority_nodes n where n.kind = 'priority' and n.id = :'largest_priority' and n.state = 'live')
), above as (
	select s.key as start, i.parent_key as key, 1 as depth
	from seeds s join issues i on i.key = s.key
	where i.parent_key is not null
	union all
	select a.start, p.parent_key, a.depth + 1
	from above a join issues p on p.key = a.key
	where p.parent_key is not null and a.depth < 32
)
select 'v2-project-advances-own' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.key in (select key from seeds)
	and not exists (select 1 from above a where a.start = i.key and a.key in (select key from seeds));

select 'v2-project-open' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.closed_at is null;

select 'v2-project-moved' as form, count(*) as total from issues i where i.project_key = :'big_project';

select 'v2-project-pinned' as form, count(*) as total from issues i
where i.project_key = :'big_project'
	and exists (select 1 from user_issue_state s where s.issue_key = i.key and s.login = :'pinned_by' and s.pinned);

select 'v2-project-route-status' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.closed_at is null and i.route is not null
	and not (i.route like 'session:%' and substr(i.route, 9) = any(:'reached_sessions'::text[]))
	and not (i.route like 'role:%' and substr(i.route, 6) = any(:'held_roles'::text[]));

select 'v2-project-updated' as form, count(*) as total from issues i
where i.project_key = :'big_project'
	and i.updated_at >= :'updated_from'::timestamptz and i.updated_at < :'updated_to'::timestamptz;

select 'v2-project-closed' as form, count(*) as total from issues i
where i.project_key = :'big_project'
	and i.closed_at >= :'closed_from'::timestamptz and i.closed_at < :'closed_to'::timestamptz;

with recursive below as (
	select c.key, 1 as depth from issues c where c.parent_key = :'largest_subtree'
	union all
	select c.key, b.depth + 1 from below b join issues c on c.parent_key = b.key where b.depth < 32
)
select 'v2-project-ancestor' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.key in (select key from below) and i.key <> :'largest_subtree';

select 'v2-project-changed-after' as form, null::bigint as total;

select 'v2-project-keys' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.key = any(:'keys'::text[]);

-- The changed_after forms as the restricted reader

select 'v2-restricted-changed-after' as form, null::bigint as total;

select 'v2-project-restricted-changed-after' as form, null::bigint as total;
