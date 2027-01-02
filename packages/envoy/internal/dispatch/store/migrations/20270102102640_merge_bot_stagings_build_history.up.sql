-- When the merge bot recorded a staging's build, and the members the staging started with where the
-- build left some out. mergebotstore.Store.RecordStagingBuild writes both with the build: built_at
-- on each build, and started_members, in the form of members, only on a build that leaves a member
-- out, null elsewhere. The read of the stagings active at a time before the build reads
-- started_members, the day reads of departures take a departed member's staged rank from it, the
-- first readiness history reads each staging's sighting from it, and the staging route reports
-- built_at.
-- Rollout: two nullable columns with no default, which rewrite no row and keep every insert and
-- update of the release before this one valid; that release never reads them, and a build that it
-- records writes neither. The catalog change holds merge_bot_stagings ACCESS EXCLUSIVE for its
-- catalog write.
set local lock_timeout = '500ms';
alter table merge_bot_stagings add column built_at timestamptz, add column started_members jsonb;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (built_at, started_members) on public.merge_bot_stagings to dispatch_reader;
  end if;
end
$$;

-- A repair of first readiness (merge_bot_repair_first_readiness) reads the history again; each
-- staging is seen at its start with the members it started with, also a member its build left out.
create or replace function merge_bot_first_readiness_history(source_repo text, requested_numbers integer[])
returns setof merge_bot_first_readiness language sql stable parallel safe as $$
    with latest_of_pass as (
        select distinct on (repo,pass_at) repo,id,pass_at,judgement,members,left_out
        from merge_bot_groups where source_repo is null or repo=source_repo
        order by repo,pass_at,judgement desc,id desc
    ), effective_groups as (
        select *, max(judgement) over(partition by repo order by pass_at) as newest_judgement from latest_of_pass
    ), sightings as materialized (
        select g.repo,g.id,g.pass_at,null::uuid as staging,s.* from effective_groups g
        cross join lateral merge_bot_readiness_sightings(g.members,g.left_out) s
        where g.judgement=g.newest_judgement
            and (requested_numbers is null or s.number=any(requested_numbers))
        union all
        select st.repo,st.group_id,st.started_at,st.id,s.* from merge_bot_stagings st
        cross join lateral merge_bot_readiness_sightings(coalesce(st.started_members,st.members),'[]'::jsonb) s
        where (source_repo is null or st.repo=source_repo)
            and (requested_numbers is null or s.number=any(requested_numbers))
    ), first_ready as (
        select distinct on (repo,number) repo,number,id,pass_at,rank,staging
        from sightings where ready order by repo,number,pass_at,id,staging nulls first
    ), first_unknown as (
        select distinct on (repo,number) repo,number,id,pass_at,unknown_reason
        from sightings where unknown_reason is not null order by repo,number,pass_at,id
    ), first_ranked as (
        select distinct on (repo,number) repo,number,pass_at,rank,id,staging
        from sightings where rank is not null order by repo,number,pass_at,id,staging nulls first
    )
    select repo,number,r.pass_at,r.id,r.rank,u.pass_at,u.id,u.unknown_reason,k.pass_at,k.rank,r.staging,k.id,k.staging
    from first_ready r full join first_unknown u using (repo,number)
    full join first_ranked k using (repo,number)
$$;
