-- 20261223055238_ci_lane_controls.up.sql
--
-- The CI lane's activations and suspensions, the backfill reads that covered a head after an
-- activation, and the GitHub source times the activation rule reads (INFRA-7179 spec v26). Only
-- the CI-lane intake writes these tables and columns (internal/dispatch/cievents, from
-- internal/dispatch/delivery's CI-lane intake), the controls from the operator's lane control
-- messages (contracts.CILaneControl, published by `envoy-dispatch ci-lane`).
--
-- ci_lane_controls: one row each control the intake applied, in generation order; the latest row
-- is the lane's state. Until a row of op `activate` exists, and while the latest row's op is
-- `suspend`, the record reads no head whole.
--   generation           the control's generation: the previous row's plus one, from 1.
--   op                   `activate` or `suspend`; an activation follows no row or a suspension, a
--                        suspension follows an activation (cievents.LaneControlHandler checks it).
--   id                   the operator's fresh id of the control, never used by another row.
--   digest               the SHA-256 of the control's canonical JSON (contracts.CILaneControl):
--                        a repeat of the same generation applies only with the same digest, and
--                        leaves this row as it is.
--   recorded_at          the database's clock (clock_timestamp()) when the intake wrote the row:
--                        the activation's time. A stored fact proves it was made after the
--                        activation only where GitHub's source time for it is more than 5 minutes
--                        after this.
--   stream_epoch, stream_seq
--                        the control message's own stream position. A backfill read covers a head
--                        after an activation only where its boundary is at or after this, epoch
--                        first.
--   delivery             the control message's id (contracts.CILaneControl.MessageID).
--   control              the control's canonical JSON: the operator's evidence.
--
-- ci_lane_covers: each head a complete backfill read made after an activation covered (the
-- backfill's lane_start_cover answer). A head whose stored facts include one GitHub made before the
-- latest activation reads not whole until a cover of that activation.
--   generation           the activation the read began after.
--   repo                 the repository, owner/name, lower case (the intake writes lower(repo)).
--   head_sha             the commit.
--   covered_at, covered_delivery
--                        the publish time and message id of the cover answer.
--
-- ci_lane_head_holds: each head held as a whole after an activation by evidence a later fact would
-- otherwise hide: the intake writes a row when it replaces a head's stored newest status whose
-- GitHub created_at is not more than 5 minutes after the latest activation's time, or unknown, in
-- the transaction of that replacement. An older status that decides nothing (the stored newest is
-- newer) writes none. One row per activation and head; only a cover of that activation
-- (ci_lane_covers) ends the hold.
--   generation           the activation.
--   repo, head_sha       the head, the repository lower case.
--   held_at              the database's clock at the write.
--   cause_kind, cause_delivery
--                        the kind and message id of the message whose apply wrote the row.
--
-- ci_check_runs.check_suite_created_at: GitHub's created_at of the run's check suite, from the
-- run's own delivery (check_run.check_suite.created_at), never the run's started_at, which the App
-- that creates the run may set. ci_check_suites.created_at: the suite's GitHub created_at. Each is
-- null where no message carried it, which reads as made before the activation.
--
-- New tables and new nullable columns: nothing existing is read, locked or rewritten, and the
-- release before this one neither reads nor writes them, so it rolls beside this one
-- (internal/dispatch/store/README.md, "Rolling releases"). Its down file drops them; the release
-- before reads none of their facts.
create table ci_lane_controls (
    generation bigint primary key,
    op text not null,
    id text not null unique,
    digest text not null,
    recorded_at timestamptz not null,
    stream_epoch bigint not null,
    stream_seq bigint not null,
    delivery text not null,
    backfill_completed_at timestamptz,
    serving boolean not null default false,
    control jsonb not null
);

create view ci_lane_serving as
    select coalesce((select op = 'activate' and serving and backfill_completed_at is not null
        from ci_lane_controls order by generation desc limit 1), false) as serving;

create table ci_lane_covers (
    generation bigint not null references ci_lane_controls (generation),
    repo text not null,
    head_sha text not null,
    covered_at timestamptz not null,
    covered_delivery text not null,
    primary key (generation, repo, head_sha)
);

create table ci_lane_head_holds (
    generation bigint not null references ci_lane_controls (generation),
    repo text not null,
    head_sha text not null,
    held_at timestamptz not null,
    cause_kind text not null,
    cause_delivery text not null,
    primary key (generation, repo, head_sha)
);

alter table ci_check_runs add column check_suite_created_at timestamptz;

alter table ci_check_suites add column created_at timestamptz;

-- Older Dispatch releases keep decoding pull_request_window_checks as listener settlements.
-- Keep event projections apart so neither a rolling release nor a rollback changes that format.
create table pull_request_event_window_checks (
    repo text not null,
    number integer not null,
    head_sha text not null,
    settlement jsonb not null,
    failed_checks text[] not null,
    unread boolean not null default false,
    updated_at timestamptz not null default now(),
    version bigint,
    primary key (repo, number, head_sha)
);

create view pull_request_serving_window_checks as
    select c.repo, c.number, c.head_sha, c.settlement, c.unread, c.updated_at, c.failed_checks
    from pull_request_window_checks c cross join ci_lane_serving mode where not mode.serving
    union all
    select c.repo, c.number, c.head_sha, c.settlement, c.unread, c.updated_at, c.failed_checks
    from pull_request_event_window_checks c cross join ci_lane_serving mode
    where mode.serving and not exists (
        select from ci_event_positions p where p.durable = 'dispatch-ci' and p.worker = 0
        and p.stream_epoch > coalesce((c.settlement ->> 'stream_epoch')::bigint, 0)
    );

create trigger pull_request_event_window_checks_version before insert or update on pull_request_event_window_checks
    for each row execute function pull_request_window_checks_version();
create trigger merge_window_notify_insert after insert on pull_request_event_window_checks
    referencing new table as changed for each statement execute function merge_window_notify();
create trigger merge_window_notify_update after update on pull_request_event_window_checks
    referencing new table as changed for each statement execute function merge_window_notify();
create trigger merge_window_notify_delete after delete on pull_request_event_window_checks
    referencing old table as changed for each statement execute function merge_window_notify();

create function pull_request_event_window_checks_cause() returns trigger language plpgsql as $$
begin
    perform from pull_request_window_facts where repo = new.repo and number = new.number for update;
    update pull_request_window_facts f set unread_causes = f.unread_causes - ('event-checks@' || new.head_sha)
    where f.repo = new.repo and f.number = new.number and f.unread_causes ? ('event-checks@' || new.head_sha);
    return null;
end;
$$;

create constraint trigger pull_request_event_window_checks_cause_insert after insert on pull_request_event_window_checks
    deferrable initially deferred
    for each row when (not new.unread) execute function pull_request_event_window_checks_cause();
create constraint trigger pull_request_event_window_checks_cause_update after update of unread on pull_request_event_window_checks
    deferrable initially deferred
    for each row when (not new.unread) execute function pull_request_event_window_checks_cause();
