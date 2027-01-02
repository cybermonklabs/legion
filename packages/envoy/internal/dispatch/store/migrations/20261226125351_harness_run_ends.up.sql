alter table harness_runs
    add column definition_body text,
    add column prompt_inputs jsonb not null default '{}'::jsonb,
    add column applied_edited_at timestamptz,
    add column end_state text check (end_state in ('pending', 'confirmed')),
    add column end_request_seq bigint,
    add column end_completed_seq bigint,
    add column ended_at timestamptz,
    add column end_reason text,
    add column end_retry_at timestamptz;

create index harness_runs_end_retry on harness_runs (end_retry_at, id) where end_state = 'pending';

create function record_harness_run_end(target uuid, reason text) returns void language plpgsql as $$
begin
    update harness_runs set state = 'ended', end_state = 'pending',
        ended_at = clock_timestamp(), end_retry_at = clock_timestamp(), end_reason = reason
        where id = target and end_state is null;
    if found then
        delete from harness_run_attempts where run_id = target;
    end if;
end
$$;

-- The deferred hook runs after the result tool records its result, but before
-- PostgreSQL commits the terminal feature write and its request key.
create function queue_finished_harness_definition() returns trigger language plpgsql as $$
begin
    perform record_harness_run_end(new.id, case when new.failure is null then 'defined' else 'definition_failed' end);
    return null;
end
$$;

create constraint trigger definitions_queue_harness_end after update on definitions
    deferrable initially deferred for each row
    when (old.finished_at is null and new.finished_at is not null)
    execute function queue_finished_harness_definition();

create function queue_finished_harness_rewrite() returns trigger language plpgsql as $$
begin
    if tg_op = 'DELETE' then
        perform record_harness_run_end(old.run, 'rewrite_removed');
    elsif old.run <> new.run then
        perform record_harness_run_end(old.run, 'rewrite_replaced');
    elsif new.state = 'failed' and old.state <> 'failed' then
        perform record_harness_run_end(old.run, 'rewrite_failed');
    elsif new.refined_at is not null and old.refined_at is null then
        perform record_harness_run_end(old.run, 'rewrite_refined');
    elsif new.state = 'rewritten' and old.state <> 'rewritten' and exists (
        select 1 from harness_runs where id = old.run and rewrite_basis ->> 'EndAfterApply' = 'true'
    ) then
        perform record_harness_run_end(old.run, 'rewritten');
    end if;
    return null;
end
$$;

create constraint trigger ask_rewrites_queue_harness_end after update on ask_rewrites
    deferrable initially deferred for each row
    when (old.run <> new.run or old.state <> new.state or old.refined_at is distinct from new.refined_at)
    execute function queue_finished_harness_rewrite();

create constraint trigger ask_rewrites_queue_deleted_harness_end after delete on ask_rewrites
    deferrable initially deferred for each row execute function queue_finished_harness_rewrite();

create function queue_closed_ask_harness_end() returns trigger language plpgsql as $$
begin
    perform record_harness_run_end(run, 'ask_closed') from ask_rewrites where ask_id = new.id;
    return null;
end
$$;

create constraint trigger asks_queue_harness_end after update on asks
    deferrable initially deferred for each row when (old.state = 'open' and new.state <> 'open')
    execute function queue_closed_ask_harness_end();
