-- Recovery is only for a prefix the intake proves lost. Leave the CI facts, receipt claims,
-- and original per-head view intact; none of them depend on the scheduling frontier.
do $$
declare
    t text;
begin
    foreach t in array array['ci_check_runs', 'ci_check_suites', 'ci_workflow_runs', 'ci_workflow_jobs',
        'ci_commit_statuses', 'pull_request_heads', 'pull_request_former_heads'] loop
        execute format('drop trigger if exists ci_repair_frontier_insert on %I', t);
        execute format('drop trigger if exists ci_repair_frontier_update on %I', t);
        execute format('drop trigger if exists ci_repair_frontier_delete on %I', t);
    end loop;
end
$$;

drop function if exists ci_repair_frontier_mark();
drop function if exists ci_repair_frontier_refresh(integer, timestamptz);
drop function if exists ci_repair_frontier_configure(bigint, bigint, bigint, bigint, timestamptz);
drop function if exists ci_repair_frontier_counts(timestamptz, timestamptz, timestamptz);
do $$
begin
    if to_regclass('ci_repair_frontier') is not null then
        execute 'drop function if exists ci_repair_frontier_object_wins(ci_repair_frontier, timestamptz, timestamptz, timestamptz)';
        execute 'drop function if exists ci_repair_frontier_eligible(ci_repair_frontier, timestamptz, timestamptz, timestamptz)';
    end if;
end
$$;
drop function if exists ci_repair_frontier_head_ready(text, text);
drop function if exists ci_repair_frontier_member(integer, text, text);
drop function if exists ci_repair_frontier_due(integer, timestamptz, timestamptz, bigint, bigint, bigint, bigint);
drop function if exists ci_repair_frontier_project(text[], text[]);
drop table if exists ci_repair_frontier_waits;
drop table if exists ci_repair_frontier;
drop table if exists ci_repair_frontier_refreshed;
drop table if exists ci_repair_dirty;

-- One cursor per proven prefix, not per delivered event. Keep it open for late
-- receipts even when one scan has reached its end.
create table ci_loss_recovery (
    id bigint generated always as identity primary key,
    stream_epoch bigint not null,
    first_seq bigint not null,
    last_seq bigint not null,
    retained_through bigint not null,
    earliest_at timestamptz not null,
    observed_at timestamptz not null,
    checked_at timestamptz not null default '-infinity',
    phase text not null check (phase in ('waiting', 'ready', 'finished', 'unknown')),
    after_raw bigint not null default 0,
    after_receipt bigint not null default 0,
    after_guid text not null default '',
    unknown_reason text not null default '',
    check (first_seq > 0 and last_seq >= first_seq and retained_through >= last_seq),
    unique (stream_epoch, first_seq, last_seq)
);
create index ci_loss_recovery_open on ci_loss_recovery (checked_at, id) where phase in ('waiting', 'ready');

-- Receipt sequence is metadata on the existing insert, not a second per-event write.
-- Only recovery marks a row checked, and only if its current state makes it ineligible.
alter table ci_receipt_debts add column receipt_seq bigint;
alter table ci_receipt_debts add column recovery_checked boolean not null default false;
drop index if exists ci_receipt_debts_due;
create index ci_receipt_debts_loss_scan on ci_receipt_debts
    (stream_epoch, raw_seq, (coalesce(receipt_seq, 0)), delivery_guid)
    where raw_seq > claimed_through and raw_seq > answered_through and not recovery_checked;

-- Only attempted recovery objects enter this index. Normal receipt inserts
-- do not probe it or add an index entry.
create index ci_receipt_debts_claimed_object on ci_receipt_debts
    (stream_epoch, repo, kind, object_id, context, attempt, claimed_through)
    where claimed_through > 0;
