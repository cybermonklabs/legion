-- 20270102102640_merge_bot_stagings_build_history.down.sql
--
-- The rollback an operator runs by hand: the first readiness history as it was, then the two
-- columns. A staging whose build left members out then holds only the members of its commit, and
-- its departures no staged rank. Run it only
-- against a build that does not read the columns.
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
        cross join lateral merge_bot_readiness_sightings(st.members,'[]'::jsonb) s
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

alter table merge_bot_stagings drop column built_at, drop column started_members;
