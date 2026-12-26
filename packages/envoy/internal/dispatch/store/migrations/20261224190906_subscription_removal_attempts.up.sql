-- Each pending follow removal's attempts, beside its subscription.remove_requested in events, which
-- is append-only: when an attempt first answered, when the latest attempt began, and whether the
-- overdue counter (envoy_dispatch_follow_removals_overdue_total) has counted the removal. One row for
-- each pending record, keyed by the record's event id. Every attempt, a request's and the maintenance
-- sweep's, at either value of the native removal step, upserts its row before its first call,
-- keeping first_answered_at; the transaction that ends the record deletes it. The sweep takes the
-- records with no row first, those an older build committed among them, then the oldest
-- last_tried_at, and counts a removal once, after its own attempt in the first pass one sweep
-- interval after its first answer, by setting overdue_counted in one update that only a row not yet
-- counted matches, so no process counts it twice.
--
-- No foreign key names events: a record's row is written and deleted beside the record's own
-- events, and the events of a deleted test database go with it.
--
-- The release before this one reads and writes nothing of the table, so it rolls beside this one,
-- and a rollback of the image needs no down migration.
--
-- Locks: every lock it takes is on the table it creates, which no transaction of the release
-- before reads or writes, so it waits for no other session.
create table subscription_removal_attempts (
    request_event_id bigint primary key,
    first_answered_at timestamptz not null,
    last_tried_at timestamptz not null,
    overdue_counted boolean not null default false
);
