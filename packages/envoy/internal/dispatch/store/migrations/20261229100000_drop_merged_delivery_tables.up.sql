-- 20261229100000_drop_merged_delivery_tables.up.sql
--
-- Drops the seven delivery tables whose rows stand in delivery_pull_requests, merge_bot_marks,
-- merge_bot_queue_reads and merge_bot_stagings. The release before this one neither reads nor
-- writes them: only the copying triggers of 20261225190405_delivery_relationships still do. No
-- older build may run beside this migration.
--
-- It takes every lock before it compares, each new table before the old one that its trigger
-- writes and the marks before the stagings, which is the order of the writers. A stronger lock
-- asked for after the comparison would deadlock with a staging that starts meanwhile. Readers of
-- merge_bot_marks, merge_bot_queue_reads and delivery_pull_requests go on; those of deploys and
-- merge_bot_stagings, which the dropped foreign keys name, wait until the commit.
--
-- More rows in the new place are no difference: merge_bot_queue_reads keeps older reads of a queue,
-- and a repository written in two spellings has two delivery rows. A difference leaves every table
-- and trigger as it was, and the copying goes on.
--
-- The triggers on the new tables stay until 20261229100001_drop_delivery_copy_triggers, since
-- dropping them here would shut out those readers for the time of the comparison.
set local lock_timeout = '500ms';

lock table public.merge_bot_marks in share row exclusive mode;
lock table public.merge_bot_judgements, public.merge_bot_outcome_claims, public.merge_bot_staging_claims,
    public.merge_bot_tree_claims in access exclusive mode;
lock table public.merge_bot_queue_reads in share row exclusive mode;
lock table public.merge_window_queues in access exclusive mode;
lock table public.merge_bot_stagings, public.merge_bot_staging_prefixes in access exclusive mode;
lock table public.deploys in access exclusive mode;
lock table public.delivery_pull_requests in share row exclusive mode;
lock table public.pull_request_deploys in access exclusive mode;

do $$
declare
    compared record;
begin
    for compared in
        select 'pull_request_deploys' as old_table, 'delivery_pull_requests' as new_table, count(*) as missing
        from public.pull_request_deploys held
        where not exists (
            select from public.delivery_pull_requests pr
            where lower(pr.repo) = held.repo and pr.number = held.number
                and (pr.deploy_id, pr.deploy_merge_sha, pr.deploy_attributed_at)
                    is not distinct from (held.deploy_id, held.merge_sha, held.attributed_at))
        union all
        select 'merge_bot_judgements', 'merge_bot_marks', count(*)
        from public.merge_bot_judgements held
        where not exists (
            select from public.merge_bot_marks mark
            where mark.repo = held.repo and mark.kind = 'judgement' and mark.judgement = held.judgement)
        union all
        select 'merge_bot_outcome_claims', 'merge_bot_marks', count(*)
        from public.merge_bot_outcome_claims held
        where not exists (
            select from public.merge_bot_marks mark
            where mark.repo = held.repo and mark.kind = 'outcome' and mark.claimed_at = held.claimed_at)
        union all
        select 'merge_bot_staging_claims', 'merge_bot_marks', count(*)
        from public.merge_bot_staging_claims held
        where not exists (
            select from public.merge_bot_marks mark
            where mark.repo = held.repo and mark.kind = 'staging'
                and (mark.claimed_at, mark.half_cursor_at, mark.half_cursor_id, mark.half_cursor_ordinal)
                    is not distinct from (held.claimed_at, held.half_cursor_at, held.half_cursor_id, held.half_cursor_ordinal))
        union all
        select 'merge_bot_tree_claims', 'merge_bot_marks', count(*)
        from public.merge_bot_tree_claims held
        where not exists (
            select from public.merge_bot_marks mark
            where mark.repo = held.repo and mark.kind = 'tree' and mark.claimed_at = held.claimed_at)
        union all
        select 'merge_window_queues', 'merge_bot_queue_reads', count(*)
        from public.merge_window_queues held
        where not exists (
            select from (
                select queue.read_at, queue.entries from public.merge_bot_queue_reads queue
                where queue.repo = held.repo and queue.entries is not null
                order by queue.read_at desc limit 1
            ) newest
            where newest.read_at = held.read_at and newest.entries = held.entries)
        union all
        select 'merge_bot_staging_prefixes', 'merge_bot_stagings', count(*)
        from public.merge_bot_staging_prefixes held
        where not exists (
            select from public.merge_bot_stagings staging
            where staging.repo = held.repo and staging.id = held.staging and staging.sha is not null
                and (public.merge_bot_member_keys(staging.members))[held.prefix_length] = held.prefix_key
                and (held.prefix_length = jsonb_array_length(staging.members)) = held.is_whole)
    loop
        if compared.missing > 0 then
            raise exception '% holds % rows that have no equal row in %, so no table was dropped',
                compared.old_table, compared.missing, compared.new_table
                using errcode = 'object_not_in_prerequisite_state',
                    hint = 'Repair the rows of these two tables, then start this release again.';
        end if;
    end loop;
end
$$;

create or replace function public.delivery_mirror_attribution() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$ begin return null; end $$;
create or replace function public.merge_bot_mirror_mark() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$ begin return null; end $$;
create or replace function public.merge_bot_mirror_queue_read() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$ begin return null; end $$;

drop trigger merge_bot_staging_prefix_index on public.merge_bot_stagings;
drop table public.pull_request_deploys;
drop table public.merge_bot_judgements;
drop table public.merge_bot_outcome_claims;
drop table public.merge_bot_staging_claims;
drop table public.merge_bot_tree_claims;
drop table public.merge_window_queues;
drop table public.merge_bot_staging_prefixes;
drop function public.delivery_fill_deploys(integer);
drop function public.delivery_mirror_deploy();
drop function public.merge_bot_mirror_marker();
drop function public.merge_window_mirror_queue();
drop function public.merge_window_queue_groups(jsonb);
drop function public.merge_bot_index_staging_prefixes();
