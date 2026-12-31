-- workflow_task_cancellations keeps each task that a plan write cancelled: one row for each task slot
-- that the selection of a plan version took out of its issue's plan. workflowstore.SyncTaskPlan writes
-- the row in the statement that cancels the slot, which is the one statement that cancels a slot, so
-- the commit of each cancellation commits its row, and a replay of the write, which cancels no slot,
-- writes none. The row names the write as the slot's cancellation pair names it (20261229185330): the
-- selected plan and its version, zero for a default plan. It also holds that plan's source and
-- generation, the id of the removed task, the key of its slot, and the reason that the write gave for
-- the task, null where the write gave none.
--
-- Nothing updates or deletes a row. A later plan version that restores the task clears the slot's
-- cancellation and leaves this row, so GET /api/v2/issues/{key}/workflow/cancellations lists a
-- cancellation that a restore replaced, with a reason or without one.
--
-- The migration copies no row in. For a plan write made before it, the route lists only the
-- cancellations that the write named, with their reasons, from workflow_plan_cancellation_answers: a
-- removal without a reason made before it is in no record. The release before writes no row here, so
-- during a roll the route lists a cancellation that that release makes only where its write named the
-- task.
--
-- It has no down file: rolling back past it is an image rollback alone. The release before neither
-- reads nor writes the table, which has no trigger and no foreign key, so it serves beside the table
-- as it stands, and the next boot of this release finds the history that it kept. Dropping the table
-- would lose history that no other table holds: once a later plan restores a task, its removal
-- without a reason is recorded only here.
--
-- dispatch_reader reads every column: none holds a credential.
create table workflow_task_cancellations (
    issue_key text not null,
    task_key text not null,
    plan_id uuid not null,
    plan_version bigint not null,
    task text not null,
    source text not null,
    generation bigint not null,
    reason text,
    primary key (issue_key, task_key, plan_id, plan_version)
);

do $$
begin
    if exists (select 1 from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (issue_key, task_key, plan_id, plan_version, task, source, generation, reason)
            on public.workflow_task_cancellations to dispatch_reader;
    end if;
end
$$;
