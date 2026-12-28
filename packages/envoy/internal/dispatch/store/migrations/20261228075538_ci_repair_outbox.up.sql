-- 20261228075538_ci_repair_outbox.up.sql
--
-- The CI repair stores each answer it is about to publish here, in the transaction that ends its
-- claim's lease (ci_receipt_debts.claimed_at set to 'infinity'), before the publish. A row names
-- the claim it ended: the receipt's object, epoch and copy stream, and claimed_through.
--
-- state: 'pending' until the broker has stored the answer; each pass publishes the pending rows
-- whose retry_at has come, under the message ids they hold, which the notification stream's 72-hour
-- duplicate window keeps to one copy each, so a process that stops after its read's answer is stored
-- here costs no second GitHub read of the object. A publish that fails adds one to failures and
-- moves retry_at later. A pending row stored more than 71 hours before, or before the notification
-- stream's current incarnation, is deleted and its claim given a lease again from stored_at; one of
-- another copy stream incarnation is deleted and its claim released. A row whose answer does not
-- decode becomes 'set_aside', which no pass publishes, and its claim gets a lease from stored_at.
-- 'published' once the broker has stored the answer (answer cleared); 'checked' once the CI intake
-- applied or parked it, or the notification stream held it, 30 minutes or more after stored_at. The
-- row stays while its claim stays at 'infinity' unanswered, so a claim with no row is one whose
-- answer was lost: the pass that finds such a claim, or a published row whose answer the intake did
-- not take and the stream does not hold, releases the claim.
--
-- The release before this one neither reads nor writes the table, so it serves beside this one while
-- the release rolls (internal/dispatch/store/README.md, "Rolling releases"): a row this release
-- stores is published by the next pass of a process of this release. Rolling back past it, first
-- roll back every process of this release, then run the down file: it gives the claim of each row
-- not 'checked' its lease back, so the release before reads the object again once the lease lapses
-- where the stream holds no answer, and it drops the table.
create table ci_repair_outbox (
    message_id text primary key,
    subject text not null,
    answer bytea not null,
    repo text not null,
    head_sha text not null,
    kind text not null,
    object_id bigint not null,
    context text not null,
    attempt bigint not null,
    stream_epoch bigint not null,
    raw_stream text not null,
    claimed_through bigint not null,
    stored_at timestamptz not null default now(),
    state text not null default 'pending' check (state in ('pending', 'set_aside', 'published', 'checked')),
    failures bigint not null default 0,
    retry_at timestamptz not null default now()
);
