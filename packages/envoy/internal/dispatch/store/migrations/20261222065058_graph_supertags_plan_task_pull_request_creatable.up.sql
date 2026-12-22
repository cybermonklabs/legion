-- Writer raise: block schema 23 creates plan_task.pull_request, which schema 20 reads and
-- 20261222062556_graph_supertags_plan_task_workspace stages at 23, so a write of version 23 may
-- put a task's pull request into a plan that holds none. Every other element keeps its numbers:
-- plan_task.attests, plan_task.workspace and the issue-tree form of plan_task.needs stay staged at
-- 24, for the writer raise that lands with the daemon that reads each.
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
-- Before this writer merges, production must have served a Dispatch image at schema 20, 21
-- or 22 from an earlier merge group, and every Legion daemon that reads plans from production
-- Dispatch must run a release that reads a task's pull_request. An older daemon runs the task
-- as new work beside the pull request the plan names. Once this writer serves, do not roll a
-- daemon back below that reader while any plan holds a pull_request.
-- Roll Dispatch back only to a build that reads pull_request. A build below schema 20 answers
-- DOC_NEWER_CONTENT for a plan that holds one and admits no writable page while it runs
-- beside this build, whose creation number 20 is above its version.
--
-- Rolling deploy and rollback: the roll from 22 to 23 makes no page read-only; a process of 23
-- registers 23/20 and a process of 22 registers 22/18. A build of 22 installs this store's
-- schema at its own version (pmdoc.Install, asOfVersion): it reads a stored pull_request, keeps it
-- on an edit, and refuses a write that puts one into a document that holds none. Roll back the
-- image alone, leaving the tuples and the migration record; a return to this image applies
-- nothing. One transaction publishes the new schema at commit. All tuples retain history, use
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
