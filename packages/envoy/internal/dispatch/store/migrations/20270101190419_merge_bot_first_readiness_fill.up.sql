-- Fill merge_bot_first_readiness from the proposals and stagings kept before this release.
-- The history is read into a temporary table first: that read holds no lock that a read or a
-- save waits for, however long it takes. Only then a short lock on merge_bot_groups and
-- merge_bot_stagings keeps new proposals and stagings out while the rows go in, so the trigger of
-- a staging that starts at that moment cannot deadlock with the fill on a row of the table. The triggers of 20270101190418 recorded the proposals and
-- stagings of the meantime, and the fill keeps the earlier of each time, as
-- merge_bot_record_first_readiness does. A proposal recorded since the history was read whose
-- newer judgement displaced an older proposal could not repair the rows that the fill had not
-- yet written, so the fill repairs them as that proposal's trigger would have.
create temporary table merge_bot_fill_groups on commit drop as
select repo,id from merge_bot_groups;

create temporary table merge_bot_fill_readiness on commit drop as
select * from merge_bot_first_readiness_history(null,null);

lock table merge_bot_groups, merge_bot_stagings in share row exclusive mode;

insert into merge_bot_first_readiness as stored
    (repo,number,first_ready_at,first_ready_group,rank,first_unknown_at,first_unknown_group,first_unknown_reason,
     first_rank_at,first_rank,first_ready_staging,first_rank_group,first_rank_staging)
select repo,number,first_ready_at,first_ready_group,rank,first_unknown_at,first_unknown_group,first_unknown_reason,
    first_rank_at,first_rank,first_ready_staging,first_rank_group,first_rank_staging
from pg_temp.merge_bot_fill_readiness order by repo,number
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
        or excluded.first_rank_at <= coalesce(stored.first_rank_at,'infinity'::timestamptz);

select merge_bot_repair_first_readiness(displacing.repo, displacing.displaced)
from (
    select g.repo, array_agg(distinct g.id) as displaced
    from merge_bot_groups n
    join merge_bot_groups g on g.repo=n.repo and g.pass_at>=n.pass_at
        and (g.judgement<n.judgement or g.pass_at=n.pass_at and g.judgement=n.judgement and g.id<n.id)
    where not exists (select from pg_temp.merge_bot_fill_groups f where f.repo=n.repo and f.id=n.id)
    group by g.repo
) displacing;
