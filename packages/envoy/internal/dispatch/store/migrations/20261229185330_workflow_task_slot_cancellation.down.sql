drop trigger workflow_task_slot_cancellation_clear on workflow_task_slots;
drop function workflow_task_slot_cancellation_clear();
alter table workflow_task_slots
    drop constraint workflow_task_slots_cancellation_pair,
    drop column cancellation_plan_version,
    drop column cancellation_plan_id;
