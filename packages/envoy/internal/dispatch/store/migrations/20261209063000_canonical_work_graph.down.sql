-- 20261209063000_canonical_work_graph.down.sql
--
-- This is the supported unused-schema reversal, not a reversal of canonical activation.
-- Like 20261207134734_event_write_ids.down.sql, its guards, empty-schema removal and
-- migration-record deletion commit together or not at all. Its locks prevent a write
-- between the guards and removal.
--
-- Rolling deploy and rollback
--
-- Never boot an incapable assignment/start writer over an activated canonical store.
-- An image-only downgrade to such a writer is safe only before activation and while
-- no canonical records or work history exist.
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
-- 3. Run this down migration by hand with
--    psql '<dispatch_postgres_dsn>' -X -v ON_ERROR_STOP=1 -f '<down_migration_path>'.
--    Replace both placeholders with approved deployment inputs. These instructions
--    authorize no live operation.
-- 4. This statement locks all seven new tables and both graph tables before its checks.
--    It refuses with SQLSTATE 55000 if any canonical record or graph history exists,
--    or the type declaration differs from this migration's unused seed.
--    A refusal rolls the whole statement back and changes nothing. Use fix-forward
--    rather than deleting records to make the guard pass.
-- 5. On an unused schema, this statement drops only the seven empty tables, removes
--    only the untouched type seed and removes this schema_migrations row.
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
do $$
begin
    lock table canonical_works, canonical_work_bindings, canonical_work_reservations,
        canonical_work_selections, canonical_work_dispositions,
        canonical_work_merge_inclusions, canonical_work_operations in access exclusive mode;
    lock table graph_nodes, graph_tuples in share row exclusive mode;

    if exists (select 1 from canonical_works)
        or exists (select 1 from canonical_work_bindings)
        or exists (select 1 from canonical_work_reservations)
        or exists (select 1 from canonical_work_selections)
        or exists (select 1 from canonical_work_dispositions)
        or exists (select 1 from canonical_work_merge_inclusions)
        or exists (select 1 from canonical_work_operations)
        or exists (select 1 from graph_nodes where kind in ('canonical_work', 'canonical_work_operation')
            or supertag in ('canonical_work', 'canonical_work_operation'))
        or exists (select 1 from graph_tuples where from_kind in ('canonical_work', 'canonical_work_operation')
            or to_kind in ('canonical_work', 'canonical_work_operation'))
        or exists (select 1 from graph_tuples where to_kind = 'supertag'
            and to_id in ('canonical_work', 'canonical_work_operation')) then
        raise exception using
            errcode = 'object_not_in_prerequisite_state',
            message = 'Canonical work or its durable history exists. Nothing was changed. '
                'Do not boot an incapable writer over this store. Retain its work, attempts, '
                'receipts and archival tags; use a compatible fix-forward release or an approved '
                'pre-cutover restore with assignment/start writers stopped.';
    end if;

    -- Only this migration's untouched type declaration may be removed. Any later
    -- schema fact also needs the compatible fix-forward path, not an erased history.
    if (select count(*) from graph_nodes where kind = 'supertag'
            and id in ('canonical_work', 'canonical_work_operation')
            and supertag = 'supertag' and visibility = 'project' and state = 'live'
            and attributes = '{}'::jsonb and project_key is null and parties is null
            and made_at = '2026-12-09 06:30:00+00'
            and made_by = '{"id": "canonical-work-graph", "kind": "system"}'::jsonb and source_event = 0) <> 2
        or exists (
            select 1 from (values ('canonical_work'), ('canonical_work_operation')) expected(id)
            where (select count(*) from graph_tuples where from_kind = 'supertag' and from_id = expected.id) <> 2
                or (select count(distinct (kind, to_id)) from graph_tuples
                    where from_kind = 'supertag' and from_id = expected.id) <> 2)
        or exists (
            select 1 from graph_tuples where from_kind = 'supertag'
                and from_id in ('canonical_work', 'canonical_work_operation')
                and not (to_kind = 'value' and asserted and source_event = 0 and legacy_source_seq is null
                    and at = '2026-12-09 06:30:00+00'
                    and who = '{"id": "canonical-work-graph", "kind": "system"}'::jsonb
                    and ((kind = 'state' and to_id = 'live') or (kind = 'visibility' and to_id = 'project')))) then
        raise exception using
            errcode = 'object_not_in_prerequisite_state',
            message = 'The canonical work type no longer matches its unused migration seed. '
                'Nothing was changed. Retain its schema history and use a compatible fix-forward release.';
    end if;

    drop table canonical_work_operations, canonical_work_selections,
        canonical_work_merge_inclusions, canonical_work_dispositions,
        canonical_work_reservations, canonical_work_bindings, canonical_works;
    delete from graph_tuples where from_kind = 'supertag' and from_id in ('canonical_work', 'canonical_work_operation');
    delete from graph_nodes where kind = 'supertag' and id in ('canonical_work', 'canonical_work_operation');
    delete from schema_migrations where version = 20261209063000;
end $$;
