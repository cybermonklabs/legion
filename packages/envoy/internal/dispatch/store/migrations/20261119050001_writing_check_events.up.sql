-- replaces: 20261119050001_writing_check_events.up.sql sha256:1eb2e859cf123bb58950d762120973f955280fe7bc1d7735478cb7fbc0e5939c
-- 20261119050001_writing_check_events.up.sql — one row for each writing-check or Rewrite event.
--
-- This table holds the outcomes of the writing check and reviewer work, and of each
-- Rewrite a person asks for (`rewrite_requested`). At this head, Dispatch writes only
-- `rewrite_requested` rows (when a person requests a Rewrite of an ask, through
-- store.InsertWritingCheckEvent); the other outcome values in the check constraint are reserved
-- for writing-check and automated-reviewer outcomes (findings, clean, writer/upload exemptions,
-- held, passed, edited, posted_as_written, rewrite_posted, posted_unreviewed, reviewed_after).
--
-- The server inserts a row outside the request's own transaction, so a failed insert is logged
-- and never fails the request, and a request that rolls back keeps its row. No sweep removes
-- rows from this table at this head.
--
-- token_id is the personal token row a write was made with, where there is one. rules and fields
-- are the rule ids a write broke and the request fields they stand in, for a row with findings.
-- project is the project of the text's issue or document, null where none is recorded. write_id
-- links rows that record the same write, null on a row that is its write's only one.
--
-- A new table no earlier release names: nothing existing is read or rewritten, and the release
-- before this one neither reads nor writes it, so it rolls (internal/dispatch/store/README.md,
-- "A migration must leave the release before it able to read and write the schema").
-- replaces: 20261119050001_writing_check_events.up.sql sha256:a267fb2452d5be9c8339b1f5a870b24fdb3624b4b660afa90c7dba810bef13f4
-- replaces: 20261119050001_writing_check_events.up.sql sha256:7508ebf8818eb23ef5ea035659139b20e9854535729dee24c78efc0f3affb403
-- Its identifier is a UTC timestamp; `migrationid` requires one, not an order:
-- migrations main took since sort after it, and the runner applies every version
-- schema_migrations does not record, so a database that ran those first applies this one at its
-- next boot with DISPATCH_MIGRATE_STEP off, or its next `envoy-dispatch migrate` with it on
-- (internal/dispatch/store/migrate_out_of_order_test.go).
create table writing_check_events (
  id bigint generated always as identity primary key,
  created_at timestamptz not null default now(),
  route text not null,
  method text not null,
  actor_kind text not null,
  actor_id text not null,
  act_session text,
  token_id text,
  outcome text not null check (outcome in (
    'findings', 'exempt_person', 'exempt_daemon', 'exempt_system', 'exempt_unread_upload',
    'exempt_generated', 'exempt_person_typed', 'clean', 'held', 'passed', 'edited',
    'posted_as_written', 'rewrite_posted', 'posted_unreviewed', 'reviewed_after', 'rewrite_requested'
  )),
  rules text[] not null default '{}',
  fields text[] not null default '{}',
  detail text,
  project text,
  write_id text
);

-- The table is new and empty, so each index is built with it. writing_check_events_created_at_idx
-- orders rows by created_at; writing_check_events_uncounted_idx is a partial index on created_at
-- for the non-counted outcome rows; writing_check_events_write_id_idx indexes non-null write_id
-- values so rows sharing a write_id can be read together.
create index writing_check_events_created_at_idx on writing_check_events (created_at);
create index writing_check_events_uncounted_idx on writing_check_events (created_at)
  where not (outcome in ('rewrite_requested', 'held', 'rewrite_posted', 'passed', 'posted_unreviewed') or (outcome in ('findings', 'posted_as_written') or (outcome = 'reviewed_after' and cardinality(rules) > 0)));
create index writing_check_events_write_id_idx on writing_check_events (write_id) where write_id is not null;
