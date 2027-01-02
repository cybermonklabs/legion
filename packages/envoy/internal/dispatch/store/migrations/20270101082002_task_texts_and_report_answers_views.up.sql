-- Put a view in the place of each of workflow_launch_task_texts, workflow_run_report_refusals and
-- workflow_run_report_acceptances, over the rows that 20270101082000 copied. A release that reads and
-- writes the old names goes on, and a rollback to it needs no step: both releases have one row.
--
-- PostgreSQL passes an update of a text, and each statement on the two kinds of answers, through to
-- the row below. A new text is an update of its start, and the delete of a text has to leave the
-- start, so the view of the texts has a trigger for each.
--
-- The copy is compared first, and a difference stops the release with nothing changed.
--
-- Each view reads with the rights of its caller, so it is in no grant: dispatch_reader may not read a
-- text, a request key, a digest or a reply, and reads the open columns below.
set local lock_timeout = '3s';
lock table public.workflow_run_launches, public.workflow_run_reports, public.workflow_launch_task_texts,
    public.workflow_run_report_acceptances, public.workflow_run_report_refusals in access exclusive mode nowait;
lock table public.workflow_run_report_answers in share row exclusive mode nowait;

do $$
begin
    if exists (
           select issue_key, run_id, launch, text, plan_id, plan_version, bound_at, read_at
           from public.workflow_launch_task_texts
           except
           select issue_key, run_id, launch, task_text, task_text_plan_id, task_text_plan_version, task_text_bound_at, task_text_read_at
           from public.workflow_run_launches)
       or (select count(*) from public.workflow_launch_task_texts)
          <> (select count(*) from public.workflow_run_launches where task_text is not null)
       or exists (
           select key_owner, request_key, request_digest, submitter_session, receipt_id, original_reply, submission_digest
           from public.workflow_run_report_acceptances
           except
           select key_owner, request_key, request_digest, submitter_session, receipt_id, original_reply, submission_digest
           from public.workflow_run_report_answers)
       or exists (
           select key_owner, request_key, request_digest, submitter_session, issue_key, run_id, launch, status, code, reason, submission_digest
           from public.workflow_run_report_refusals
           except
           select key_owner, request_key, request_digest, submitter_session, issue_key, run_id, launch, status, code, reason, submission_digest
           from public.workflow_run_report_answers)
       or (select count(*) from public.workflow_run_report_answers)
          <> (select count(*) from public.workflow_run_report_acceptances)
             + (select count(*) from public.workflow_run_report_refusals) then
        raise exception 'the task texts or the report answers differ from their copy';
    end if;
end
$$;

-- legion-envoy-v65.6.0 reads and writes this name, and the view keeps both.
-- squawk-ignore ban-drop-table
drop table public.workflow_launch_task_texts;

-- legion-envoy-v65.6.0 reads and writes this name, and the view keeps both.
-- squawk-ignore ban-drop-table
drop table public.workflow_run_report_refusals;

-- legion-envoy-v65.6.0 reads and writes this name, and the view keeps both.
-- squawk-ignore ban-drop-table
drop table public.workflow_run_report_acceptances;

-- Its trigger was the only caller and went with its table.
-- squawk-ignore ban-drop-function
drop function public.carry_launch_task_text();

-- Its trigger was the only caller and went with its table.
-- squawk-ignore ban-drop-function
drop function public.carry_run_report_refusal();

-- Its trigger was the only caller and went with its table.
-- squawk-ignore ban-drop-function
drop function public.carry_run_report_acceptance();

create view public.workflow_launch_task_texts with (security_invoker = true) as
select issue_key, run_id, launch, task_text as text, task_text_plan_id as plan_id, task_text_plan_version as plan_version,
       task_text_bound_at as bound_at, task_text_read_at as read_at
from public.workflow_run_launches
where task_text is not null;
alter view public.workflow_launch_task_texts alter column bound_at set default now();

-- The two errors have the constraint names of the table that was here.
create function public.save_launch_task_text() returns trigger
language plpgsql as $$
begin
    update public.workflow_run_launches
       set task_text = new.text, task_text_plan_id = new.plan_id, task_text_plan_version = new.plan_version,
           task_text_bound_at = new.bound_at, task_text_read_at = new.read_at
     where issue_key = new.issue_key and run_id = new.run_id and launch = new.launch and task_text is null;
    if not found then
        if exists (select from public.workflow_run_launches
                   where issue_key = new.issue_key and run_id = new.run_id and launch = new.launch) then
            raise unique_violation using constraint = 'workflow_launch_task_texts_pkey',
                message = 'the launch has a task text already';
        end if;
        raise foreign_key_violation using constraint = 'workflow_launch_task_texts_issue_key_run_id_launch_fkey',
            message = 'there is no launch for the task text';
    end if;
    return new;
end;
$$;
revoke execute on function public.save_launch_task_text() from public;
create trigger workflow_launch_task_texts_save instead of insert on public.workflow_launch_task_texts
    for each row execute function public.save_launch_task_text();

create function public.clear_launch_task_text() returns trigger
language plpgsql as $$
begin
    update public.workflow_run_launches
       set task_text = null, task_text_plan_id = null, task_text_plan_version = null,
           task_text_bound_at = null, task_text_read_at = null
     where issue_key = old.issue_key and run_id = old.run_id and launch = old.launch and task_text is not null;
    if not found then
        return null;
    end if;
    return old;
end;
$$;
revoke execute on function public.clear_launch_task_text() from public;
create trigger workflow_launch_task_texts_clear instead of delete on public.workflow_launch_task_texts
    for each row execute function public.clear_launch_task_text();

create view public.workflow_run_report_refusals with (security_invoker = true) as
select key_owner, request_key, request_digest, issue_key, run_id, launch, submitter_session, status, code, reason, submission_digest
from public.workflow_run_report_answers
where receipt_id is null;

create view public.workflow_run_report_acceptances with (security_invoker = true) as
select key_owner, request_key, request_digest, submitter_session, receipt_id, original_reply, submission_digest
from public.workflow_run_report_answers
where receipt_id is not null;
