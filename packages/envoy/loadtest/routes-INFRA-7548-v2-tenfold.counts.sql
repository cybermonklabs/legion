-- Each concrete value path enumerated by issue-list-forms -concrete-values has one count.
-- Value paths share scheduled forms and do not add requests to the load.
-- The post-window totals pass compares every page and the first page past each value's end
-- with that value's SQL count, as its own reader. Reader checks return zero.
--
-- Each statement writes its form's own filter in SQL, as internal/dispatch/api defines the /api/v2
-- filters (issueFiltersV2, issueListFiltersV2 and the terms beside them), over the rows the issues
-- and their parent chains hold, with no text of the server's:
--   status, parent, label  the issue's own row; a label matches as strings.EqualFold does, which
--                          lower() is for the corpus's labels, all of them ASCII; parent= names
--                          an issue the reader may read, else it keeps none;
--   priority               the priority the issue resolves to: its own, else that of the nearest
--                          issue above it that has one, at most 32 links up (refs.IssueDepthCap);
--                          priority=none keeps the issues that resolve to none, and several levels
--                          together keep the union, so priority=0, 1, 2, 3 and none keep every
--                          issue the reader may read;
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
--   ancestor               the issues below the anchor, at most 32 links down, the anchor not; an
--                          anchor the reader may not read keeps none;
--   changed_after          a null total, which a count would read each change after the cursor
--                          to give, so its row is null;
--   key, ref               the issues named: the 100 keys, and the one issue a native key names;
--   q                      the issues whose title or key holds "cursor" in any case: the seed's
--                          titles and keys are ASCII, which lower() folds as the server's ICU
--                          lower does;
--   roots                  the issues with no parent, or with a parent the reader may not read;
--   open_asks              the open issues with an open ask;
--   unread                 the issues whose last_seq is above the reader's read mark (0 with none).
--                          The seed marks the same issues for each of its readers, so a token's
--                          person reads as person-0 does;
--   claim=takeable         the issues with no claim, or claimed by a session the roster does not
--                          hold to it: one it lists live, or unresponsive and last seen within the
--                          claim grace, blocks it, and a person's claim always does;
--   claim=unclaimed        the issues with no claim.
-- A project's form keeps those of its issues alone; the chains it reads cross projects.
--
-- Each form counts as its own reader (issuelist.go, v2Reader), whose projects a statement names as
-- readable, a statement of the reader who sees every project naming none:
--   every form but the two below's, the token lines: the reader who sees every project but the
--     private one. A personal token that lists no project, as every token the harness mints,
--     sees the public projects alone (access.VisibleProjectsSQL), and its person, one of person-0
--     to person-6, is a full member and on no list of a private project
--     (check:token-readers-see-all-but-the-private-project), so it reads every public project:
--     readable is the public projects;
--   the listed- forms, person-7 in the identity header, and the pinned forms, person-0 in the
--     identity header: the reader who sees every project. person-7 stands on the private
--     project's list, and person-0 owns every project, the private one included
--     (check:every-project-readers-see-every-project);
--   the restricted- forms, person-10 in the identity header: a restricted member
--     (check:restricted-reader-reads-one-project), who sees a project only by its owner or its
--     access list (store.PersonSeesProjectSQL): readable is that one project, {il_restricted_project},
--     which its project route reads;
--   the walk- forms, person-11 in the identity header: the walk reader, a restricted member listed
--     on the largest project alone (check:walk-reader-reads-the-largest-project-alone): readable is
--     that project, {il_big_project}, which its project route reads too.
-- A reader's view of a chain ends at the first issue it may not read (the cut chain): priority=
-- climbs, advances= walks down from the issues that state the priority, own=true looks above the
-- issue that states it, and ancestor= walks down from its anchor, each through readable issues
-- alone, so an issue under an issue the reader may not read takes neither priority nor advances
-- from above it, and nothing below a hidden issue is its anchor's.
-- check:private-projects admits one private project, the one the seed made private
-- (writePrivateProject), whose key the corpus names (private_project).
--
-- The psql variables, which v2_totals sets from issue-list-corpus.json, each as the load client's
-- placeholder renders it (issuelist.go, issueListValues) before its URL escape: big_project
-- ({il_big_project}), parent_20 ({il_parent_20}), leaf ({il_leaf}), largest_subtree
-- ({il_largest_subtree}), largest_priority ({il_largest_priority}), updated_from, updated_to,
-- closed_from and closed_to (each moment in RFC 3339 to the second), pinned_by (pinned_by),
-- private_project (private_project) and keys (the 100 keys as one text[] literal); and from the
-- listener's roster, reached_sessions (the ids of the sessions it lists live or unresponsive),
-- held_roles (the roles whose holder is one of them) and blocking_sessions (those of the sessions
-- whose claims cannot be taken: live, or unresponsive and last seen within
-- contracts.IssueClaimUnresponsiveGrace of the read), each one text[] literal.

select 'check:private-projects' as form, count(*) filter (where (p.visibility <> 'public') <> (p.key = :'private_project'))
	+ 1 - least(count(*) filter (where p.key = :'private_project'), 1) as total
from projects p;

select 'check:token-readers-see-all-but-the-private-project' as form, count(*) as total
from generate_series(0, 6) n
where not exists (select 1 from people f where f.email = 'person-' || n and f.member_kind = 'full')
	or exists (
		select 1 from project_access a join projects p on p.key = a.project_key
		where p.visibility <> 'public' and a.principal_kind = 'person' and a.principal = 'person-' || n);

select 'check:every-project-readers-see-every-project' as form, count(*) as total
from (values ('person-0'), ('person-7')) r (login) cross join projects p
where p.owner is distinct from r.login
	and not exists (
		select 1 from project_access a
		where a.project_key = p.key and a.principal_kind = 'person' and a.principal = r.login)
	and not (p.visibility = 'public' and exists (select 1 from people f where f.email = r.login and f.member_kind = 'full'));

select 'check:restricted-reader-reads-one-project' as form,
	case when exists (select 1 from people f where f.email = 'person-10' and f.member_kind = 'restricted')
		and (select count(*) from projects p
			where p.owner = 'person-10' or exists (
				select 1 from project_access a
				where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-10')) = 1
	then 0 else 1 end as total;

select 'check:walk-reader-reads-the-largest-project-alone' as form,
	case when exists (select 1 from people f where f.email = 'person-11' and f.member_kind = 'restricted')
		and (select array_agg(p.key) from projects p
			where p.owner = 'person-11' or exists (
				select 1 from project_access a
				where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-11')) = array[:'big_project']::text[]
	then 0 else 1 end as total;

-- GET /api/v2/issues as the reader who sees every project but the private one

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-plain' as form, count(*) as total from issues i where i.project_key in (select r.key from readable r);

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-status' as form, count(*) as total from issues i
where i.project_key in (select r.key from readable r) and i.status = 'in_progress';

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-parent' as form, count(*) as total from issues i
where i.project_key in (select r.key from readable r) and i.parent_key = :'parent_20'
	and exists (select 1 from issues a where a.key = :'parent_20' and a.project_key in (select r.key from readable r));

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-label' as form, count(*) as total from issues i
where i.project_key in (select r.key from readable r)
	and exists (select 1 from unnest(i.labels) as label where lower(label) = 'bug');

with recursive readable as (
	select p.key from projects p where p.visibility = 'public'
), climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i where i.project_key in (select r.key from readable r)
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1
	from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32 and p.project_key in (select r.key from readable r)
)
select 'v2-priority' as form, count(*) as total from issues i
where i.key in (select start from climb where priority = 0);

with recursive readable as (
	select p.key from projects p where p.visibility = 'public'
), climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i where i.project_key in (select r.key from readable r)
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1
	from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32 and p.project_key in (select r.key from readable r)
)
select 'v2-priority-all' as form, count(*) as total from issues i
where i.project_key in (select r.key from readable r)
	and not exists (select 1 from climb w where w.start = i.key and w.priority is not null and w.priority not in (0, 1, 2, 3));

with recursive readable as (
	select p.key from projects p where p.visibility = 'public'
), climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i where i.project_key in (select r.key from readable r)
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1
	from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32 and p.project_key in (select r.key from readable r)
)
select 'v2-priority-levels' as form, count(*) as total from issues i
where i.key in (select start from climb where priority in (0, 1, 2, 3));

with recursive readable as (
	select p.key from projects p where p.visibility = 'public'
), climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i where i.project_key in (select r.key from readable r)
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1
	from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32 and p.project_key in (select r.key from readable r)
)
select 'v2-priority-3' as form, count(*) as total from issues i
where i.key in (select start from climb where priority = 3);

with recursive readable as (
	select p.key from projects p where p.visibility = 'public'
), stated as (
	select distinct on (t.from_id) t.from_id as key, t.asserted
	from priority_tuples t
	where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority' and t.to_id = :'largest_priority'
	order by t.from_id, t.seq desc
), seeds as (
	select s.key from stated s join issues i on i.key = s.key
	where s.asserted and i.project_key in (select r.key from readable r) and exists (
		select 1 from priority_nodes n where n.kind = 'priority' and n.id = :'largest_priority' and n.state = 'live')
), below as (
	select s.key, 0 as depth from seeds s
	union all
	select c.key, b.depth + 1 from below b join issues c on c.parent_key = b.key
	where b.depth < 32 and c.project_key in (select r.key from readable r)
)
select 'v2-advances' as form, count(*) as total from issues i where i.key in (select key from below);

with recursive readable as (
	select p.key from projects p where p.visibility = 'public'
), stated as (
	select distinct on (t.from_id) t.from_id as key, t.asserted
	from priority_tuples t
	where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority' and t.to_id = :'largest_priority'
	order by t.from_id, t.seq desc
), seeds as (
	select s.key from stated s join issues i on i.key = s.key
	where s.asserted and i.project_key in (select r.key from readable r) and exists (
		select 1 from priority_nodes n where n.kind = 'priority' and n.id = :'largest_priority' and n.state = 'live')
), above as (
	select s.key as start, p.key, 1 as depth
	from seeds s join issues i on i.key = s.key join issues p on p.key = i.parent_key
	where p.project_key in (select r.key from readable r)
	union all
	select a.start, p.key, a.depth + 1
	from above a join issues c on c.key = a.key join issues p on p.key = c.parent_key
	where a.depth < 32 and p.project_key in (select r.key from readable r)
)
select 'v2-advances-own' as form, count(*) as total from issues i
where i.key in (select key from seeds)
	and not exists (select 1 from above a where a.start = i.key and a.key in (select key from seeds));

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-open' as form, count(*) as total from issues i
where i.project_key in (select r.key from readable r) and i.closed_at is null;

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-moved' as form, count(*) as total from issues i where i.project_key in (select r.key from readable r);

select 'v2-pinned' as form, count(*) as total from issues i
where exists (select 1 from user_issue_state s where s.issue_key = i.key and s.login = :'pinned_by' and s.pinned);

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-route-status' as form, count(*) as total from issues i
where i.project_key in (select r.key from readable r) and i.closed_at is null and i.route is not null
	and not (i.route like 'session:%' and substr(i.route, 9) = any(:'reached_sessions'::text[]))
	and not (i.route like 'role:%' and substr(i.route, 6) = any(:'held_roles'::text[]));

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-updated' as form, count(*) as total from issues i
where i.project_key in (select r.key from readable r)
	and i.updated_at >= :'updated_from'::timestamptz and i.updated_at < :'updated_to'::timestamptz;

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-closed' as form, count(*) as total from issues i
where i.project_key in (select r.key from readable r)
	and i.closed_at >= :'closed_from'::timestamptz and i.closed_at < :'closed_to'::timestamptz;

with recursive readable as (
	select p.key from projects p where p.visibility = 'public'
), below as (
	select c.key, 1 as depth from issues c
	where c.parent_key = :'largest_subtree' and c.project_key in (select r.key from readable r)
		and exists (select 1 from issues a where a.key = :'largest_subtree' and a.project_key in (select r.key from readable r))
	union all
	select c.key, b.depth + 1 from below b join issues c on c.parent_key = b.key
	where b.depth < 32 and c.project_key in (select r.key from readable r)
)
select 'v2-ancestor' as form, count(*) as total from issues i
where i.key in (select key from below) and i.key <> :'largest_subtree';

select 'v2-changed-after' as form, null::bigint as total;

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-keys' as form, count(*) as total from issues i
where i.project_key in (select r.key from readable r) and i.key = any(:'keys'::text[]);

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-ref' as form, count(*) as total from issues i
where i.project_key in (select r.key from readable r) and i.key = :'leaf';

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-in-project' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.project_key in (select r.key from readable r);

-- GET /api/v2/projects/{key}/issues on the largest project, as that reader

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-project-plain' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.project_key in (select r.key from readable r);

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-project-status' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.project_key in (select r.key from readable r) and i.status = 'in_progress';

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-project-parent' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.project_key in (select r.key from readable r) and i.parent_key = :'parent_20'
	and exists (select 1 from issues a where a.key = :'parent_20' and a.project_key in (select r.key from readable r));

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-project-label' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.project_key in (select r.key from readable r)
	and exists (select 1 from unnest(i.labels) as label where lower(label) = 'bug');

with recursive readable as (
	select p.key from projects p where p.visibility = 'public'
), climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i
	where i.project_key = :'big_project' and i.project_key in (select r.key from readable r)
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1
	from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32 and p.project_key in (select r.key from readable r)
)
select 'v2-project-priority' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.key in (select start from climb where priority = 0);

with recursive readable as (
	select p.key from projects p where p.visibility = 'public'
), climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i
	where i.project_key = :'big_project' and i.project_key in (select r.key from readable r)
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1
	from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32 and p.project_key in (select r.key from readable r)
)
select 'v2-project-priority-all' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.project_key in (select r.key from readable r)
	and not exists (select 1 from climb w where w.start = i.key and w.priority is not null and w.priority not in (0, 1, 2, 3));

with recursive readable as (
	select p.key from projects p where p.visibility = 'public'
), climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i
	where i.project_key = :'big_project' and i.project_key in (select r.key from readable r)
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1
	from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32 and p.project_key in (select r.key from readable r)
)
select 'v2-project-priority-levels' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.key in (select start from climb where priority in (0, 1, 2, 3));

with recursive readable as (
	select p.key from projects p where p.visibility = 'public'
), climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i
	where i.project_key = :'big_project' and i.project_key in (select r.key from readable r)
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1
	from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32 and p.project_key in (select r.key from readable r)
)
select 'v2-project-priority-3' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.key in (select start from climb where priority = 3);

with recursive readable as (
	select p.key from projects p where p.visibility = 'public'
), stated as (
	select distinct on (t.from_id) t.from_id as key, t.asserted
	from priority_tuples t
	where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority' and t.to_id = :'largest_priority'
	order by t.from_id, t.seq desc
), seeds as (
	select s.key from stated s join issues i on i.key = s.key
	where s.asserted and i.project_key in (select r.key from readable r) and exists (
		select 1 from priority_nodes n where n.kind = 'priority' and n.id = :'largest_priority' and n.state = 'live')
), below as (
	select s.key, 0 as depth from seeds s
	union all
	select c.key, b.depth + 1 from below b join issues c on c.parent_key = b.key
	where b.depth < 32 and c.project_key in (select r.key from readable r)
)
select 'v2-project-advances' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.key in (select key from below);

with recursive readable as (
	select p.key from projects p where p.visibility = 'public'
), stated as (
	select distinct on (t.from_id) t.from_id as key, t.asserted
	from priority_tuples t
	where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority' and t.to_id = :'largest_priority'
	order by t.from_id, t.seq desc
), seeds as (
	select s.key from stated s join issues i on i.key = s.key
	where s.asserted and i.project_key in (select r.key from readable r) and exists (
		select 1 from priority_nodes n where n.kind = 'priority' and n.id = :'largest_priority' and n.state = 'live')
), above as (
	select s.key as start, p.key, 1 as depth
	from seeds s join issues i on i.key = s.key join issues p on p.key = i.parent_key
	where p.project_key in (select r.key from readable r)
	union all
	select a.start, p.key, a.depth + 1
	from above a join issues c on c.key = a.key join issues p on p.key = c.parent_key
	where a.depth < 32 and p.project_key in (select r.key from readable r)
)
select 'v2-project-advances-own' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.key in (select key from seeds)
	and not exists (select 1 from above a where a.start = i.key and a.key in (select key from seeds));

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-project-open' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.project_key in (select r.key from readable r) and i.closed_at is null;

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-project-moved' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.project_key in (select r.key from readable r);

select 'v2-project-pinned' as form, count(*) as total from issues i
where i.project_key = :'big_project'
	and exists (select 1 from user_issue_state s where s.issue_key = i.key and s.login = :'pinned_by' and s.pinned);

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-project-route-status' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.project_key in (select r.key from readable r) and i.closed_at is null and i.route is not null
	and not (i.route like 'session:%' and substr(i.route, 9) = any(:'reached_sessions'::text[]))
	and not (i.route like 'role:%' and substr(i.route, 6) = any(:'held_roles'::text[]));

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-project-updated' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.project_key in (select r.key from readable r)
	and i.updated_at >= :'updated_from'::timestamptz and i.updated_at < :'updated_to'::timestamptz;

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-project-closed' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.project_key in (select r.key from readable r)
	and i.closed_at >= :'closed_from'::timestamptz and i.closed_at < :'closed_to'::timestamptz;

with recursive readable as (
	select p.key from projects p where p.visibility = 'public'
), below as (
	select c.key, 1 as depth from issues c
	where c.parent_key = :'largest_subtree' and c.project_key in (select r.key from readable r)
		and exists (select 1 from issues a where a.key = :'largest_subtree' and a.project_key in (select r.key from readable r))
	union all
	select c.key, b.depth + 1 from below b join issues c on c.parent_key = b.key
	where b.depth < 32 and c.project_key in (select r.key from readable r)
)
select 'v2-project-ancestor' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.key in (select key from below) and i.key <> :'largest_subtree';

select 'v2-project-changed-after' as form, null::bigint as total;

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-project-keys' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.project_key in (select r.key from readable r) and i.key = any(:'keys'::text[]);

-- The changed_after, priority, every priority level, four-level, priority=3 and advances forms as person-7, who sees every project

with recursive climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1
	from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32
)
select 'v2-listed-priority' as form, count(*) as total from issues i
where i.key in (select start from climb where priority = 0);

with recursive climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1
	from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32
)
select 'v2-listed-priority-all' as form, count(*) as total from issues i
where not exists (select 1 from climb w where w.start = i.key and w.priority is not null and w.priority not in (0, 1, 2, 3));

with recursive climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1
	from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32
)
select 'v2-listed-priority-levels' as form, count(*) as total from issues i
where i.key in (select start from climb where priority in (0, 1, 2, 3));

with recursive climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1
	from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32
)
select 'v2-listed-priority-3' as form, count(*) as total from issues i
where i.key in (select start from climb where priority = 3);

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
select 'v2-listed-advances' as form, count(*) as total from issues i where i.key in (select key from below);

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
select 'v2-listed-advances-own' as form, count(*) as total from issues i
where i.key in (select key from seeds)
	and not exists (select 1 from above a where a.start = i.key and a.key in (select key from seeds));

select 'v2-listed-changed-after' as form, null::bigint as total;

with recursive climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i where i.project_key = :'big_project'
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1
	from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32
)
select 'v2-project-listed-priority' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.key in (select start from climb where priority = 0);

with recursive climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i where i.project_key = :'big_project'
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1
	from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32
)
select 'v2-project-listed-priority-all' as form, count(*) as total from issues i
where i.project_key = :'big_project'
	and not exists (select 1 from climb w where w.start = i.key and w.priority is not null and w.priority not in (0, 1, 2, 3));

with recursive climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i where i.project_key = :'big_project'
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1
	from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32
)
select 'v2-project-listed-priority-levels' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.key in (select start from climb where priority in (0, 1, 2, 3));

with recursive climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i where i.project_key = :'big_project'
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1
	from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32
)
select 'v2-project-listed-priority-3' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.key in (select start from climb where priority = 3);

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
select 'v2-project-listed-advances' as form, count(*) as total from issues i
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
select 'v2-project-listed-advances-own' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.key in (select key from seeds)
	and not exists (select 1 from above a where a.start = i.key and a.key in (select key from seeds));

select 'v2-project-listed-changed-after' as form, null::bigint as total;

-- The changed_after, priority, every priority level, four-level, priority=3 and advances forms as person-10, who sees one small project

with recursive readable as (
	select p.key from projects p
	where p.owner = 'person-10' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-10')
), climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i where i.project_key in (select r.key from readable r)
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1
	from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32 and p.project_key in (select r.key from readable r)
)
select 'v2-restricted-priority' as form, count(*) as total from issues i
where i.key in (select start from climb where priority = 0);

with recursive readable as (
	select p.key from projects p
	where p.owner = 'person-10' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-10')
), climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i where i.project_key in (select r.key from readable r)
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1
	from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32 and p.project_key in (select r.key from readable r)
)
select 'v2-restricted-priority-all' as form, count(*) as total from issues i
where i.project_key in (select r.key from readable r)
	and not exists (select 1 from climb w where w.start = i.key and w.priority is not null and w.priority not in (0, 1, 2, 3));

with recursive readable as (
	select p.key from projects p
	where p.owner = 'person-10' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-10')
), climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i where i.project_key in (select r.key from readable r)
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1
	from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32 and p.project_key in (select r.key from readable r)
)
select 'v2-restricted-priority-levels' as form, count(*) as total from issues i
where i.key in (select start from climb where priority in (0, 1, 2, 3));

with recursive readable as (
	select p.key from projects p
	where p.owner = 'person-10' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-10')
), climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i where i.project_key in (select r.key from readable r)
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1
	from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32 and p.project_key in (select r.key from readable r)
)
select 'v2-restricted-priority-3' as form, count(*) as total from issues i
where i.key in (select start from climb where priority = 3);

with recursive readable as (
	select p.key from projects p
	where p.owner = 'person-10' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-10')
), stated as (
	select distinct on (t.from_id) t.from_id as key, t.asserted
	from priority_tuples t
	where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority' and t.to_id = :'largest_priority'
	order by t.from_id, t.seq desc
), seeds as (
	select s.key from stated s join issues i on i.key = s.key
	where s.asserted and i.project_key in (select r.key from readable r) and exists (
		select 1 from priority_nodes n where n.kind = 'priority' and n.id = :'largest_priority' and n.state = 'live')
), below as (
	select s.key, 0 as depth from seeds s
	union all
	select c.key, b.depth + 1 from below b join issues c on c.parent_key = b.key
	where b.depth < 32 and c.project_key in (select r.key from readable r)
)
select 'v2-restricted-advances' as form, count(*) as total from issues i where i.key in (select key from below);

with recursive readable as (
	select p.key from projects p
	where p.owner = 'person-10' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-10')
), stated as (
	select distinct on (t.from_id) t.from_id as key, t.asserted
	from priority_tuples t
	where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority' and t.to_id = :'largest_priority'
	order by t.from_id, t.seq desc
), seeds as (
	select s.key from stated s join issues i on i.key = s.key
	where s.asserted and i.project_key in (select r.key from readable r) and exists (
		select 1 from priority_nodes n where n.kind = 'priority' and n.id = :'largest_priority' and n.state = 'live')
), above as (
	select s.key as start, p.key, 1 as depth
	from seeds s join issues i on i.key = s.key join issues p on p.key = i.parent_key
	where p.project_key in (select r.key from readable r)
	union all
	select a.start, p.key, a.depth + 1
	from above a join issues c on c.key = a.key join issues p on p.key = c.parent_key
	where a.depth < 32 and p.project_key in (select r.key from readable r)
)
select 'v2-restricted-advances-own' as form, count(*) as total from issues i
where i.key in (select key from seeds)
	and not exists (select 1 from above a where a.start = i.key and a.key in (select key from seeds));

select 'v2-restricted-changed-after' as form, null::bigint as total;

with recursive readable as (
	select p.key from projects p
	where p.owner = 'person-10' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-10')
), climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i
	where i.project_key = (select r.key from readable r)
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1
	from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32 and p.project_key in (select r.key from readable r)
)
select 'v2-project-restricted-priority' as form, count(*) as total from issues i
where i.project_key = (select r.key from readable r) and i.key in (select start from climb where priority = 0);

with recursive readable as (
	select p.key from projects p
	where p.owner = 'person-10' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-10')
), climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i
	where i.project_key = (select r.key from readable r)
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1
	from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32 and p.project_key in (select r.key from readable r)
)
select 'v2-project-restricted-priority-all' as form, count(*) as total from issues i
where i.project_key = (select r.key from readable r)
	and not exists (select 1 from climb w where w.start = i.key and w.priority is not null and w.priority not in (0, 1, 2, 3));

with recursive readable as (
	select p.key from projects p
	where p.owner = 'person-10' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-10')
), climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i
	where i.project_key = (select r.key from readable r)
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1
	from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32 and p.project_key in (select r.key from readable r)
)
select 'v2-project-restricted-priority-levels' as form, count(*) as total from issues i
where i.project_key = (select r.key from readable r) and i.key in (select start from climb where priority in (0, 1, 2, 3));

with recursive readable as (
	select p.key from projects p
	where p.owner = 'person-10' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-10')
), climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i
	where i.project_key = (select r.key from readable r)
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1
	from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32 and p.project_key in (select r.key from readable r)
)
select 'v2-project-restricted-priority-3' as form, count(*) as total from issues i
where i.project_key = (select r.key from readable r) and i.key in (select start from climb where priority = 3);

with recursive readable as (
	select p.key from projects p
	where p.owner = 'person-10' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-10')
), stated as (
	select distinct on (t.from_id) t.from_id as key, t.asserted
	from priority_tuples t
	where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority' and t.to_id = :'largest_priority'
	order by t.from_id, t.seq desc
), seeds as (
	select s.key from stated s join issues i on i.key = s.key
	where s.asserted and i.project_key in (select r.key from readable r) and exists (
		select 1 from priority_nodes n where n.kind = 'priority' and n.id = :'largest_priority' and n.state = 'live')
), below as (
	select s.key, 0 as depth from seeds s
	union all
	select c.key, b.depth + 1 from below b join issues c on c.parent_key = b.key
	where b.depth < 32 and c.project_key in (select r.key from readable r)
)
select 'v2-project-restricted-advances' as form, count(*) as total from issues i
where i.project_key = (select r.key from readable r) and i.key in (select key from below);

with recursive readable as (
	select p.key from projects p
	where p.owner = 'person-10' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-10')
), stated as (
	select distinct on (t.from_id) t.from_id as key, t.asserted
	from priority_tuples t
	where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority' and t.to_id = :'largest_priority'
	order by t.from_id, t.seq desc
), seeds as (
	select s.key from stated s join issues i on i.key = s.key
	where s.asserted and i.project_key in (select r.key from readable r) and exists (
		select 1 from priority_nodes n where n.kind = 'priority' and n.id = :'largest_priority' and n.state = 'live')
), above as (
	select s.key as start, p.key, 1 as depth
	from seeds s join issues i on i.key = s.key join issues p on p.key = i.parent_key
	where p.project_key in (select r.key from readable r)
	union all
	select a.start, p.key, a.depth + 1
	from above a join issues c on c.key = a.key join issues p on p.key = c.parent_key
	where a.depth < 32 and p.project_key in (select r.key from readable r)
)
select 'v2-project-restricted-advances-own' as form, count(*) as total from issues i
where i.project_key = (select r.key from readable r) and i.key in (select key from seeds)
	and not exists (select 1 from above a where a.start = i.key and a.key in (select key from seeds));

select 'v2-project-restricted-changed-after' as form, null::bigint as total;

-- The priority=none, four-level and priority=3 forms as person-11, the walk reader, who sees the largest project alone

with recursive readable as (
	select p.key from projects p
	where p.owner = 'person-11' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-11')
), climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i where i.project_key in (select r.key from readable r)
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1
	from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32 and p.project_key in (select r.key from readable r)
)
select 'v2-walk-priority-none' as form, count(*) as total from issues i
where i.project_key in (select r.key from readable r)
	and not exists (select 1 from climb w where w.start = i.key and w.priority is not null);

with recursive readable as (
	select p.key from projects p
	where p.owner = 'person-11' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-11')
), climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i where i.project_key in (select r.key from readable r)
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1
	from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32 and p.project_key in (select r.key from readable r)
)
select 'v2-walk-priority-levels' as form, count(*) as total from issues i
where i.key in (select start from climb where priority in (0, 1, 2, 3));

with recursive readable as (
	select p.key from projects p
	where p.owner = 'person-11' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-11')
), climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i where i.project_key in (select r.key from readable r)
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1
	from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32 and p.project_key in (select r.key from readable r)
)
select 'v2-walk-priority-3' as form, count(*) as total from issues i
where i.key in (select start from climb where priority = 3);

with recursive readable as (
	select p.key from projects p
	where p.owner = 'person-11' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-11')
), climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i
	where i.project_key = :'big_project' and i.project_key in (select r.key from readable r)
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1
	from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32 and p.project_key in (select r.key from readable r)
)
select 'v2-project-walk-priority-none' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.project_key in (select r.key from readable r)
	and not exists (select 1 from climb w where w.start = i.key and w.priority is not null);

with recursive readable as (
	select p.key from projects p
	where p.owner = 'person-11' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-11')
), climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i
	where i.project_key = :'big_project' and i.project_key in (select r.key from readable r)
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1
	from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32 and p.project_key in (select r.key from readable r)
)
select 'v2-project-walk-priority-levels' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.key in (select start from climb where priority in (0, 1, 2, 3));

with recursive readable as (
	select p.key from projects p
	where p.owner = 'person-11' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-11')
), climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i
	where i.project_key = :'big_project' and i.project_key in (select r.key from readable r)
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1
	from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32 and p.project_key in (select r.key from readable r)
)
select 'v2-project-walk-priority-3' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.key in (select start from climb where priority = 3);

with recursive readable as (select p.key from projects p where p.visibility = 'public'), climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i where i.project_key in (select r.key from readable r)
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1 from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32 and p.project_key in (select r.key from readable r)
)
select 'v2-priority-none' as form, count(*) as total from issues i
where i.project_key in (select r.key from readable r) and not exists (select 1 from climb w where w.start = i.key and w.priority is not null);

with recursive readable as (select p.key from projects p where p.visibility = 'public'), climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i where i.project_key in (select r.key from readable r)
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1 from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32 and p.project_key in (select r.key from readable r)
)
select 'v2-project-priority-none' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.project_key in (select r.key from readable r)
	and not exists (select 1 from climb w where w.start = i.key and w.priority is not null);

with recursive climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1 from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32
)
select 'v2-listed-priority-none' as form, count(*) as total from issues i
where not exists (select 1 from climb w where w.start = i.key and w.priority is not null);

with recursive climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1 from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32
)
select 'v2-project-listed-priority-none' as form, count(*) as total from issues i
where i.project_key = :'big_project' and not exists (select 1 from climb w where w.start = i.key and w.priority is not null);

with recursive readable as (
	select p.key from projects p where p.owner = 'person-10' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-10')
), climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i where i.project_key in (select r.key from readable r)
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1 from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32 and p.project_key in (select r.key from readable r)
)
select 'v2-restricted-priority-none' as form, count(*) as total from issues i
where i.project_key in (select r.key from readable r) and not exists (select 1 from climb w where w.start = i.key and w.priority is not null);

with recursive readable as (
	select p.key from projects p where p.owner = 'person-10' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-10')
), climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i where i.project_key in (select r.key from readable r)
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1 from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32 and p.project_key in (select r.key from readable r)
)
select 'v2-project-restricted-priority-none' as form, count(*) as total from issues i
where i.project_key = (select r.key from readable r) and not exists (select 1 from climb w where w.start = i.key and w.priority is not null);

with recursive readable as (
	select p.key from projects p where p.owner = 'person-11' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-11')
), climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i where i.project_key in (select r.key from readable r)
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1 from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32 and p.project_key in (select r.key from readable r)
)
select 'v2-walk-priority' as form, count(*) as total from issues i
where i.key in (select start from climb where priority = 0);

with recursive readable as (
	select p.key from projects p where p.owner = 'person-11' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-11')
), climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i where i.project_key in (select r.key from readable r)
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1 from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32 and p.project_key in (select r.key from readable r)
)
select 'v2-project-walk-priority' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.key in (select start from climb where priority = 0);

with recursive readable as (
	select p.key from projects p where p.owner = 'person-11' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-11')
), climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i where i.project_key in (select r.key from readable r)
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1 from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32 and p.project_key in (select r.key from readable r)
)
select 'v2-walk-priority-all' as form, count(*) as total from issues i
where i.project_key in (select r.key from readable r)
	and not exists (select 1 from climb w where w.start = i.key and w.priority is not null and w.priority not in (0, 1, 2, 3));

with recursive readable as (
	select p.key from projects p where p.owner = 'person-11' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-11')
), climb as (
	select i.key as start, i.parent_key, i.priority, 0 as depth from issues i where i.project_key in (select r.key from readable r)
	union all
	select c.start, p.parent_key, p.priority, c.depth + 1 from climb c join issues p on p.key = c.parent_key
	where c.priority is null and c.depth < 32 and p.project_key in (select r.key from readable r)
)
select 'v2-project-walk-priority-all' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.project_key in (select r.key from readable r)
	and not exists (select 1 from climb w where w.start = i.key and w.priority is not null and w.priority not in (0, 1, 2, 3));

with recursive readable as (select p.key from projects p where p.visibility = 'public'), stated as (
	select distinct on (t.from_id, t.to_id) t.from_id as key, t.to_id, t.asserted
	from priority_tuples t where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority'
	order by t.from_id, t.to_id, t.seq desc
), below as (
	select s.key, 0 as depth from stated s join issues i on i.key = s.key
	where s.asserted and i.project_key in (select r.key from readable r)
		and exists (select 1 from priority_nodes n where n.kind = 'priority' and n.id = s.to_id and n.state = 'live')
	union
	select c.key, b.depth + 1 from below b join issues c on c.parent_key = b.key
	where b.depth < 32 and c.project_key in (select r.key from readable r)
)
select 'v2-advances-none' as form, count(*) as total from issues i
where i.project_key in (select r.key from readable r) and not exists (select 1 from below w where w.key = i.key);

with recursive readable as (select p.key from projects p where p.visibility = 'public'), stated as (
	select distinct on (t.from_id, t.to_id) t.from_id as key, t.to_id, t.asserted
	from priority_tuples t where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority'
	order by t.from_id, t.to_id, t.seq desc
), below as (
	select s.key, 0 as depth from stated s join issues i on i.key = s.key
	where s.asserted and i.project_key in (select r.key from readable r)
		and exists (select 1 from priority_nodes n where n.kind = 'priority' and n.id = s.to_id and n.state = 'live')
	union
	select c.key, b.depth + 1 from below b join issues c on c.parent_key = b.key
	where b.depth < 32 and c.project_key in (select r.key from readable r)
)
select 'v2-project-advances-none' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.project_key in (select r.key from readable r) and not exists (select 1 from below w where w.key = i.key);

with recursive stated as (
	select distinct on (t.from_id, t.to_id) t.from_id as key, t.to_id, t.asserted
	from priority_tuples t where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority'
	order by t.from_id, t.to_id, t.seq desc
), below as (
	select s.key, 0 as depth from stated s where s.asserted
		and exists (select 1 from priority_nodes n where n.kind = 'priority' and n.id = s.to_id and n.state = 'live')
	union
	select c.key, b.depth + 1 from below b join issues c on c.parent_key = b.key where b.depth < 32
)
select 'v2-listed-advances-none' as form, count(*) as total from issues i
where not exists (select 1 from below w where w.key = i.key);

with recursive stated as (
	select distinct on (t.from_id, t.to_id) t.from_id as key, t.to_id, t.asserted
	from priority_tuples t where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority'
	order by t.from_id, t.to_id, t.seq desc
), below as (
	select s.key, 0 as depth from stated s where s.asserted
		and exists (select 1 from priority_nodes n where n.kind = 'priority' and n.id = s.to_id and n.state = 'live')
	union
	select c.key, b.depth + 1 from below b join issues c on c.parent_key = b.key where b.depth < 32
)
select 'v2-project-listed-advances-none' as form, count(*) as total from issues i
where i.project_key = :'big_project' and not exists (select 1 from below w where w.key = i.key);

with recursive readable as (
	select p.key from projects p where p.owner = 'person-10' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-10')
), stated as (
	select distinct on (t.from_id, t.to_id) t.from_id as key, t.to_id, t.asserted
	from priority_tuples t where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority'
	order by t.from_id, t.to_id, t.seq desc
), below as (
	select s.key, 0 as depth from stated s join issues i on i.key = s.key
	where s.asserted and i.project_key in (select r.key from readable r)
		and exists (select 1 from priority_nodes n where n.kind = 'priority' and n.id = s.to_id and n.state = 'live')
	union
	select c.key, b.depth + 1 from below b join issues c on c.parent_key = b.key
	where b.depth < 32 and c.project_key in (select r.key from readable r)
)
select 'v2-restricted-advances-none' as form, count(*) as total from issues i
where i.project_key in (select r.key from readable r) and not exists (select 1 from below w where w.key = i.key);

with recursive readable as (
	select p.key from projects p where p.owner = 'person-10' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-10')
), stated as (
	select distinct on (t.from_id, t.to_id) t.from_id as key, t.to_id, t.asserted
	from priority_tuples t where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority'
	order by t.from_id, t.to_id, t.seq desc
), below as (
	select s.key, 0 as depth from stated s join issues i on i.key = s.key
	where s.asserted and i.project_key in (select r.key from readable r)
		and exists (select 1 from priority_nodes n where n.kind = 'priority' and n.id = s.to_id and n.state = 'live')
	union
	select c.key, b.depth + 1 from below b join issues c on c.parent_key = b.key
	where b.depth < 32 and c.project_key in (select r.key from readable r)
)
select 'v2-project-restricted-advances-none' as form, count(*) as total from issues i
where i.project_key = (select r.key from readable r) and not exists (select 1 from below w where w.key = i.key);

with recursive readable as (
	select p.key from projects p where p.owner = 'person-11' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-11')
), stated as (
	select distinct on (t.from_id, t.to_id) t.from_id as key, t.to_id, t.asserted
	from priority_tuples t where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority'
	order by t.from_id, t.to_id, t.seq desc
), below as (
	select s.key, 0 as depth from stated s join issues i on i.key = s.key
	where s.asserted and i.project_key in (select r.key from readable r)
		and exists (select 1 from priority_nodes n where n.kind = 'priority' and n.id = s.to_id and n.state = 'live')
	union
	select c.key, b.depth + 1 from below b join issues c on c.parent_key = b.key
	where b.depth < 32 and c.project_key in (select r.key from readable r)
)
select 'v2-walk-advances-none' as form, count(*) as total from issues i
where i.project_key in (select r.key from readable r) and not exists (select 1 from below w where w.key = i.key);

with recursive readable as (
	select p.key from projects p where p.owner = 'person-11' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-11')
), stated as (
	select distinct on (t.from_id, t.to_id) t.from_id as key, t.to_id, t.asserted
	from priority_tuples t where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority'
	order by t.from_id, t.to_id, t.seq desc
), below as (
	select s.key, 0 as depth from stated s join issues i on i.key = s.key
	where s.asserted and i.project_key in (select r.key from readable r)
		and exists (select 1 from priority_nodes n where n.kind = 'priority' and n.id = s.to_id and n.state = 'live')
	union
	select c.key, b.depth + 1 from below b join issues c on c.parent_key = b.key
	where b.depth < 32 and c.project_key in (select r.key from readable r)
)
select 'v2-project-walk-advances-none' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.project_key in (select r.key from readable r) and not exists (select 1 from below w where w.key = i.key);

with recursive readable as (
	select p.key from projects p where p.owner = 'person-11' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-11')
), stated as (
	select distinct on (t.from_id) t.from_id as key, t.asserted
	from priority_tuples t
	where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority' and t.to_id = :'largest_priority'
	order by t.from_id, t.seq desc
), below as (
	select s.key, 0 as depth from stated s join issues i on i.key = s.key
	where s.asserted and i.project_key in (select r.key from readable r)
		and exists (select 1 from priority_nodes n where n.kind = 'priority' and n.id = :'largest_priority' and n.state = 'live')
	union
	select c.key, b.depth + 1 from below b join issues c on c.parent_key = b.key
	where b.depth < 32 and c.project_key in (select r.key from readable r)
)
select 'v2-walk-advances' as form, count(*) as total from issues i where i.key in (select key from below);

with recursive readable as (
	select p.key from projects p where p.owner = 'person-11' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-11')
), stated as (
	select distinct on (t.from_id) t.from_id as key, t.asserted
	from priority_tuples t
	where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority' and t.to_id = :'largest_priority'
	order by t.from_id, t.seq desc
), below as (
	select s.key, 0 as depth from stated s join issues i on i.key = s.key
	where s.asserted and i.project_key in (select r.key from readable r)
		and exists (select 1 from priority_nodes n where n.kind = 'priority' and n.id = :'largest_priority' and n.state = 'live')
	union
	select c.key, b.depth + 1 from below b join issues c on c.parent_key = b.key
	where b.depth < 32 and c.project_key in (select r.key from readable r)
)
select 'v2-project-walk-advances' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.key in (select key from below);

-- The board's filters on GET /api/v2/issues and the largest project's route as the reader who sees
-- every project but the private one; the seed marks the same issues for each token's person as for person-0

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-q' as form, count(*) as total from issues i
where i.project_key in (select r.key from readable r)
	and (position('cursor' in lower(i.title)) > 0 or position('cursor' in lower(i.key)) > 0);

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-q-key' as form, count(*) as total from issues i
where i.project_key in (select r.key from readable r)
	and (position('p01-75580' in lower(i.title)) > 0 or position('p01-75580' in lower(i.key)) > 0);

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-q-none' as form, count(*) as total from issues i
where i.project_key in (select r.key from readable r)
	and (position('zqxv' in lower(i.title)) > 0 or position('zqxv' in lower(i.key)) > 0);

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-roots' as form, count(*) as total from issues i
where i.project_key in (select r.key from readable r)
	and (i.parent_key is null or not exists (select 1 from issues p where p.key = i.parent_key and p.project_key in (select r.key from readable r)));

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-open-asks' as form, count(*) as total from issues i
where i.project_key in (select r.key from readable r)
	and i.closed_at is null and exists (select 1 from asks a where a.issue_key = i.key and a.state = 'open');

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-unread' as form, count(*) as total from issues i
where i.project_key in (select r.key from readable r)
	and i.last_seq > coalesce((select m.last_read_seq from user_issue_state m where m.issue_key = i.key and m.login = 'person-0'), 0);

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-claim-takeable' as form, count(*) as total from issues i
where i.project_key in (select r.key from readable r)
	and (i.claimed_by is null or (i.claimed_by->>'kind' = 'session' and not (i.claimed_by->>'id' = any(:'blocking_sessions'::text[]))));

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-claim-unclaimed' as form, count(*) as total from issues i
where i.project_key in (select r.key from readable r)
	and i.claimed_by is null;

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-project-q' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.project_key in (select r.key from readable r)
	and (position('cursor' in lower(i.title)) > 0 or position('cursor' in lower(i.key)) > 0);

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-project-q-key' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.project_key in (select r.key from readable r)
	and (position('p01-75580' in lower(i.title)) > 0 or position('p01-75580' in lower(i.key)) > 0);

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-project-q-none' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.project_key in (select r.key from readable r)
	and (position('zqxv' in lower(i.title)) > 0 or position('zqxv' in lower(i.key)) > 0);

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-project-roots' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.project_key in (select r.key from readable r)
	and (i.parent_key is null or not exists (select 1 from issues p where p.key = i.parent_key and p.project_key in (select r.key from readable r)));

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-project-open-asks' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.project_key in (select r.key from readable r)
	and i.closed_at is null and exists (select 1 from asks a where a.issue_key = i.key and a.state = 'open');

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-project-unread' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.project_key in (select r.key from readable r)
	and i.last_seq > coalesce((select m.last_read_seq from user_issue_state m where m.issue_key = i.key and m.login = 'person-0'), 0);

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-project-claim-takeable' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.project_key in (select r.key from readable r)
	and (i.claimed_by is null or (i.claimed_by->>'kind' = 'session' and not (i.claimed_by->>'id' = any(:'blocking_sessions'::text[]))));

with readable as (select p.key from projects p where p.visibility = 'public')
select 'v2-project-claim-unclaimed' as form, count(*) as total from issues i
where i.project_key = :'big_project' and i.project_key in (select r.key from readable r)
	and i.claimed_by is null;

-- The board's filters as person-7, who sees every project

select 'v2-listed-q' as form, count(*) as total from issues i
where (position('cursor' in lower(i.title)) > 0 or position('cursor' in lower(i.key)) > 0);

select 'v2-listed-q-key' as form, count(*) as total from issues i
where (position('p01-75580' in lower(i.title)) > 0 or position('p01-75580' in lower(i.key)) > 0);

select 'v2-listed-q-none' as form, count(*) as total from issues i
where (position('zqxv' in lower(i.title)) > 0 or position('zqxv' in lower(i.key)) > 0);

select 'v2-listed-roots' as form, count(*) as total from issues i
where i.parent_key is null;

select 'v2-listed-open-asks' as form, count(*) as total from issues i
where i.closed_at is null and exists (select 1 from asks a where a.issue_key = i.key and a.state = 'open');

select 'v2-listed-unread' as form, count(*) as total from issues i
where i.last_seq > coalesce((select m.last_read_seq from user_issue_state m where m.issue_key = i.key and m.login = 'person-7'), 0);

select 'v2-listed-claim-takeable' as form, count(*) as total from issues i
where (i.claimed_by is null or (i.claimed_by->>'kind' = 'session' and not (i.claimed_by->>'id' = any(:'blocking_sessions'::text[]))));

select 'v2-listed-claim-unclaimed' as form, count(*) as total from issues i
where i.claimed_by is null;

select 'v2-project-listed-q' as form, count(*) as total from issues i
where i.project_key = :'big_project'
	and (position('cursor' in lower(i.title)) > 0 or position('cursor' in lower(i.key)) > 0);

select 'v2-project-listed-q-key' as form, count(*) as total from issues i
where i.project_key = :'big_project'
	and (position('p01-75580' in lower(i.title)) > 0 or position('p01-75580' in lower(i.key)) > 0);

select 'v2-project-listed-q-none' as form, count(*) as total from issues i
where i.project_key = :'big_project'
	and (position('zqxv' in lower(i.title)) > 0 or position('zqxv' in lower(i.key)) > 0);

select 'v2-project-listed-roots' as form, count(*) as total from issues i
where i.project_key = :'big_project'
	and i.parent_key is null;

select 'v2-project-listed-open-asks' as form, count(*) as total from issues i
where i.project_key = :'big_project'
	and i.closed_at is null and exists (select 1 from asks a where a.issue_key = i.key and a.state = 'open');

select 'v2-project-listed-unread' as form, count(*) as total from issues i
where i.project_key = :'big_project'
	and i.last_seq > coalesce((select m.last_read_seq from user_issue_state m where m.issue_key = i.key and m.login = 'person-7'), 0);

select 'v2-project-listed-claim-takeable' as form, count(*) as total from issues i
where i.project_key = :'big_project'
	and (i.claimed_by is null or (i.claimed_by->>'kind' = 'session' and not (i.claimed_by->>'id' = any(:'blocking_sessions'::text[]))));

select 'v2-project-listed-claim-unclaimed' as form, count(*) as total from issues i
where i.project_key = :'big_project'
	and i.claimed_by is null;

-- The board's filters as person-10, who sees one small project, which its project route reads

with readable as (
	select p.key from projects p
	where p.owner = 'person-10' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-10')
)
select 'v2-restricted-q' as form, count(*) as total from issues i
where i.project_key in (select r.key from readable r)
	and (position('cursor' in lower(i.title)) > 0 or position('cursor' in lower(i.key)) > 0);

with readable as (
	select p.key from projects p
	where p.owner = 'person-10' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-10')
)
select 'v2-restricted-q-key' as form, count(*) as total from issues i
where i.project_key in (select r.key from readable r)
	and (position('p01-75580' in lower(i.title)) > 0 or position('p01-75580' in lower(i.key)) > 0);

with readable as (
	select p.key from projects p
	where p.owner = 'person-10' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-10')
)
select 'v2-restricted-q-none' as form, count(*) as total from issues i
where i.project_key in (select r.key from readable r)
	and (position('zqxv' in lower(i.title)) > 0 or position('zqxv' in lower(i.key)) > 0);

with readable as (
	select p.key from projects p
	where p.owner = 'person-10' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-10')
)
select 'v2-restricted-roots' as form, count(*) as total from issues i
where i.project_key in (select r.key from readable r)
	and (i.parent_key is null or not exists (select 1 from issues p where p.key = i.parent_key and p.project_key in (select r.key from readable r)));

with readable as (
	select p.key from projects p
	where p.owner = 'person-10' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-10')
)
select 'v2-restricted-open-asks' as form, count(*) as total from issues i
where i.project_key in (select r.key from readable r)
	and i.closed_at is null and exists (select 1 from asks a where a.issue_key = i.key and a.state = 'open');

with readable as (
	select p.key from projects p
	where p.owner = 'person-10' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-10')
)
select 'v2-restricted-unread' as form, count(*) as total from issues i
where i.project_key in (select r.key from readable r)
	and i.last_seq > coalesce((select m.last_read_seq from user_issue_state m where m.issue_key = i.key and m.login = 'person-10'), 0);

with readable as (
	select p.key from projects p
	where p.owner = 'person-10' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-10')
)
select 'v2-restricted-claim-takeable' as form, count(*) as total from issues i
where i.project_key in (select r.key from readable r)
	and (i.claimed_by is null or (i.claimed_by->>'kind' = 'session' and not (i.claimed_by->>'id' = any(:'blocking_sessions'::text[]))));

with readable as (
	select p.key from projects p
	where p.owner = 'person-10' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-10')
)
select 'v2-restricted-claim-unclaimed' as form, count(*) as total from issues i
where i.project_key in (select r.key from readable r)
	and i.claimed_by is null;

with readable as (
	select p.key from projects p
	where p.owner = 'person-10' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-10')
)
select 'v2-project-restricted-q' as form, count(*) as total from issues i
where i.project_key = (select r.key from readable r)
	and (position('cursor' in lower(i.title)) > 0 or position('cursor' in lower(i.key)) > 0);

with readable as (
	select p.key from projects p
	where p.owner = 'person-10' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-10')
)
select 'v2-project-restricted-q-key' as form, count(*) as total from issues i
where i.project_key = (select r.key from readable r)
	and (position('p01-75580' in lower(i.title)) > 0 or position('p01-75580' in lower(i.key)) > 0);

with readable as (
	select p.key from projects p
	where p.owner = 'person-10' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-10')
)
select 'v2-project-restricted-q-none' as form, count(*) as total from issues i
where i.project_key = (select r.key from readable r)
	and (position('zqxv' in lower(i.title)) > 0 or position('zqxv' in lower(i.key)) > 0);

with readable as (
	select p.key from projects p
	where p.owner = 'person-10' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-10')
)
select 'v2-project-restricted-roots' as form, count(*) as total from issues i
where i.project_key = (select r.key from readable r)
	and (i.parent_key is null or not exists (select 1 from issues p where p.key = i.parent_key and p.project_key in (select r.key from readable r)));

with readable as (
	select p.key from projects p
	where p.owner = 'person-10' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-10')
)
select 'v2-project-restricted-open-asks' as form, count(*) as total from issues i
where i.project_key = (select r.key from readable r)
	and i.closed_at is null and exists (select 1 from asks a where a.issue_key = i.key and a.state = 'open');

with readable as (
	select p.key from projects p
	where p.owner = 'person-10' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-10')
)
select 'v2-project-restricted-unread' as form, count(*) as total from issues i
where i.project_key = (select r.key from readable r)
	and i.last_seq > coalesce((select m.last_read_seq from user_issue_state m where m.issue_key = i.key and m.login = 'person-10'), 0);

with readable as (
	select p.key from projects p
	where p.owner = 'person-10' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-10')
)
select 'v2-project-restricted-claim-takeable' as form, count(*) as total from issues i
where i.project_key = (select r.key from readable r)
	and (i.claimed_by is null or (i.claimed_by->>'kind' = 'session' and not (i.claimed_by->>'id' = any(:'blocking_sessions'::text[]))));

with readable as (
	select p.key from projects p
	where p.owner = 'person-10' or exists (
		select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = 'person-10')
)
select 'v2-project-restricted-claim-unclaimed' as form, count(*) as total from issues i
where i.project_key = (select r.key from readable r)
	and i.claimed_by is null;
