-- 20261219054623_ci_check_runs.up.sql
--
-- Dispatch's CI record of check runs, and the CI-lane intake's own state (INFRA-3663, plan
-- plan-ci-from-events v11, W2-E1). Only the CI-lane intake writes these tables
-- (internal/dispatch/cievents, internal/dispatch/delivery's CI-lane intake), from the GitHub
-- deliveries the listener publishes on the CI lane and the repair and backfill answers Dispatch
-- publishes there. Every stream sequence is kept beside its stream epoch, the stream's created time
-- in microseconds since the Unix epoch (bus.StreamEpoch), and pairs compare epoch first, so a stream
-- created again never reads as one whose sequences went back.
--
-- ci_check_runs: one row per check run, keyed by GitHub's check-run id.
--   check_run_id         GitHub's id of the run.
--   repository_id        GitHub's id of the run's repository, 0 where no delivery has named it yet
--                        (a run first stored from a marker or a repair answer). A rename changes
--                        repo and keeps this, so a reader matches a head by lower(repo) or by it.
--   repo                 the repository, owner/name, as the message that inserted the row spelled
--                        it. Every reader compares it without case.
--   head_sha             the run's head commit.
--   name, app_id, app_slug, check_suite_id, status, conclusion, started_at, completed_at,
--   html_url             GitHub's fields of the run, as the newest state by cievidence.CompareRun
--                        holds them; '' and 0 where GitHub sent null or the row has not been told.
--   output_title, output_summary
--                        the run's output title and summary, cut together to 2,000 characters
--                        (cievidence.CutOutput).
--   output_digest        hex SHA-256 of GitHub's whole output (title, summary, text,
--                        annotations_count) before the cut, so a repair can tell whether a run's
--                        output changed without reading GitHub; null where the body was left out (a
--                        marker) or the row was never told the output, and a null equals nothing.
--   external_id          GitHub's external_id of the run, '' where none was sent; a writer finds a
--                        run it created by it when the create's response was lost.
--   unresolved           two completed states of the run differ and no read answer has settled
--                        them; unresolved_at is the publish time of the message that unsettled it.
--   body_omitted         the lane carried a delivery of the run as a marker, its body left out,
--                        and no read answer since has read the run.
--   gone                 GitHub answered 404 or 410 to a read of the run itself; a delivery of the
--                        run or a 200 answer to a read of it clears it.
--   first_stored_at      the publish time of the lane message that inserted the row, of any source.
--   first_delivery_at, last_delivery_at
--                        the publish times of the first and the newest GitHub delivery of the run;
--                        a repair or backfill answer moves neither.
--   last_message_at      the publish time of the newest lane message of the run, of any source.
--   read_at, read_status, read_phase
--                        the read time, GitHub's HTTP status (0 for an answer the intake parked)
--                        and the phase (object or token) of the newest repair answer of the run.
--   read_boundary, read_boundary_epoch, read_boundary_at
--                        the run's read point: the boundary (the stream's last sequence and epoch
--                        when the read began) and the read time of the newest read answer that took
--                        the run's state or found it equal, null until one does. A read with no body
--                        moves read_at alone.
--   stream_seq, stream_epoch
--                        the stream position at which the run's state was last observed: the
--                        position of the newest delivery that gave or confirmed it (a replay keeps
--                        the parked message's own), or the boundary of the read answer it was taken
--                        from; a marker's position while the run is body_omitted.
--   delivery             the claim of the message that set that position: a delivery's
--                        X-GitHub-Delivery, a repair answer's message id.
--
-- ci_event_positions: the intake's position on each durable, one row per worker.
-- ci_event_projections: the version of each kind's handler whose Rederive has run.
-- ci_event_parked: each lane message the intake could not apply, payload kept: undecodable, no
--   handler in this build, or poison (with the error text). no_handler rows wait for not_before.
-- ci_event_gaps: detected or operator-recorded intervals in which uncommitted copies may have left
--   the stream; sequence bounds are a marker when the number of lost messages is unknown.
--
-- New tables and their indexes: nothing existing is read, locked or rewritten, and the release
-- before this one neither reads nor writes them, so it rolls beside this one (cmd/dispatch/README.md,
-- "Database migrations"). Rolling back past it is an image rollback alone: an earlier build ignores
-- the tables.
create table ci_check_runs (
    check_run_id bigint primary key,
    repository_id bigint not null,
    repo text not null,
    head_sha text not null,
    name text not null,
    app_id bigint not null,
    app_slug text not null,
    check_suite_id bigint not null,
    status text not null,
    conclusion text not null default '',
    started_at timestamptz,
    completed_at timestamptz,
    html_url text not null,
    output_title text not null default '',
    output_summary text not null default '',
    output_digest text,
    external_id text not null default '',
    unresolved boolean not null default false,
    unresolved_at timestamptz,
    body_omitted boolean not null default false,
    gone boolean not null default false,
    first_stored_at timestamptz not null,
    first_delivery_at timestamptz,
    last_delivery_at timestamptz,
    last_message_at timestamptz not null,
    read_at timestamptz,
    -- read_status holds an HTTP status, which integer holds.
    -- squawk-ignore prefer-bigint-over-int
    read_status integer,
    read_phase text,
    read_boundary bigint,
    read_boundary_epoch bigint,
    read_boundary_at timestamptz,
    stream_seq bigint not null,
    stream_epoch bigint not null,
    delivery text not null
);

create index ci_check_runs_head on ci_check_runs (lower(repo), head_sha);

-- The reader's second arm: a head's rows under the repository id another spelling of the repository
-- names, so a renamed repository's rows stay one head (cievents.Read).
create index ci_check_runs_repository_head on ci_check_runs (repository_id, head_sha);

create index ci_check_runs_suite_name on ci_check_runs (check_suite_id, name);

create index ci_check_runs_open on ci_check_runs (lower(repo), head_sha)
    where status <> 'completed' or unresolved or body_omitted;

create table ci_event_positions (
    durable text not null,
    -- worker numbers the intake's workers, 0 to 3, which smallint holds.
    -- squawk-ignore prefer-bigint-over-smallint
    worker smallint not null default 0,
    last_applied_seq bigint not null,
    last_applied_published_at timestamptz not null,
    last_commit_at timestamptz not null,
    oldest_open_published_at timestamptz,
    fetched_published_at timestamptz,
    fetched_seq bigint,
    stream_epoch bigint,
    consumer_created bigint,
    behind_since timestamptz,
    primary key (durable, worker)
);

create table ci_event_projections (
    kind text primary key,
    -- version numbers a handler's projection, which integer holds.
    -- squawk-ignore prefer-bigint-over-int
    version integer not null,
    applied_at timestamptz not null default now()
);

create table ci_event_parked (
    stream_epoch bigint not null,
    stream_seq bigint not null,
    kind text not null,
    subject text not null,
    delivery text not null,
    reason text not null check (reason in ('undecodable', 'no_handler', 'poison')),
    error text not null default '',
    payload text not null,
    published_at timestamptz not null,
    parked_at timestamptz not null default now(),
    not_before timestamptz not null default now(),
    -- attempts counts a parked row's replays, at most 25, which integer holds.
    -- squawk-ignore prefer-bigint-over-int
    attempts integer not null default 0,
    primary key (stream_epoch, stream_seq)
);

-- The intake's check after each fetch (cievents.Replayer.Due) reads two indexes alone, a probe of each
-- per handled kind: this one gives the kind's earliest not_before (min, one entry), whether a row of
-- it is due; ci_event_parked_retried gives the most attempts of its retried rows (max, one entry),
-- its retry gauge. Neither reads a row per parked message, whatever the backlog.
create index ci_event_parked_due on ci_event_parked (kind, not_before, stream_epoch, stream_seq)
    where reason = 'no_handler';
create index ci_event_parked_retried on ci_event_parked (kind, attempts)
    where reason = 'no_handler' and attempts > 0;
-- The intake's duplicate check for a kind this build parks (cievents.alreadyApplied): a copy of a
-- parked delivery under a newer stream sequence finds its row here and is not parked twice.
create index ci_event_parked_delivery on ci_event_parked (delivery);

create table ci_event_gaps (
    id bigint generated always as identity primary key,
    stream_epoch bigint not null,
    first_seq bigint not null,
    last_seq bigint not null,
    gap_from timestamptz not null,
    gap_to timestamptz not null,
    detected_at timestamptz not null default now(),
    closed_at timestamptz,
    -- When the intake counted the row in envoy_dispatch_ci_intake_gap_messages_total, whoever wrote it.
    counted_at timestamptz
);
create index ci_event_gaps_open on ci_event_gaps (stream_epoch, closed_at);
create index ci_event_gaps_uncounted on ci_event_gaps (id) where counted_at is null;

-- A held claim pending its holder's acknowledgement (cievents.applyHandlers): written with the claim
-- in the batch's transaction when a handler holds a message, deleted when the work acknowledges it or
-- hands it back. A copy the server delivers again while the row stands is live work, not a
-- duplicate, so held work a stop or a crash cut off runs again.
create table ci_event_held (
    delivery_id text not null,
    effect text not null,
    held_at timestamptz not null default now(),
    primary key (delivery_id, effect)
);
