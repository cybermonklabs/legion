-- 20261209063000_canonical_work_graph.up.sql
--
-- Canonical work keeps its original identity and project across contextual bindings,
-- management handovers and execution reservations. These seven lookup projections commit
-- beside the work's graph facts. They are new and empty; the previous release reads and
-- writes none of them. An image-only downgrade to an incapable writer is safe only
-- before activation and while no canonical records or work history exist.
--
-- Operations retain their immutable prepared intent, exact full-claim consent and
-- receipt scope beside their graph facts; HTTP request-key expiry removes none of them.
--
-- Neither supertag declares block_type: canonical work and operations are not document blocks.
-- The installed block schema stays at version 17. As in 20261122230406_interaction_source,
-- each node and its two base-attribute tuples are bounded literal VALUES inserts, with
-- no SELECT, CTE or ON CONFLICT on the graph tables. No event records these declarations.
--
-- Rolling deploy and rollback
--
-- Never boot an incapable assignment/start writer over an activated canonical store.
-- DISPATCH_CANONICAL_WORKFLOWS_ENABLED=false refuses new canonical control operations
-- in a compatible server; it neither removes existing bindings nor gives an old binary
-- a reservation check. Do not clear a binding, holder, receipt or composition revision
-- to admit an old writer. Never turn cancelled or removed work into delivered work.
--
-- Reversing an unused schema:
-- 1. This is supported only before any canonical work, binding, reservation, selection,
--    disposition, merge inclusion, operation receipt or canonical graph history exists.
--    Inactive bindings, released reservations, pending transitions and refused receipts
--    are retained history, not an unused schema.
-- 2. Pause assignments and starts for every affected project through the normal project
--    pause procedure, then stop its assignment/start writers through the normal daemon
--    shutdown procedure. Stop every Dispatch process that can write canonical work.
--    Verify that no such writer remains, including another process or an older
--    deployment sharing the database. Retain a database backup and record participating
--    Dispatch/daemon source commits and images before running the down migration.
-- 3. Run 20261209063000_canonical_work_graph.down.sql by hand with
--    psql '<dispatch_postgres_dsn>' -X -v ON_ERROR_STOP=1 -f '<down_migration_path>'.
--    Replace both placeholders with approved deployment inputs. These instructions
--    authorize no live operation.
-- 4. The down migration locks all seven new tables and both graph tables before its
--    checks. It refuses with SQLSTATE 55000 if any canonical record or graph history
--    exists, or the type declaration differs from this migration's unused seed.
--    A refusal rolls the whole statement back and changes nothing. Use fix-forward
--    rather than deleting records to make the guard pass.
-- 5. On an unused schema, the same statement drops only the seven empty tables,
--    removes only the untouched type seed and removes this schema_migrations row.
--    It changes no original work, workflow plan/run, daemon task/attempt, event or
--    archival tag. A later boot of a release carrying this migration applies it again.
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
--    their data, the supertag and this migration record in place.
-- 4. An old-format return requires the deployment's approval for a destructive restore.
--    With assignment/start writers stopped and the post-cutover copies retained,
--    restore a matched set of pre-cutover Dispatch and daemon backups before any old
--    binary returns. This removes post-cutover changes from the serving stores; the
--    retained post-cutover backups and archival tags remain their record. Do not call
--    this an in-place or lossless downgrade. Before resuming, the deployment's restore
--    procedure must reconcile external side effects and confirm that the restored
--    state suits the chosen binaries. If backups or approval are missing, remain
--    stopped and use compatible fix-forward.
--
-- Isolated verification: TestCanonicalMigrationWayBackKeepsRetainedWork covers the
-- supported way back with original work/attempt rows retained.
-- TestRollbackCannotExposeABoundViewToOldAdmission covers the forbidden old-writer
-- ordering in an isolated deployment fixture. The verification task owns these proofs
-- and exact-route evidence; proving this migration needs no live rollback or restore.
insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values
  ('supertag', 'canonical_work_operation', 'supertag', 'project', 'live', '{}'::jsonb, '2026-12-09 06:30:00+00', '{"id": "canonical-work-graph", "kind": "system"}', 0),
  ('supertag', 'canonical_work', 'supertag', 'project', 'live', '{}'::jsonb, '2026-12-09 06:30:00+00', '{"id": "canonical-work-graph", "kind": "system"}', 0);

insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values
  ('supertag', 'canonical_work', 'state', 'value', 'live', '2026-12-09 06:30:00+00', '{"id": "canonical-work-graph", "kind": "system"}', 0, null, true),
  ('supertag', 'canonical_work_operation', 'state', 'value', 'live', '2026-12-09 06:30:00+00', '{"id": "canonical-work-graph", "kind": "system"}', 0, null, true),
  ('supertag', 'canonical_work_operation', 'visibility', 'value', 'project', '2026-12-09 06:30:00+00', '{"id": "canonical-work-graph", "kind": "system"}', 0, null, true),
  ('supertag', 'canonical_work', 'visibility', 'value', 'project', '2026-12-09 06:30:00+00', '{"id": "canonical-work-graph", "kind": "system"}', 0, null, true);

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
