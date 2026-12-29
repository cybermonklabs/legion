-- A released worker's accepted result can stand after the slot loses live custody.
alter table workflow_task_slots add column result_attempt uuid;
