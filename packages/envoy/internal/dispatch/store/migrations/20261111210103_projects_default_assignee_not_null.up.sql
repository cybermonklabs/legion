-- replaces: 20261111210103_projects_default_assignee_not_null.up.sql sha256:7614f35e79d0803c24e77b38436ff0b9619dcc38b7cdee87db19650ddc9df74d
-- replaces: 20261111210103_projects_default_assignee_not_null.up.sql sha256:3b21ec34be80c7a9896da36a59682e2f075decdabc6a4ce3246ddb75979b575b
-- replaces: 20261111210103_projects_default_assignee_not_null.up.sql sha256:feeda2de45520a2b4622f3d81a36955aa8387d1ef4ddae2e71d4161abb8e71ab
-- A project neither source names stops the migration with its key in the message, because a
-- `select` cannot raise: the test lives inside a DO block, which can. The repair the message
-- names is one the operator can run at the moment it fires: this deploy is stop-the-world
-- (below), so no server of either release is up and no route can be called. It is a write to the
-- column itself, `update projects set default_assignee = '<the person''s email>' where key =
-- '<KEY>';` on this database, and then the deploy again.
--
-- **Stop-the-world.** The narrowing ships with the fill in one release, which the expand-then-
-- contract rule (`internal/dispatch/store/README.md`) otherwise splits
-- across two. Cross this migration only with every server of the earlier release stopped.
-- A Kubernetes Deployment's `strategy: Recreate` stops old pods before new ones start;
-- otherwise scale to zero first (packages/envoy/infra/README.md).
-- The release that boots over it writes a
-- default on every project it creates. A release older than this one started over the new schema
-- again creates projects with no default, which this column now refuses (23502), so that create
-- answers 500: recover a failed deploy forward, as 0113 and 0117 require.
-- Before crossing this migration, run the two UPDATE statements below on the release still serving,
-- then run this read-only query to list projects neither source named:
--
--     select key from projects where default_assignee is null order by key;
--
-- If a project still has no default after both statements, set it before deployment with
-- `PUT /api/v1/projects/<key>/default-assignee` (`{"assignee": "<the person's email>"}`).
--
-- The fill and narrowing shipped together in `legion-envoy-v30.11.0`. The rollout note recorded
-- production running more than one replica under `strategy: RollingUpdate`, which overlaps old
-- and new pods, so stop every server of an earlier release before crossing `20261111210103`.
lock table projects in access exclusive mode;

-- 1. The login holding most of the project's issues, the most recent issue breaking a tie.
with assigned as (
	select i.project_key, i.assignee, i.created_at, i.key
	from issues i
	join people p on p.email = i.assignee
), counted as (
	select project_key, assignee, count(*) as held
	from assigned
	group by project_key, assignee
), majority as (
	select distinct on (a.project_key) a.project_key, a.assignee
	from assigned a
	join counted c on c.project_key = a.project_key and c.assignee = a.assignee
	order by a.project_key, c.held desc, a.created_at desc, a.key desc
)
update projects p
set default_assignee = m.assignee
from majority m
where p.key = m.project_key and p.default_assignee is null;

-- 2. The person who created the project, where the first step named nobody.
update projects p
set default_assignee = creator.login
from (
	select distinct on (e.project_key)
		e.project_key,
		coalesce(
			case when e.actor->>'kind' = 'user' then lower(e.actor->>'id') end,
			lower(e.actor->>'owner')) as login
	from events e
	where e.type = 'project.created' and e.project_key is not null
	order by e.project_key, e.id
) creator
join people person on person.email = creator.login
where p.key = creator.project_key and p.default_assignee is null;

-- 3. A project neither source names stops the migration, named by its key.
do $$
declare
	stranded text;
begin
	select string_agg(key, ', ' order by key) into stranded
	from projects where default_assignee is null;
	if stranded is not null then
		raise exception using
			errcode = 'not_null_violation',
			message = format(
				'20261111210103 refuses: no issue of these project(s), and no person who created them, '
				'names somebody who has signed in, so they name no default assignee: %s. '
				'Nothing is serving while this migration runs, so name one in the database itself: '
				'update projects set default_assignee = ''<the person''''s email>'' where key = ''<KEY>''; '
				'then deploy again.',
				stranded);
	end if;
end $$;

-- 4. Every project names a person, so the column can refuse nothing from here on.
alter table projects alter column default_assignee set not null;
