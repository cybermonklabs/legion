-- 20261225190405_delivery_relationships.up.sql
--
-- New places for three groups of delivery records, each held equal to its old table while two
-- builds serve one database.
--
--   delivery_pull_requests.deploy_id, deploy_merge_sha, deploy_attributed_at
--                      the deploy that shipped the pull request, as pull_request_deploys holds it, in the
--                      columns of 20261225190403_delivery_pull_request_deploys.
--                      delivery_fill_deploys copies the rows stored before this migration, in
--                      batches that its caller commits, before a build that reads the columns serves.
--   merge_bot_marks    one row for each repository and kind of marker: the last accepted judgement
--                      (merge_bot_judgements) and the outcome, staging and tree claims
--                      (merge_bot_outcome_claims, merge_bot_staging_claims, merge_bot_tree_claims).
--                      A kind has a row of its own, so a claim never waits on the lock that
--                      RecordGroup holds on the judgement.
--   merge_bot_queue_reads.entries
--                      the entries of the read in queue order, with each one's state and
--                      against_held, as merge_window_queues holds them. Null on a read stored
--                      before this migration, but for each repository's newest. The newest read with
--                      entries is the repository's queue.
--
-- A trigger on each side writes the other. Each writes only a row that differs, which ends the
-- exchange. They run as the tables' owner, since a caller that may write one side need not be able
-- to read the other. A delete of a delivery row deletes its attribution once no other spelling of
-- the repository's name holds the pull request.
--
-- The four marker tables and merge_window_queues hold one row for each repository the merge window
-- serves, so this migration copies them itself, after the triggers, whose creation holds off every
-- writer until the commit.
--
-- The change log of the delivery views ignores the new columns and the ownership keys: the
-- attribution step logs its own change, and a fill or a new repository owner changes no fact that
-- a view computes from. Its triggers run as the tables' owner, because a request that may write a
-- delivery row need not be able to write the log's row, which can belong to no project.
--
-- The release before this one names its columns in every write and reads only the old tables, so it
-- serves beside this one. The old tables stay; rolling back is an image rollback alone.
lock table only delivery_pull_requests, only deploys, only pull_request_deploys, only merge_bot_judgements,
    only merge_bot_outcome_claims, only merge_bot_staging_claims, only merge_bot_tree_claims, only merge_window_queues,
    only merge_bot_queue_reads
in share row exclusive mode nowait;
alter table delivery_pull_requests
    add constraint delivery_pull_requests_deploy_id_fkey foreign key (deploy_id) references deploys (id) not valid;

create table merge_bot_marks (
    repo text not null,
    kind text not null check (kind in ('judgement', 'outcome', 'staging', 'tree')),
    judgement bigint,
    claimed_at timestamptz,
    half_cursor_at timestamptz,
    half_cursor_id uuid,
    half_cursor_ordinal bigint,
    primary key (repo, kind),
    check ((kind = 'judgement') = (judgement is not null)),
    check ((kind = 'judgement') = (claimed_at is null))
);

create function delivery_mirror_deploy() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if tg_op = 'DELETE' then
        update public.delivery_pull_requests
        set deploy_id = null, deploy_merge_sha = null, deploy_attributed_at = null
        where lower(repo) = old.repo and number = old.number and deploy_id is not null;
        return null;
    end if;
    update public.delivery_pull_requests
    set deploy_id = new.deploy_id, deploy_merge_sha = new.merge_sha, deploy_attributed_at = new.attributed_at
    where lower(repo) = new.repo and number = new.number
        and (deploy_id, deploy_merge_sha, deploy_attributed_at)
            is distinct from (new.deploy_id, new.merge_sha, new.attributed_at);
    return null;
end
$$;

create function delivery_mirror_attribution() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if tg_op = 'DELETE' then
        delete from public.pull_request_deploys a
        where a.repo = lower(old.repo) and a.number = old.number and not exists (
            select from public.delivery_pull_requests other
            where lower(other.repo) = lower(old.repo) and other.number = old.number);
    elsif new.deploy_id is not null then
        insert into public.pull_request_deploys as held (repo, number, merge_sha, deploy_id, attributed_at)
        values (lower(new.repo), new.number, coalesce(new.deploy_merge_sha, new.merge_commit_sha, ''), new.deploy_id,
            coalesce(new.deploy_attributed_at, now()))
        on conflict (repo, number) do update
        set merge_sha = excluded.merge_sha, deploy_id = excluded.deploy_id, attributed_at = excluded.attributed_at
        where (held.merge_sha, held.deploy_id, held.attributed_at)
            is distinct from (excluded.merge_sha, excluded.deploy_id, excluded.attributed_at);
    elsif tg_op = 'INSERT' then
        update public.delivery_pull_requests pr
        set deploy_id = a.deploy_id, deploy_merge_sha = a.merge_sha, deploy_attributed_at = a.attributed_at
        from public.pull_request_deploys a
        where pr.repo = new.repo and pr.number = new.number and a.repo = lower(new.repo) and a.number = new.number;
    elsif old.deploy_id is not null then
        delete from public.pull_request_deploys where repo = lower(new.repo) and number = new.number;
    end if;
    return null;
end
$$;

create trigger pull_request_deploys_mirror after insert or update or delete on pull_request_deploys
    for each row execute function delivery_mirror_deploy();
create trigger delivery_pull_requests_mirror
    after insert or update of deploy_id, deploy_merge_sha, deploy_attributed_at or delete on delivery_pull_requests
    for each row execute function delivery_mirror_attribution();

create function delivery_fill_deploys(p_limit integer) returns bigint
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    filled bigint;
begin
    with batch as (
        select pr.repo, pr.number, a.deploy_id, a.merge_sha, a.attributed_at
        from public.delivery_pull_requests pr
        join public.pull_request_deploys a on a.repo = lower(pr.repo) and a.number = pr.number
        where (pr.deploy_id, pr.deploy_merge_sha, pr.deploy_attributed_at)
            is distinct from (a.deploy_id, a.merge_sha, a.attributed_at)
        order by pr.repo, pr.number
        limit p_limit
    )
    update public.delivery_pull_requests pr
    set deploy_id = batch.deploy_id, deploy_merge_sha = batch.merge_sha, deploy_attributed_at = batch.attributed_at
    from batch where pr.repo = batch.repo and pr.number = batch.number;
    get diagnostics filled = row_count;
    return filled;
end
$$;

create function merge_bot_mirror_mark() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if tg_op = 'DELETE' then
        case old.kind
            when 'judgement' then delete from public.merge_bot_judgements where repo = old.repo;
            when 'outcome' then delete from public.merge_bot_outcome_claims where repo = old.repo;
            when 'staging' then delete from public.merge_bot_staging_claims where repo = old.repo;
            when 'tree' then delete from public.merge_bot_tree_claims where repo = old.repo;
        end case;
        return null;
    end if;
    case new.kind
        when 'judgement' then
            insert into public.merge_bot_judgements as held (repo, judgement) values (new.repo, new.judgement)
            on conflict (repo) do update set judgement = excluded.judgement
            where held.judgement is distinct from excluded.judgement;
        when 'outcome' then
            insert into public.merge_bot_outcome_claims as held (repo, claimed_at) values (new.repo, new.claimed_at)
            on conflict (repo) do update set claimed_at = excluded.claimed_at
            where held.claimed_at is distinct from excluded.claimed_at;
        when 'staging' then
            insert into public.merge_bot_staging_claims as held (repo, claimed_at, half_cursor_at, half_cursor_id, half_cursor_ordinal)
            values (new.repo, new.claimed_at, new.half_cursor_at, new.half_cursor_id, new.half_cursor_ordinal)
            on conflict (repo) do update
            set claimed_at = excluded.claimed_at, half_cursor_at = excluded.half_cursor_at,
                half_cursor_id = excluded.half_cursor_id, half_cursor_ordinal = excluded.half_cursor_ordinal
            where (held.claimed_at, held.half_cursor_at, held.half_cursor_id, held.half_cursor_ordinal)
                is distinct from (excluded.claimed_at, excluded.half_cursor_at, excluded.half_cursor_id, excluded.half_cursor_ordinal);
        when 'tree' then
            insert into public.merge_bot_tree_claims as held (repo, claimed_at) values (new.repo, new.claimed_at)
            on conflict (repo) do update set claimed_at = excluded.claimed_at
            where held.claimed_at is distinct from excluded.claimed_at;
    end case;
    return null;
end
$$;

create function merge_bot_mirror_marker() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    marker jsonb;
begin
    if tg_op = 'DELETE' then
        delete from public.merge_bot_marks where repo = old.repo and kind = tg_argv[0];
        return null;
    end if;
    marker := to_jsonb(new);
    insert into public.merge_bot_marks as held (repo, kind, judgement, claimed_at, half_cursor_at, half_cursor_id, half_cursor_ordinal)
    values (new.repo, tg_argv[0], (marker ->> 'judgement')::bigint, (marker ->> 'claimed_at')::timestamptz,
        (marker ->> 'half_cursor_at')::timestamptz, (marker ->> 'half_cursor_id')::uuid, (marker ->> 'half_cursor_ordinal')::bigint)
    on conflict (repo, kind) do update
    set judgement = excluded.judgement, claimed_at = excluded.claimed_at, half_cursor_at = excluded.half_cursor_at,
        half_cursor_id = excluded.half_cursor_id, half_cursor_ordinal = excluded.half_cursor_ordinal
    where (held.judgement, held.claimed_at, held.half_cursor_at, held.half_cursor_id, held.half_cursor_ordinal)
        is distinct from (excluded.judgement, excluded.claimed_at, excluded.half_cursor_at, excluded.half_cursor_id, excluded.half_cursor_ordinal);
    return null;
end
$$;

create trigger merge_bot_marks_mirror after insert or update or delete on merge_bot_marks
    for each row execute function merge_bot_mirror_mark();
create trigger merge_bot_judgements_mirror after insert or update or delete on merge_bot_judgements
    for each row execute function merge_bot_mirror_marker('judgement');
create trigger merge_bot_outcome_claims_mirror after insert or update or delete on merge_bot_outcome_claims
    for each row execute function merge_bot_mirror_marker('outcome');
create trigger merge_bot_staging_claims_mirror after insert or update or delete on merge_bot_staging_claims
    for each row execute function merge_bot_mirror_marker('staging');
create trigger merge_bot_tree_claims_mirror after insert or update or delete on merge_bot_tree_claims
    for each row execute function merge_bot_mirror_marker('tree');

create function merge_window_queue_groups(p_entries jsonb) returns jsonb
language sql immutable parallel safe as $$
    select coalesce(jsonb_agg(case when g.group_sha is null then jsonb_build_object('entries', g.entries)
        else jsonb_build_object('group_sha', g.group_sha, 'entries', g.entries) end order by g.place), '[]'::jsonb)
    from (
        select e.entry ->> 'group' as group_sha, min(e.place) as place,
            jsonb_agg('{"position": 0}'::jsonb || (e.entry - 'group' - 'state' - 'against_held') order by e.place) as entries
        from jsonb_array_elements(p_entries) with ordinality as e (entry, place)
        group by e.entry ->> 'group'
    ) g
$$;

create function merge_window_mirror_queue() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if tg_op = 'DELETE' then
        update public.merge_bot_queue_reads set entries = null where repo = old.repo and entries is not null;
        return null;
    end if;
    insert into public.merge_bot_queue_reads as held (repo, read_at, groups, entries)
    values (new.repo, new.read_at, public.merge_window_queue_groups(new.entries), new.entries)
    on conflict (repo, read_at) do update set groups = excluded.groups, entries = excluded.entries
    where held.entries is distinct from excluded.entries;
    return null;
end
$$;

create function merge_bot_mirror_queue_read() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if tg_op = 'DELETE' then
        delete from public.merge_window_queues where repo = old.repo and read_at = old.read_at;
    elsif new.entries is not null then
        insert into public.merge_window_queues as held (repo, read_at, entries) values (new.repo, new.read_at, new.entries)
        on conflict (repo) do update set read_at = excluded.read_at, entries = excluded.entries
        where held.read_at < excluded.read_at
            or held.read_at = excluded.read_at and held.entries is distinct from excluded.entries;
    end if;
    return null;
end
$$;

create trigger merge_window_queues_mirror after insert or update or delete on merge_window_queues
    for each row execute function merge_window_mirror_queue();
create trigger merge_bot_queue_reads_mirror after insert or update of entries or delete on merge_bot_queue_reads
    for each row execute function merge_bot_mirror_queue_read();

insert into merge_bot_marks (repo, kind, judgement)
select repo, 'judgement', judgement from merge_bot_judgements;
insert into merge_bot_marks (repo, kind, claimed_at)
select repo, 'outcome', claimed_at from merge_bot_outcome_claims
union all
select repo, 'tree', claimed_at from merge_bot_tree_claims;
insert into merge_bot_marks (repo, kind, claimed_at, half_cursor_at, half_cursor_id, half_cursor_ordinal)
select repo, 'staging', claimed_at, half_cursor_at, half_cursor_id, half_cursor_ordinal from merge_bot_staging_claims;
insert into merge_bot_queue_reads (repo, read_at, groups, entries)
select repo, read_at, merge_window_queue_groups(entries), entries from merge_window_queues
on conflict (repo, read_at) do update set groups = excluded.groups, entries = excluded.entries;

create or replace function delivery_pull_requests_changed() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    ignored constant text[] := array['updated_at', 'attribution_checked_at', 'facts_refused_at', 'attribution_tried_at',
        'attribution_gone_since', 'attribution_retry_after', 'deploy_id', 'deploy_merge_sha', 'deploy_attributed_at',
        'project_key', 'owner', 'parties', 'target_project_keys', 'target_owner_required', 'target_parties',
        'copied_project_keys', 'copied_owner_required', 'copied_parties', 'source_rule_required', 'words_unread',
        'item_claim_issue_keys', 'item_claims_unread', 'item_own_claimed', 'item_words_unread'];
begin
    if tg_op = 'INSERT' then
        perform delivery_change_log('pull_request', null, new.repo, new.number::text, null, new.merged_at);
    elsif tg_op = 'DELETE' then
        perform delivery_change_log('pull_request', null, old.repo, old.number::text, old.merged_at, null);
    elsif (to_jsonb(old) - ignored) is distinct from (to_jsonb(new) - ignored) then
        perform delivery_change_log('pull_request', null, new.repo, new.number::text, old.merged_at, new.merged_at);
    end if;
    return null;
end $$;

create or replace function delivery_runs_changed() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    ignored constant text[] := array['jobs_complete', 'jobs_final_attempt', 'jobs_final_digest',
        'project_key', 'owner', 'parties', 'target_project_keys', 'target_owner_required', 'target_parties',
        'copied_project_keys', 'copied_owner_required', 'copied_parties', 'source_rule_required', 'words_unread'];
begin
    if tg_op = 'INSERT' then
        perform delivery_change_log('run', new.kind, new.repo, new.run_id::text, null, greatest(new.head_commit_at, new.started_at));
    elsif tg_op = 'DELETE' then
        perform delivery_change_log('run', old.kind, old.repo, old.run_id::text, greatest(old.head_commit_at, old.started_at), null);
    elsif (to_jsonb(old) - ignored) is distinct from (to_jsonb(new) - ignored) then
        perform delivery_change_log('run', new.kind, new.repo, new.run_id::text,
            greatest(old.head_commit_at, old.started_at), greatest(new.head_commit_at, new.started_at));
    end if;
    return null;
end $$;

create or replace function delivery_run_jobs_changed() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    ignored constant text[] := array['project_key', 'owner', 'parties', 'target_project_keys', 'target_owner_required', 'target_parties',
        'copied_project_keys', 'copied_owner_required', 'copied_parties', 'source_rule_required', 'words_unread'];
    r record;
    v_kind text;
    v_t timestamptz;
begin
    if tg_op = 'DELETE' then r := old; else r := new; end if;
    if tg_op = 'UPDATE' and (to_jsonb(old) - ignored) is not distinct from (to_jsonb(new) - ignored) then
        return null;
    end if;
    select kind, greatest(head_commit_at, started_at) into v_kind, v_t
    from delivery_runs where repo = r.repo and run_id = r.run_id;
    perform delivery_change_log('run_job', v_kind, r.repo, r.run_id::text, v_t, v_t);
    return null;
end $$;

create or replace function delivery_session_groups_changed() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    ignored constant text[] := array['updated_at', 'project_key', 'owner', 'parties'];
begin
    if tg_op = 'UPDATE' and (to_jsonb(old) - ignored) is not distinct from (to_jsonb(new) - ignored) then
        return null;
    end if;
    perform delivery_change_log('session_group', null, null, null, null, null);
    return null;
end $$;

alter function delivery_settings_changed() security definer set search_path = pg_catalog, public, pg_temp;

revoke execute on function delivery_mirror_deploy(), delivery_mirror_attribution(), delivery_fill_deploys(integer),
    merge_bot_mirror_mark(), merge_bot_mirror_marker(), merge_window_mirror_queue(), merge_bot_mirror_queue_read(),
    delivery_pull_requests_changed(), delivery_runs_changed(), delivery_run_jobs_changed(),
    delivery_session_groups_changed(), delivery_settings_changed()
from public;

do $$
begin
    if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (repo, kind, judgement, claimed_at, half_cursor_at, half_cursor_id, half_cursor_ordinal)
            on public.merge_bot_marks to dispatch_reader;
    end if;
end
$$;
