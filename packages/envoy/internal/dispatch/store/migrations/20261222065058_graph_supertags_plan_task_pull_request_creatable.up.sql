-- Block schema 23 makes plan_task.pull_request creatable where
-- DISPATCH_CREATE_TASK_PULL_REQUEST=on. Schema 20 reads it, and
-- 20261222062556_graph_supertags_plan_task_workspace stages its creation at 23.
-- plan_task.attests, plan_task.workspace and the issue-tree form of plan_task.needs stay
-- staged at 24.
--
-- This file follows 20261222062556_graph_supertags_plan_task_workspace and requires it to be
-- applied first. It changes only the version of each block type, from 22 to 23; the
-- pull_request attribute node already holds creatable_since 23.
--
-- Bounded writes only: a jsonb_set of one field on the eight type nodes, which no route or
-- command writes, and one literal tuple for each; reads continue. No application row is read or
-- rewritten. The supertag updates and the tuples fire no backlink-count trigger
-- (20261221015408, 20261221015409), which marks only for attribute nodes and attribute_of tuples.
-- TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt and
-- TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema cover the stored result.
-- A second run by hand raises no type and writes no tuple.
--
-- Enable the setting in production only after every Dispatch process serves schema 20 or
-- later and the release check confirms every daemon reading production Dispatch contains
-- the pull-request task reader. Turning the setting off preserves reads and edits that keep
-- a stored pull_request. Do not roll a daemon
-- below the reader while any plan holds one: the old daemon starts new work beside it.
-- While the setting is on or any plan holds a pull_request, keep Dispatch at schema 20
-- or later: earlier builds cannot read such plans and freeze editor pages beside a writer.
--
-- A process of 23 registers 23/18 with the setting off and 23/20 with it on. One
-- transaction publishes the new schema at commit. The tuples retain history and use
-- sentinel source_event 0 and this migration's writer; now() orders them after earlier
-- migrations.

with raised as (
    update graph_nodes
    set attributes = jsonb_set(attributes, '{version}', '23'::jsonb)
    where kind = 'supertag' and attributes->>'block_type' = 'true'
      and (attributes->>'version')::int < 23
    returning id
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select 'supertag', id, 'version', 'value', '23', now(),
       '{"kind":"system","id":"block-schema-plan-task-pull-request-creatable"}'::jsonb, 0, null, true
from raised;
