-- 20261228075538_ci_repair_outbox.up.sql
--
-- The CI repair stores each answer it is about to publish here, in the transaction that ends its
-- claim's lease (ci_receipt_debts.claimed_at set to 'infinity'), before the publish. A row names
-- the claim it ended: the receipt's object, epoch and copy stream, and claimed_through. It also
-- names the notification stream's incarnation (its creation time in microseconds) when the pass
-- that stored it began: notification_epoch.
--
-- state: 'pending' until the broker has stored the answer. Each pass publishes the pending rows
-- whose retry_at has come, those with the fewest failures first, under the message ids they hold,
-- which the notification stream's 72-hour duplicate window keeps to one copy each, so a process
-- that stops after its read's answer is stored here costs no second GitHub read of the object. A
-- publish that fails adds one to failures and moves retry_at later for each pending row of its
-- subject whose retry_at has come. A pending row stored 71 hours or more before, or under another
-- notification stream incarnation, is deleted and its claim given a lease again from stored_at; one
-- of another copy stream incarnation is deleted and its claim released. A row whose answer does not
-- decode becomes 'set_aside', which no pass publishes or deletes, and its claim gets a lease from
-- stored_at.
-- 'published' once the broker has stored the answer (answer cleared): retry_at is then when a pass
-- next looks for the answer on the notification stream, 30 minutes on, and where the stream does
-- not hold it the claim is released and the row deleted. 'checked' once the CI intake applied or
-- parked the row's message. A published or checked row is deleted once its claim no longer stands
-- at 'infinity' unanswered, so a claim at 'infinity' with no row but a set-aside one is one whose
-- answer may be lost: the pass that finds one looks for its answer on the stream, records a
-- published row where the stream holds it, and otherwise releases the claim.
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
    notification_epoch bigint not null,
    stored_at timestamptz not null default now(),
    state text not null default 'pending' check (state in ('pending', 'set_aside', 'published', 'checked')),
    failures bigint not null default 0,
    retry_at timestamptz not null default now()
);

-- dispatch_reader reads every column: none holds a credential. answer is the message the repair
-- publishes on the notification stream, with no check run's output text.
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (message_id, subject, answer, repo, head_sha, kind, object_id, context, attempt,
      stream_epoch, raw_stream, claimed_through, notification_epoch, stored_at, state, failures,
      retry_at) on public.ci_repair_outbox to dispatch_reader;
  end if;
end
$$;
