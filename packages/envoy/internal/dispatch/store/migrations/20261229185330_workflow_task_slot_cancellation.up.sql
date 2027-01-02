-- replaces: 20261229185330_workflow_task_slot_cancellation.up.sql sha256:34e5c13fdca1a24467bc121f518aa010f49aa472ce76a1dadb12b0c05be5d69d
-- workflow_task_slots.cancellation_plan_id and cancellation_plan_version name the plan write that
-- cancelled the slot: the plan whose selection removed the slot's task (workflowstore.SyncTaskPlan
-- stamps them in the statement that cancels the slot) and that plan's version, zero for a default
-- plan. A plan node changes its tasks only at a higher version, and the plan an issue selects only
-- moves to a newer node, so two removals of one slot name the same pair only where the daemon's
-- write that passes over an owner's plan puts the default plan back on the same node at version
-- zero, which the plan route allows only while the issue holds no task attempt and no recorded step
-- (workflowstore.SyncTaskPlan). A replay of the
-- write, which changes no slot, names the pair again. For a cancellation the write named, the pair
-- is the key of its answer in workflow_plan_cancellation_answers. The task workflow's v2 read
-- answers the pair as the slot's `cancellation`.
--
-- Both are null on a slot that is not cancelled. The trigger below clears them on each write that
-- leaves a slot not cancelled, so a restore clears them whichever build makes it: the release
-- before names neither column in its restore. That release names neither in its cancellation
-- either, so a slot it cancels during the roll holds none.
--
-- A slot cancelled before this migration holds a pair only where one recorded cancellation names
-- it: an answer of the slot's issue whose cancellations name the slot's task id (the id of the
-- removed task, which a cancelled slot keeps) with the slot's reason, where no other answer of the
-- issue names that task with that reason and no other cancelled slot of the issue holds that task
-- with that reason. Any other cancelled slot holds none, and the migration names it in a warning
-- (pgmigrate.LogWarning logs a migration's warnings): one for each slot with a reason, whose
-- recorded cancellations are missing or more than one, and one counting the slots cancelled without
-- a reason, which no recorded cancellation names. No pair is made up for a slot: a pair that names
-- another write than the one that cancelled the slot would read as that write's.
--
-- The release that ships this reads and writes both columns (internal/dispatch/store/README.md,
-- "Rolling releases"), and the check is NOT VALID, for that section: the stored rows all meet it.
--
-- It has no down file: rolling back past it is an image rollback alone. After the rollback the
-- release before writes slots as it does during the roll (above): it names neither column, so each
-- row that it writes meets the check, and the trigger clears the pair when it restores a slot.
-- Dropping the columns would lose the pair of each slot that this release cancelled: the backfill
-- below gives a pair back only to a slot that one recorded cancellation names alone.
alter table workflow_task_slots
  add column cancellation_plan_id uuid,
  add column cancellation_plan_version bigint;

alter table workflow_task_slots
  add constraint workflow_task_slots_cancellation_pair
  check ((cancellation_plan_id is null) = (cancellation_plan_version is null)) not valid;

create function workflow_task_slot_cancellation_clear() returns trigger language plpgsql as $$
begin
  new.cancellation_plan_id := null;
  new.cancellation_plan_version := null;
  return new;
end
$$;

-- A role that may execute a trigger function can bind it to a table of its own. The trigger still
-- fires for a writer that may not execute the function.
revoke execute on function workflow_task_slot_cancellation_clear() from public;

create trigger workflow_task_slot_cancellation_clear
  before insert or update on workflow_task_slots
  for each row
  when (not new.cancelled and (new.cancellation_plan_id is not null or new.cancellation_plan_version is not null))
  execute function workflow_task_slot_cancellation_clear();

create temporary table workflow_task_slot_recorded_cancellations on commit drop as
select s.issue_key, s.task_key, saved.plan_id, saved.plan_version,
       count(*) over (partition by s.issue_key, s.task_key) as recorded,
       count(*) over (partition by saved.plan_id, saved.plan_version, named.task) as slots
from workflow_task_slots s
join workflow_nodes plan on plan.kind = 'plan' and plan.attributes->>'issue' = s.issue_key
join workflow_plan_cancellation_answers saved on (saved.plan_kind, saved.plan_id) = (plan.kind, plan.id)
cross join lateral jsonb_to_recordset(case when jsonb_typeof(saved.request_body->'cancellations') = 'array'
  then saved.request_body->'cancellations' else '[]'::jsonb end) as named(task text, reason text)
where s.cancelled and named.task = s.task_id and named.reason = s.cancel_reason;

update workflow_task_slots slot
set cancellation_plan_id = recorded.plan_id::uuid, cancellation_plan_version = recorded.plan_version
from workflow_task_slot_recorded_cancellations recorded
where slot.issue_key = recorded.issue_key and slot.task_key = recorded.task_key
  and recorded.recorded = 1 and recorded.slots = 1
  and recorded.plan_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$';

do $$
declare
  unnamed record;
  reasonless bigint;
begin
  for unnamed in
    select s.issue_key, s.task_key, s.task_id, count(recorded.plan_id) as recorded, max(recorded.slots) as slots
    from workflow_task_slots s
    left join workflow_task_slot_recorded_cancellations recorded using (issue_key, task_key)
    where s.cancelled and s.cancel_reason is not null and s.cancellation_plan_id is null
    group by s.issue_key, s.task_key, s.task_id
    order by s.issue_key, s.task_key
  loop
    raise warning 'the cancelled task slot % of % holds no cancellation: %', unnamed.task_key, unnamed.issue_key,
      case
        when unnamed.recorded = 0 then format('no recorded cancellation names its task %s with its reason', unnamed.task_id)
        when unnamed.recorded > 1 then format('%s recorded cancellations name its task %s with its reason', unnamed.recorded, unnamed.task_id)
        when unnamed.slots > 1 then format('the one recorded cancellation of its task %s with its reason matches %s cancelled slots', unnamed.task_id, unnamed.slots)
        else format('its recorded cancellation of task %s names a plan id that is no uuid', unnamed.task_id)
      end;
  end loop;
  select count(*) into reasonless from workflow_task_slots
  where cancelled and cancel_reason is null and cancellation_plan_id is null;
  if reasonless > 0 then
    raise warning '% cancelled task slots hold no cancellation: each was cancelled without a reason, so no recorded cancellation names the write that cancelled it', reasonless;
  end if;
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (cancellation_plan_id, cancellation_plan_version) on public.workflow_task_slots to dispatch_reader;
  end if;
end
$$;
