-- 20261210030531_canonical_work_records.up.sql
--
-- Canonical work keeps its original identity and project across contextual bindings,
-- management handovers and execution reservations. These seven lookup projections commit
-- beside the work's graph facts. They are new and empty; the previous release reads and
-- writes none of them.
--
-- Operations retain their immutable prepared intent, exact full-claim consent and
-- receipt scope beside their graph facts; HTTP request-key expiry removes none of them.
--
-- This migration writes no graph row: each statement creates one of the seven tables or an
-- index of a table it creates, and none reads or writes an existing row. The two supertags
-- the work's and the operation's graph nodes carry are declared by
-- 20261209063000_graph_supertags_canonical_work, a type migration of its own: the census
-- admits a write of graph_tuples beside that table's question-map triggers only in a
-- migration whose every statement is a bounded write the census reads whole, and a create
-- table is none (cmd/dispatch/README.md, "Pre-deploy census"). That header says why the
-- type migration sorts below 20261209083726_primary_version_issue_lock_order; this one
-- defines no code and writes neither graph table, so it may sort above both, and the
-- server, which applies every pending migration before it serves, writes no canonical
-- record before both have applied.
--
-- Rolling deploy and rollback
--
-- Never boot an incapable assignment/start writer over an activated canonical store.
-- DISPATCH_CANONICAL_WORKFLOWS_ENABLED=false refuses new canonical control operations
-- in a compatible server; it neither removes existing bindings nor gives an old binary
-- a reservation check. Do not clear a binding, holder, receipt or composition revision
-- to admit an old writer. Never turn cancelled or removed work into delivered work.
--
-- Before canonical activation, while no canonical record exists (every canonical write is
-- refused while DISPATCH_CANONICAL_WORKFLOWS_ENABLED is off, its default), roll back the
-- image alone, leaving the seven tables, empty, and this migration's record in place;
-- 20261209063000's header says the same of the two supertag nodes and their tuples. The
-- release before, read at 843acbaa181a (paths under packages/envoy), does this with each:
-- - The record: pgmigrate.Reconcile leaves a recorded version it has no file of as it is
--   (internal/pgmigrate/identity.go:265-267 and 305-308), so its boot passes this record.
--   Its `envoy-dispatch versions` reports the version as NO FILE and exits 1
--   (internal/pgmigrate/identity.go:592-594 and 608-610, cmd/dispatch/census.go:131-133
--   and 145-147), as it does for every version a later release applied.
-- - The seven tables: no code of that release names one, so it reads and writes none of
--   them, and its boot reads no list of the database's tables.
-- A later return to this image finds the migration recorded and runs nothing.
--
-- Returning after canonical activation:
-- 1. There is no lossless in-place downgrade to an incapable writer after activation.
--    An image downgrade alone neither removes activation nor makes bound work safe
--    for independent admission. Pause assignments/starts and stop their writers through
--    the normal project pause and daemon shutdown procedures. Verify the stop across
--    every process sharing the affected stores before changing images or restoring.
--    Use authorized stop/report-recovery paths for current attempts, keeping their
--    original claim, start coordinates and progress records.
-- 2. Retain post-cutover backups of Dispatch and every participating daemon store,
--    the release/source manifest, and every pushed archival tag with its repository/head
--    references. Keep canonical records, graph facts, original workflows/tasks and
--    attempt history intact. No way back here deletes an archival tag.
-- 3. Prefer a compatible fix-forward release that reads existing canonical bindings,
--    revisions, reservations and durable receipts and fences every assignment/start
--    through the canonical decision. Keep new canonical entry disabled until the repair
--    is proved. Resume only through that release's supported recovery path, retaining
--    manager/execution coordinates instead of rewriting history. Leave the tables,
--    their data, the two supertag nodes and both migrations' records in place.
-- 4. An old-format return requires the deployment's approval for a destructive restore.
--    With assignment/start writers stopped and the post-cutover copies retained,
--    restore a matched set of pre-cutover Dispatch and daemon backups before any old
--    binary returns. This removes post-cutover changes from the serving stores; the
--    retained post-cutover backups and archival tags remain their record. Do not call
--    this an in-place or lossless downgrade. Before resuming, the deployment's restore
--    procedure must reconcile external side effects and confirm that the restored
--    state suits the chosen binaries. If backups or approval are missing, remain
--    stopped and use compatible fix-forward.

create table canonical_works (
    work_id uuid primary key,
    kind text not null check (kind in ('workflow', 'task')),
    origin_project text not null,
    origin_issue text not null,
    origin_block text not null default '',
    origin_generation bigint not null default 0,
    definition_document text not null default '',
    definition_version int not null default 0,
    created_at timestamptz not null default now(),
    unique (kind, origin_project, origin_issue, origin_block, origin_generation)
);
-- An issue's work view reads the works that issue originates by origin_issue alone.
create index canonical_works_origin_issue_idx on canonical_works (origin_issue);

create table canonical_work_bindings (
    binding_id uuid primary key,
    work_id uuid not null references canonical_works(work_id),
    view_issue text not null,
    containing_workflow_id uuid references canonical_works(work_id),
    definition_document text not null default '',
    definition_version int not null default 0,
    source_writer text not null default '',
    manager_session text not null default '',
    manager_claim text not null default '',
    manager_claim_issue text not null default '',
    management_revision bigint not null default 0,
    assigned_allocation text not null default '',
    active boolean not null default true,
    created_at timestamptz not null default now(),
    updated_at timestamptz not null default now()
);
create unique index canonical_work_bindings_active_work_idx on canonical_work_bindings (work_id) where active;
create unique index canonical_work_bindings_active_view_idx on canonical_work_bindings (view_issue) where active;

create table canonical_work_reservations (
    reservation_id uuid primary key,
    work_id uuid not null references canonical_works(work_id),
    kind text not null check (kind in ('management', 'execution')),
    holder_session text not null,
    holder_claim text not null,
    holder_claim_issue text not null default '',
    allocation text not null default '',
    revision bigint not null,
    step_ref text not null default '',
    state text not null check (state in ('active', 'consumed', 'released')),
    created_at timestamptz not null default now(),
    updated_at timestamptz not null default now()
);
create unique index canonical_work_reservations_live_idx on canonical_work_reservations (work_id, kind) where state in ('active', 'consumed');

create table canonical_work_selections (
    composition_issue text primary key,
    composition_work_id uuid not null references canonical_works(work_id),
    composition_revision bigint not null,
    selected_versions jsonb not null,
    agreed_verification jsonb not null default '[]'::jsonb,
    dispositions jsonb not null default '[]'::jsonb,
    operation_id text not null,
    updated_at timestamptz not null default now()
);

create table canonical_work_dispositions (
    work_id uuid not null references canonical_works(work_id),
    selection_issue text not null,
    selection_revision bigint not null,
    kind text not null check (kind in ('cancel', 'transfer')),
    reason text not null default '',
    archival_refs jsonb not null default '[]'::jsonb,
    destination_work_id uuid references canonical_works(work_id),
    committed_at timestamptz not null default now(),
    primary key (work_id, selection_issue, selection_revision)
);

create table canonical_work_merge_inclusions (
    inclusion_id uuid primary key,
    work_id uuid not null references canonical_works(work_id),
    repository text not null,
    source_heads jsonb not null,
    pull_request_number int not null,
    merge_commit text not null,
    recorded_at timestamptz not null default now()
);

create table canonical_work_operations (
    operation_id text primary key,
    actor_login text not null,
    actor_session text not null default '',
    operation_kind text not null check (operation_kind in ('selection', 'reservation', 'transition')),
    payload_sha256 text not null,
    expected_revisions jsonb not null default '{}'::jsonb,
    prepared_state jsonb not null default '{}'::jsonb,
    intent jsonb not null,
    work_ids uuid[] not null,
    scope_issues text[] not null default '{}',
    required jsonb not null default '[]'::jsonb,
    acknowledgements jsonb not null default '[]'::jsonb,
    status text not null check (status in ('pending', 'committed', 'refused')),
    http_status int not null,
    error_code text not null default '',
    receipt jsonb not null,
    created_at timestamptz not null default now(),
    updated_at timestamptz not null default now()
);
-- The scope gate finds an unregistered original's pending selection by membership.
create index canonical_work_operations_work_ids_idx on canonical_work_operations using gin (work_ids);
-- Each reservation operation reads a work's latest reservation of one kind, released ones included.
create index canonical_work_reservations_latest_idx on canonical_work_reservations (work_id, kind, revision desc, reservation_id desc);
