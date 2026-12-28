-- 20261228075538_ci_repair_outbox.up.sql
--
-- The CI repair stores each answer it is about to publish here, in the transaction that ends its
-- claim's lease (ci_receipt_debts.claimed_at set to 'infinity'), before the publish, and deletes the row once
-- the broker has stored the answer. Each pass first publishes the rows it finds, under the message
-- ids they hold, which the notification stream's 72-hour duplicate window keeps to one copy each. So
-- a process that stops after its read's answer is stored here, before or after the broker stores it,
-- costs no second GitHub read of the object. A row names the claim it ended: the receipt's object,
-- epoch and copy stream, and claimed_through.
--
-- The release before this one neither reads nor writes the table, so it serves beside this one while
-- the release rolls (internal/dispatch/store/README.md, "Rolling releases"): a row this release
-- stores is published by the next pass of a process of this release. Rolling back past it, run the
-- down file first: it gives each row's claim back its lease, so the release before reads the object
-- again once the lease lapses, and it drops the table.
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
    stored_at timestamptz not null default now()
);
