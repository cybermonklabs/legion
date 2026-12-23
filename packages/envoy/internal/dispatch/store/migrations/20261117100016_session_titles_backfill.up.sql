-- 20261117100016_session_titles_backfill.up.sql
-- replaces: 20261117100016_session_titles_backfill.up.sql sha256:d75a88ebe5d7a0fe1affd7e02047696701c72ca592da4e29b5a23141e41444b0
-- replaces: 20261117100016_session_titles_backfill.up.sql sha256:9e706c3e9cbc59224300ee571da2f12cb8e9c0114347523c74cf57100a6cf329
--
-- The fill of 20261117100008's session_titles for the events stored before 20261117100015's
-- trigger, as one row: the fill is owed while the row is there, and the row holds how far it has
-- got. This migration writes no session_titles row and reads no other table, so it locks only the
-- table it creates, takes no lock that grows with any table and commits in milliseconds.
--
-- The fill itself is store.FillSessionTitles, which the boot runs in committed batches after the
-- migrations and before the server serves (cmd/dispatch/startup_database.go), as it runs
-- store.FillDocumentSearch for 20261101182501. It is not a migration for that one's reason: a
-- migration is one transaction (store/store.go applyMigrationOnce), the statement would read
-- every session's events, events being the largest table a deployment holds, and 20261117100015's
-- trigger is live by then, so a write of a session the statement had already written would wait
-- at its commit for the whole statement while holding its owner's row, and every other write on
-- that owner would queue behind it. A committed batch holds such a key for one batch instead.
-- It is no step an operator runs by hand either: it is a release pass, which `envoy-dispatch
-- migrate` runs where the deployment runs that step (DISPATCH_MIGRATE_STEP on) and each process
-- runs at boot otherwise, before the release serves (cmd/dispatch/release_passes.go). This release
-- names sessions from session_titles alone (delivery.ResolveSessionTitles), so a process serving
-- before the fill would name every session stored before it by its id.
--
-- session_id is the keyset cursor: the highest session id the pass has covered, in the order
-- events_session_actor_created_at_idx keys them, and '' before its first batch, which sorts
-- below every id a session carries. The row is the work, not a mark beside it: the pass deletes
-- it when a batch finds no session above the cursor, so a boot after the pass has finished reads
-- an empty table and stops, and a database emptied of its rows, this table's one row included,
-- owes no fill. The e2e suite's reset empties session_titles and events but keeps this table
-- (packages/dispatch/e2e/reset.ts, keptFillOwed), so a fill still owed runs, at the next boot,
-- over the emptied events and deletes the row. The singleton primary key keeps it one row, as
-- 20261101182501's does.
--
-- Boot runs `store.FillSessionTitles` after `store.FillDocumentSearch`.
-- replaces: 20261117100016_session_titles_backfill.up.sql sha256:359e4c142db455a1cc4b1fc5879018f6210f68a39c787ac69f424a18687d3fea
-- replaces: 20261117100016_session_titles_backfill.up.sql sha256:107e1c15b5c4ad8dd9ff0a36e3d07948142d5c4459ba0bf1f58c8f5d5c99e7c8
-- replaces: 20261117100016_session_titles_backfill.up.sql sha256:ca5ba8caaa69a3183d2374747b2d4d5254ed28b579a1aae69675cba14a8eb27f
--
-- Production used two replicas under `strategy: RollingUpdate` for this release. A new pod listens
-- only after migrating and filling, so the old pods serve during that work. The old build read
-- titles from `events`; the new trigger stores the titles its events carry. A failed fill logs
-- `slog.Error`, exits 1, and stops the rollout with the old pods serving.
--
-- Each batch takes the next `store.SessionTitlesFillBatch` (1,000) sessions above the cursor and
-- writes the newest title under the trigger's own guard: a row it wrote in the meantime is never
-- replaced by an older one. The batch moves the cursor and commits.
--
-- At this release's first boot, a process serves only after the migrations and the fill finish.
-- `packages/envoy/scripts/session-titles-scale.sh` times the four migrations and the fill on at
-- least 1.5 million titled session events. The run used more than 1.25 times
-- production's newest event id on 2026-11-24 and finished within 60 s, leaving the rest of the
-- Compose deployer's 90 s health wait for the rest of boot.

create table session_titles_backfill (
  singleton boolean primary key default true check (singleton),
  session_id text not null default ''
);
insert into session_titles_backfill default values;
