-- Keep first readiness and earlier unread evidence after proposal rows expire.
-- Triggers maintain the records for both server builds while a release rolls, and
-- 20270101190419 fills them from the old proposals and stagings before pruning can run.
-- The columns that this file fills and reads come from 20270101190416 and 20270101190417,
-- each alone under a short lock_timeout, so this file stops the reads of no table. It holds
-- its locks only to set the first group time and to create the triggers; the long read of the
-- history is the next file's, which holds no lock that a save waits for. The first group time
-- is kept in the row of kind judgement in merge_bot_marks, which RecordGroup locks and writes.
create table merge_bot_first_readiness (
    repo text not null,
    -- GitHub pull request numbers are GraphQL Ints.
    -- squawk-ignore prefer-bigint-over-int
    number integer not null,
    first_ready_at timestamptz,
    first_ready_group uuid,
    rank jsonb,
    first_unknown_at timestamptz,
    first_unknown_group uuid,
    first_unknown_reason text,
    first_rank_at timestamptz,
    first_rank jsonb,
    first_ready_staging uuid,
    first_rank_group uuid,
    first_rank_staging uuid,
    primary key (repo, number)
);

grant select (repo, number, first_ready_at, first_ready_group, rank, first_unknown_at,
    first_unknown_group, first_unknown_reason, first_rank_at, first_rank, first_ready_staging,
    first_rank_group, first_rank_staging) on public.merge_bot_first_readiness to dispatch_reader;

create function merge_bot_readiness_sightings(members jsonb, left_out jsonb)
returns table(number integer, ready boolean, unknown_reason text, rank jsonb)
language sql immutable as $$
    select (m->>'number')::integer, true, null::text, nullif(m->'rank','null'::jsonb)
    from jsonb_array_elements(members) m where m->>'number' is not null
    union all
    select (l->>'number')::integer,
        l->>'reason' in ('beyond_size','cooling_down') or l->>'reason'='stack_not_proven' and l->>'own_readiness'='ready',
        case when l->>'reason' in ('not_judged','fact_not_read') or l->>'reason'='stack_not_proven'
            and coalesce(l->>'own_readiness','') in ('','not_judged','fact_not_read') then l->>'reason' end,
        nullif(l->'rank','null'::jsonb)
    from jsonb_array_elements(left_out) l where l->>'number' is not null
$$;

create function merge_bot_first_readiness_history(source_repo text, requested_numbers integer[])
returns setof merge_bot_first_readiness language sql stable as $$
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

lock table merge_bot_marks in exclusive mode;
lock table merge_bot_groups, merge_bot_stagings in share row exclusive mode;

create temporary table merge_bot_first_group_times on commit drop as
select j.repo,g.pass_at
from merge_bot_marks j
cross join lateral (
    select pass_at from merge_bot_groups where repo=j.repo order by pass_at limit 1
) g
where j.kind='judgement';

update merge_bot_marks j set first_group_at=g.pass_at
from pg_temp.merge_bot_first_group_times g where j.repo=g.repo and j.kind='judgement';

create function merge_bot_record_first_readiness(source_repo text, source_group uuid, source_staging uuid, seen_at timestamptz, members jsonb, left_out jsonb)
returns void language sql as $$
    insert into merge_bot_first_readiness as stored
        (repo,number,first_ready_at,first_ready_group,rank,first_unknown_at,first_unknown_group,first_unknown_reason,
         first_rank_at,first_rank,first_ready_staging,first_rank_group,first_rank_staging)
    select source_repo, number, case when ready then seen_at end, case when ready then source_group end,
        case when ready then rank end, case when unknown_reason is not null then seen_at end,
        case when unknown_reason is not null then source_group end, unknown_reason,
        case when rank is not null then seen_at end, rank, case when ready then source_staging end,
        case when rank is not null then source_group end, case when rank is not null then source_staging end
    from (select distinct on (number) * from merge_bot_readiness_sightings(members,left_out)
        where ready or unknown_reason is not null or rank is not null order by number,ready desc nulls last) noticed
    where not exists (select from pull_request_heads p where lower(p.repo)=lower(source_repo) and p.number=noticed.number
        and p.merge_bot_readiness_history_incomplete)
    on conflict (repo, number) do update set
        (first_ready_at,first_ready_group,rank,first_ready_staging,first_unknown_at,first_unknown_group,first_unknown_reason,
         first_rank_at,first_rank,first_rank_group,first_rank_staging) = (
        select case when ready then excluded.first_ready_at else stored.first_ready_at end,
            case when ready then excluded.first_ready_group else stored.first_ready_group end,
            case when ready then excluded.rank else stored.rank end,
            case when ready then excluded.first_ready_staging else stored.first_ready_staging end,
            case when unread then excluded.first_unknown_at else stored.first_unknown_at end,
            case when unread then excluded.first_unknown_group else stored.first_unknown_group end,
            case when unread then excluded.first_unknown_reason else stored.first_unknown_reason end,
            case when ranked then excluded.first_rank_at else stored.first_rank_at end,
            case when ranked then excluded.first_rank else stored.first_rank end,
            case when ranked then excluded.first_rank_group else stored.first_rank_group end,
            case when ranked then excluded.first_rank_staging else stored.first_rank_staging end
        from (select stored.first_ready_at is null or
                (excluded.first_ready_at,excluded.first_ready_group,excluded.first_ready_staging is not null,
                    coalesce(excluded.first_ready_staging,excluded.first_ready_group)) <
                (stored.first_ready_at,stored.first_ready_group,stored.first_ready_staging is not null,
                    coalesce(stored.first_ready_staging,stored.first_ready_group)) as ready,
            stored.first_unknown_at is null or
                (excluded.first_unknown_at,excluded.first_unknown_group) < (stored.first_unknown_at,stored.first_unknown_group) as unread,
            stored.first_rank_at is null or
                (excluded.first_rank_at,excluded.first_rank_group,excluded.first_rank_staging is not null,
                    coalesce(excluded.first_rank_staging,excluded.first_rank_group)) <
                (stored.first_rank_at,stored.first_rank_group,stored.first_rank_staging is not null,
                    coalesce(stored.first_rank_staging,stored.first_rank_group)) as ranked) earlier
    )
    where excluded.first_ready_at <= coalesce(stored.first_ready_at,'infinity'::timestamptz)
        or excluded.first_unknown_at <= coalesce(stored.first_unknown_at,'infinity'::timestamptz)
        or excluded.first_rank_at <= coalesce(stored.first_rank_at,'infinity'::timestamptz)
$$;

create function merge_bot_repair_first_readiness(source_repo text, displaced uuid[])
returns void language sql as $$
    with candidates as (
        select r.number, r.first_ready_staging is null and r.first_ready_group=any(displaced) as ready,
            r.first_unknown_group=any(displaced) as unread,
            r.first_rank_staging is null and r.first_rank_group=any(displaced) as ranked
        from merge_bot_first_readiness r where r.repo=source_repo
    ), affected as materialized (
        select * from candidates where ready or unread or ranked
    ), requested as (
        select array_agg(number) as numbers from affected having count(*) > 0
    ), repaired as (
        select h.* from requested
        cross join lateral merge_bot_first_readiness_history(source_repo,requested.numbers) h
    )
    update merge_bot_first_readiness r set
        first_ready_at=case when a.ready then h.first_ready_at else r.first_ready_at end,
        first_ready_group=case when a.ready then h.first_ready_group else r.first_ready_group end,
        rank=case when a.ready then h.rank else r.rank end,
        first_ready_staging=case when a.ready then h.first_ready_staging else r.first_ready_staging end,
        first_unknown_at=case when a.unread then h.first_unknown_at else r.first_unknown_at end,
        first_unknown_group=case when a.unread then h.first_unknown_group else r.first_unknown_group end,
        first_unknown_reason=case when a.unread then h.first_unknown_reason else r.first_unknown_reason end,
        first_rank_at=case when a.ranked then h.first_rank_at else r.first_rank_at end,
        first_rank=case when a.ranked then h.first_rank else r.first_rank end,
        first_rank_group=case when a.ranked then h.first_rank_group else r.first_rank_group end,
        first_rank_staging=case when a.ranked then h.first_rank_staging else r.first_rank_staging end
    from affected a left join repaired h using (number)
    where r.repo=source_repo and r.number=a.number;

    delete from merge_bot_first_readiness
    where repo=source_repo and first_ready_at is null and first_unknown_at is null and first_rank_at is null
$$;

create function merge_bot_group_first_readiness() returns trigger language plpgsql as $$
declare displaced uuid[];
begin
    update merge_bot_marks set first_group_at=least(first_group_at,new.pass_at)
    where repo=new.repo and kind='judgement' and (first_group_at is null or first_group_at>new.pass_at);
    if not exists (
        select from merge_bot_groups g
        where g.repo=new.repo and g.pass_at<=new.pass_at
            and (g.judgement,g.pass_at,g.id)>(new.judgement,new.pass_at,new.id)
    ) then
        select array_agg(g.id) into displaced from merge_bot_groups g
        where g.repo=new.repo and g.pass_at>=new.pass_at
            and (g.judgement<new.judgement
                or g.pass_at=new.pass_at and g.judgement=new.judgement and g.id<new.id);
        if displaced is not null then
            perform merge_bot_repair_first_readiness(new.repo,displaced);
        end if;
        perform merge_bot_record_first_readiness(new.repo,new.id,null,new.pass_at,new.members,new.left_out);
    end if;
    return null;
end $$;

create function merge_bot_staging_first_readiness() returns trigger language plpgsql as $$
begin
    perform merge_bot_record_first_readiness(new.repo,new.group_id,new.id,new.started_at,new.members,'[]'::jsonb);
    return null;
end $$;

create trigger merge_bot_group_first_readiness after insert on merge_bot_groups
for each row execute function merge_bot_group_first_readiness();
create trigger merge_bot_staging_first_readiness after insert on merge_bot_stagings
for each row execute function merge_bot_staging_first_readiness();
