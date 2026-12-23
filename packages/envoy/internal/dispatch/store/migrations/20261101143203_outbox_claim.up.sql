-- replaces: 20261101143203_outbox_claim.up.sql sha256:811ce7807b8286f945e6e1defffd8772c8322fa7fbfb5e067dedcbf4b2fbaf99
--
-- The outbox reads its batch through three partial indexes and writes an event once,
-- when it records what the event came to (outbox.readBatch, outbox.recordBatch). One process
-- publishes at a time (the dispatch-outbox hold, migration 20261101143201_duty_holds), so no row
-- is claimed any more: next_attempt_at is a back-off or a hold-back. A held-back event falls due
-- when the earliest earlier event of its owner that it waits on does, and, while a copy of it
-- waits on a mention still being sent, at most mentionPendingDelay after its record (outbox's
-- holdBack and settleEvent).
--
-- Every predicate spells "not a pending subscription command" the one way the outbox's queries
-- spell it, (payload ->> 'pending') is distinct from 'true', because Postgres uses a partial index
-- only for a query whose own clauses prove the index's predicate, and it proves an expression
-- like this one only from the same expression. A pending command (api/subscribers.go) is never
-- published, so none of these indexes holds one.
--
-- events_outbox_fresh: the unpublished events with no back-off or hold-back set, in id order: the
-- events never tried and the events released to be tried again at once.
-- events_outbox_retry: the unpublished events with a back-off or a hold-back set, by when it
-- falls due.
-- events_outbox_owner: each owner's unpublished events in id order, the owner being the issue,
-- the document or the project an event belongs to, as the outbox orders their sends.
--
-- publish_error is why the event's last attempt failed, and is cleared when it is published.
--
-- events_unpublished (0003) and events_unpublished_ready (0020) were read by the per-row claim
-- alone, and held every pending command for good; nothing reads them now.
--
-- The migration runs in one transaction, so every lock it takes is held until it commits. The
-- three index builds come first: each reads every row of events under SHARE, which holds writes
-- to events while it runs (no `concurrently`) and lets reads go on. The column and the two drops
-- come last, because each takes ACCESS EXCLUSIVE on events, which holds reads too: reads of
-- events wait only for those last statements, which rewrite no row, and for the commit. The
-- release before this one reads neither the new column nor the new indexes, and its claim, which
-- read the two dropped indexes, still runs without them, at a cost: its predicate
-- coalesce(payload ->> 'pending', 'false') <> 'true' proves none of these indexes' predicates, so
-- each of its scans reads all of events in a sequential scan (125 ms on 1,000,000 rows, against
-- 3.4 ms through events_unpublished). It paid that while it served beside this release in a
-- rolling update, one more reason this release was deployed with `strategy: Recreate` (below).
-- The store's README (`internal/dispatch/store/README.md`, "Rolling releases") holds the rolling
-- rule; it names `0113`, `0117` and `20261111210103`, not this migration, as the migrations with
-- stop-the-world upgrade requirements.
--
-- The three index keys are `(id)`, `(next_attempt_at, id)`, and `(coalesce(issue_key,
-- artifact_id::text, project_key), id)`, respectively. None holds a published event.
-- `events.publish_error` is nullable text with no default. The release's measured claim scans on
-- Postgres 17, with the last 100 of 1,000,000 events unpublished, visited all 19,231 pages without
-- the old index. A rollback to that release paid the same full-scan cost. On Postgres 17 with two
-- cores, the three builds took 1.1 s on 1,000,000 rows and 7.2 s on 5,000,000.
-- The migration refuses and rewrites no row and locks events.
-- replaces: 20261101143203_outbox_claim.up.sql sha256:b5f56bb4223e4f326c00e9e8979a3183f22aa846ef7394ec2b70f3863cbd9550
-- replaces: 20261101143203_outbox_claim.up.sql sha256:485dca3ce0c7a895ab1d0e324bb7fb6e6498364b1ef93cbcf291c300b0be6bde
--
-- From the release that shipped `20261101143203_outbox_claim`, an unpublished event holds back its
-- owner's later events from each destination it has not reached. The events whose handling
-- changed at deploy were the unpublished events that were not pending subscription commands; to
-- count them by attempt before the deploy, run:
--
--     select attempt_count, count(*) from events
--     where published_at is null and (payload ->> 'pending') is distinct from 'true'
--     group by attempt_count order by attempt_count;
--
-- The earlier release took no publisher hold and still claimed and published batches of its own.
-- This release treated those one-minute claims as back-offs, so in a rolling update both could
-- publish an issue's events out of order and both could send the same event. The former was already
-- possible between two earlier processes. JetStream's message ID (`Nats-Msg-Id`) or the receiver's
-- dedupe dropped the second copy where its dedupe still covered it. To avoid both and the older
-- release's whole-table claim scans, deployments replaced the server rather than rolling it for
-- this one release (`strategy: Recreate`).
create index events_outbox_fresh on events (id)
  where published_at is null and next_attempt_at is null and (payload ->> 'pending') is distinct from 'true';

create index events_outbox_retry on events (next_attempt_at, id)
  where published_at is null and next_attempt_at is not null and (payload ->> 'pending') is distinct from 'true';

create index events_outbox_owner on events (coalesce(issue_key, artifact_id::text, project_key), id)
  where published_at is null and (payload ->> 'pending') is distinct from 'true';

alter table events add column publish_error text;

drop index events_unpublished;
drop index events_unpublished_ready;
