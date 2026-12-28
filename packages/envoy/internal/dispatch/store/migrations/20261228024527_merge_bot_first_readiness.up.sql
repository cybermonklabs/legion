-- Keep first readiness and earlier unread evidence after proposal rows expire.
-- Read the old proposals and stagings before pruning can run. Triggers maintain the
-- same records for both server builds while a release rolls.
create table merge_bot_first_readiness (
    repo text not null,
    -- squawk-ignore prefer-bigint-over-int: GitHub pull request numbers are GraphQL Ints.
    number integer not null,
    first_ready_at timestamptz,
    first_ready_group uuid,
    rank jsonb,
    first_unknown_at timestamptz,
    first_unknown_group uuid,
    first_unknown_reason text,
    first_rank_at timestamptz,
    first_rank jsonb,
    primary key (repo, number)
);

alter table merge_bot_judgements add column first_group_at timestamptz;
-- squawk-ignore adding-field-with-default: the constant default changes the catalog alone.
alter table pull_request_heads add column merge_bot_readiness_history_incomplete boolean not null default false;

create function merge_bot_readiness_sightings(members jsonb, left_out jsonb)
returns table(number integer, ready boolean, unknown_reason text, rank jsonb)
language sql immutable as $$
    select (m->>'number')::integer, true, null::text, nullif(m->'rank','null'::jsonb)
    from jsonb_array_elements(members) m where m->>'number' is not null
    union all
    select (l->>'number')::integer,
        l->>'reason'='beyond_size' or l->>'reason'='stack_not_proven' and l->>'own_readiness'='ready',
        case when l->>'reason' in ('not_judged','fact_not_read') or l->>'reason'='stack_not_proven'
            and coalesce(l->>'own_readiness','') in ('','not_judged','fact_not_read') then l->>'reason' end,
        nullif(l->'rank','null'::jsonb)
    from jsonb_array_elements(left_out) l where l->>'number' is not null
$$;

create function merge_bot_record_first_readiness(source_repo text, source_group uuid, seen_at timestamptz, members jsonb, left_out jsonb)
returns void language sql as $$
    insert into merge_bot_first_readiness as stored
        (repo,number,first_ready_at,first_ready_group,rank,first_unknown_at,first_unknown_group,first_unknown_reason,first_rank_at,first_rank)
    select source_repo, number, case when ready then seen_at end, case when ready then source_group end,
        case when ready then rank end, case when unknown_reason is not null then seen_at end,
        case when unknown_reason is not null then source_group end, unknown_reason,
        case when rank is not null then seen_at end, rank
    from (select distinct on (number) * from merge_bot_readiness_sightings(members,left_out)
        where ready or unknown_reason is not null or rank is not null order by number,ready desc nulls last) noticed
    where not exists (select from pull_request_heads p where lower(p.repo)=lower(source_repo) and p.number=noticed.number
        and p.merge_bot_readiness_history_incomplete)
    on conflict (repo, number) do update set
        first_ready_at=coalesce(stored.first_ready_at,excluded.first_ready_at),
        first_ready_group=coalesce(stored.first_ready_group,excluded.first_ready_group),
        rank=case when stored.first_ready_at is null then excluded.rank else stored.rank end,
        first_unknown_at=coalesce(stored.first_unknown_at,excluded.first_unknown_at),
        first_unknown_group=coalesce(stored.first_unknown_group,excluded.first_unknown_group),
        first_unknown_reason=coalesce(stored.first_unknown_reason,excluded.first_unknown_reason),
        first_rank_at=coalesce(stored.first_rank_at,excluded.first_rank_at),
        first_rank=coalesce(stored.first_rank,excluded.first_rank)
    where (stored.first_ready_at is null and excluded.first_ready_at is not null)
        or (stored.first_unknown_at is null and excluded.first_unknown_at is not null)
        or (stored.first_rank_at is null and excluded.first_rank_at is not null)
$$;

create function merge_bot_group_first_readiness() returns trigger language plpgsql as $$
begin
    update merge_bot_judgements set first_group_at=least(first_group_at,new.pass_at)
    where repo=new.repo and (first_group_at is null or first_group_at>new.pass_at);
    perform merge_bot_record_first_readiness(new.repo,new.id,new.pass_at,new.members,new.left_out);
    return null;
end $$;

create function merge_bot_staging_first_readiness() returns trigger language plpgsql as $$
begin
    perform merge_bot_record_first_readiness(new.repo,new.group_id,new.started_at,new.members,'[]'::jsonb);
    return null;
end $$;

create trigger merge_bot_group_first_readiness after insert on merge_bot_groups
for each row execute function merge_bot_group_first_readiness();
create trigger merge_bot_staging_first_readiness after insert on merge_bot_stagings
for each row execute function merge_bot_staging_first_readiness();

update merge_bot_judgements j set first_group_at=g.first_at
from (select repo,min(pass_at) as first_at from merge_bot_groups group by repo) g where j.repo=g.repo;

with latest_of_pass as (
    select distinct on (repo,pass_at) repo,id,pass_at,judgement,members,left_out
    from merge_bot_groups order by repo,pass_at,judgement desc,id desc
), effective_groups as (
    select *, max(judgement) over(partition by repo order by pass_at) as newest_judgement from latest_of_pass
), sightings as materialized (
    select g.repo,g.id,g.pass_at,s.* from effective_groups g
    cross join lateral merge_bot_readiness_sightings(g.members,g.left_out) s
    where g.judgement=g.newest_judgement
    union all
    select st.repo,st.group_id,st.started_at,s.* from merge_bot_stagings st
    cross join lateral merge_bot_readiness_sightings(st.members,'[]'::jsonb) s
), first_ready as (
    select distinct on (repo,number) repo,number,id,pass_at,rank
    from sightings where ready order by repo,number,pass_at,id
), first_unknown as (
    select distinct on (repo,number) repo,number,id,pass_at,unknown_reason
    from sightings where unknown_reason is not null order by repo,number,pass_at,id
), first_ranked as (
    select distinct on (repo,number) repo,number,pass_at,rank
    from sightings where rank is not null order by repo,number,pass_at,id
)
insert into merge_bot_first_readiness
    (repo,number,first_ready_at,first_ready_group,rank,first_unknown_at,first_unknown_group,first_unknown_reason,first_rank_at,first_rank)
select repo,number,r.pass_at,r.id,r.rank,u.pass_at,u.id,u.unknown_reason,k.pass_at,k.rank
from first_ready r full join first_unknown u using (repo,number)
full join first_ranked k using (repo,number);
