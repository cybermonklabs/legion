-- Roll back the serving code before running this file. An image rollback may leave the marker in place.
-- The lock, pending-intent check, column drop and migration record removal are one statement.
do $$
begin
    lock table workflow_task_slots in access exclusive mode;
    if exists (
        select 1 from workflow_task_slots s
        join workflow_run_launches l on l.issue_key = s.issue_key and l.run_id = s.stopped_attempt
        where s.stopped_attempt = s.attempt and s.closed_at is not null and not s.cancelled
          and not l.retired
          and (l.kind = 'task' or (l.kind = 'step' and exists (
              select 1 from workflow_task_import_continuations c
              where c.issue_key = l.issue_key and c.run_id = l.run_id
                and c.contents #>> '{attempt,launches,0,number}' = l.launch::text
                and c.contents #>> '{attempt,launches,0,binding_id}' = l.binding_id::text
                and c.contents #>> '{attempt,launches,0,session}' = l.session
          )))
    ) then
        raise exception using
            errcode = 'object_not_in_prerequisite_state',
            message = 'A direct task stop still has an unretired launch. Roll back with the image alone.';
    end if;
    alter table workflow_task_slots drop column stopped_attempt;
    delete from schema_migrations where version = 20261229102102;
end $$;
