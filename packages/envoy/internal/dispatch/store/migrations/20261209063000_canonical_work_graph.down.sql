-- 20261209063000_canonical_work_graph.down.sql
--
-- This is the supported unused-schema reversal, not a reversal of canonical activation.
-- Like 20261207134734_event_write_ids.down.sql, its guards, empty-schema removal and
-- migration-record deletion commit together or not at all.
--
-- The statement locks the seven canonical work tables and both graph tables before its
-- checks, so no write lands between the guards and the removal. It refuses with SQLSTATE
-- 55000 (object_not_in_prerequisite_state), and changes nothing, while any canonical record
-- or canonical graph history exists, or while the canonical work type differs from this
-- migration's unused seed. On an unused schema it drops the seven empty tables, removes the
-- untouched type seed and removes this migration's schema_migrations row.
--
-- The up migration's header, "Rolling deploy and rollback", gives the procedure: when this
-- reversal is supported, how to stop every writer before running it, and the way back after
-- canonical activation.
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
