-- New brokers mark dependency sources in the source event's transaction, before publication.
-- A restart preserves this evidence; an older event is never enrolled from an empty receipt set.
-- Every foreign pair records legacy or target identity before sending, so a visibility change
-- cannot replace a readable wake whose completion was lost with another event's receipt.
-- Target reconciliation work is appended through the broker and associated in one transaction.
-- Pending target payloads shield that work from older publishers.
-- These tables allocate no event ID, rewrite no existing event and grant no dispatch_reader access.
-- Event foreign keys clear obsolete identities with a log reset; bus retention does not remove them.
-- Older builds ignore both tables; activation separately excludes old writers and publishers.
create table outbox_task_wake_sources (
    event_id bigint primary key references events (id) on delete cascade check (event_id > 0)
);

create table outbox_task_reconciliations (
    source_event_id bigint not null references events (id) on delete cascade check (source_event_id > 0),
    target_issue text not null,
    target_event_id bigint unique references events (id) on delete cascade check (target_event_id > 0),
    legacy_subject text,
    primary key (source_event_id, target_issue),
    check ((target_event_id is not null) <> (legacy_subject is not null)),
    check (legacy_subject is null or legacy_subject <> '')
);

create index outbox_task_reconciliations_target on outbox_task_reconciliations (target_issue, target_event_id)
    where target_event_id is not null;
