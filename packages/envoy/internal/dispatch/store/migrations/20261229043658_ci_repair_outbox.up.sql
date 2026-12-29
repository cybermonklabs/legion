-- 20261229043658_ci_repair_outbox.up.sql
--
-- The CI receipt repair stores here each answer a read is about to publish, before the publish, in a
-- transaction that first locks the row of the read's claim (ci_receipt_repairs). From
-- that commit the answer is published by the read or, where the process stops first, by a later
-- pass (publishOutbox), so a stop between GitHub's answer and the broker's store costs no second
-- GitHub read.
--
-- A row names the claim of its read: its key (raw_stream, stream_epoch, lower(repo), kind,
-- object_id, context, attempt, head_key, as in ci_receipt_repairs), its generation claim_gen and its
-- boundary, the object's head and the receipt's status version (status_at, status_id; null where the
-- receipt names none), and what the answer does to the claim (effect). A covering answer ('keep') and
-- a terminal one ('not_found', 'gone', 'unprocessable', 'too_large') hold the claim for
-- CIRepairStoredAnswerLease (24 hours) from the row's stored_at, written once per generation; 'none'
-- leaves the claim's lease as it is. After the broker stores a terminal answer, the end of reads is
-- recorded (ci_receipt_ends) and the claim of the row's generation released; so it is for a 'keep'
-- answer the hub stored without its body. notification_epoch is the notification stream's
-- incarnation when the pass that stored the row began.
--
-- state: 'pending' until the broker stored the answer, when the row is deleted. Each pass publishes
-- the pending rows whose retry_at has come, those with the fewest failures first, under the message
-- ids they hold, which the notification stream's 72-hour duplicate window keeps to one copy each. A
-- publish that fails adds one to failures and moves retry_at later for each due pending row of its
-- subject. A pending row stored 71 hours or more before, or under another notification stream
-- incarnation, is deleted, and the lease of its claim ends 30 minutes after stored_at at the latest;
-- one of another copy stream incarnation is deleted and its claim released. 'set_aside': the answer
-- does not decode to a message of the row's message_id; no pass publishes or deletes the row, and
-- the lease of its claim ends 30 minutes after stored_at at the latest. Every claim write matches
-- the row's claim_gen.
--
-- The release before this one neither reads nor writes the table, so it serves beside this one while
-- the release rolls (internal/dispatch/store/README.md, "Rolling releases"). Rolling back past this
-- file, first roll back every process of this release, then run the down file: it ends the lease of
-- the claim of each row still stored 30 minutes after stored_at at the latest, so the release before
-- reads the object again, and it drops the table.
create table ci_repair_outbox (
    message_id text primary key,
    subject text not null,
    answer bytea not null,
    raw_stream text not null,
    stream_epoch bigint not null,
    repo text not null,
    head_sha text not null,
    head_key text not null,
    kind text not null,
    object_id bigint not null,
    context text not null,
    attempt bigint not null,
    claim_gen bigint not null check (claim_gen > 0),
    boundary bigint not null,
    status_at timestamptz,
    status_id bigint,
    effect text not null check (effect in ('none', 'keep', 'not_found', 'gone', 'unprocessable', 'too_large')),
    notification_epoch bigint not null,
    stored_at timestamptz not null default clock_timestamp(),
    state text not null default 'pending' check (state in ('pending', 'set_aside')),
    failures bigint not null default 0,
    retry_at timestamptz not null default clock_timestamp()
);

-- dispatch_reader reads every column: none holds a credential. answer is the message the repair
-- publishes on the notification stream, with no check run's output text.
do $$
begin
    if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (message_id, subject, answer, raw_stream, stream_epoch, repo, head_sha, head_key, kind, object_id,
            context, attempt, claim_gen, boundary, status_at, status_id, effect, notification_epoch, stored_at, state,
            failures, retry_at) on public.ci_repair_outbox to dispatch_reader;
    end if;
end
$$;
