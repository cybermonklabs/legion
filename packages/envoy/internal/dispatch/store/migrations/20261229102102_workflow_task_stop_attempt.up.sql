-- Remember which held attempt a direct stop closes so its recorded launch end can retire it.
alter table workflow_task_slots add column stopped_attempt uuid;
