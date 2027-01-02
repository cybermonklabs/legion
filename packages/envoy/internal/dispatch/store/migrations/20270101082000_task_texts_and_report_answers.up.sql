-- The text that a start got stands in the row of that start in workflow_run_launches, and each answer
-- to a workflow run report that outlives its request key stands in workflow_run_report_answers: a
-- refusal, or a receipt with the reply that its sender got. request_keys cannot hold an answer, because
-- its rows are deleted after 24 hours.
--
-- This migration copies the rows of workflow_launch_task_texts, workflow_run_report_refusals and
-- workflow_run_report_acceptances there. Until 20270101082002 puts a view in the place of each of the
-- three, a trigger on each copies what a server writes after this commit. No release updates an answer.
--
-- The locks come first and none waits. A new foreign key locks workflow_run_reports too, and a request
-- that read or changed a report goes on to read the starts.
set local lock_timeout = '3s';
lock table public.workflow_run_launches in access exclusive mode nowait;
lock table public.workflow_run_reports, public.workflow_launch_task_texts, public.workflow_run_report_acceptances,
    public.workflow_run_report_refusals in share row exclusive mode nowait;

-- task_text is null for a start with no text.
alter table public.workflow_run_launches
    add column task_text text,
    add column task_text_plan_id text,
    add column task_text_plan_version bigint,
    add column task_text_bound_at timestamptz,
    add column task_text_read_at timestamptz,
    add constraint workflow_run_launch_whole_task_text check (
        case when task_text is null
             then num_nonnulls(task_text_plan_id, task_text_plan_version, task_text_bound_at, task_text_read_at) = 0
             else num_nulls(task_text_plan_id, task_text_plan_version, task_text_bound_at) = 0 end) not valid;

-- A refusal names its start, since no report was stored for it. A receipt names its report.
create table public.workflow_run_report_answers (
    key_owner text not null,
    request_key text not null,
    request_digest text not null,
    submitter_session text not null check (submitter_session <> ''),
    receipt_id uuid references public.workflow_run_reports (id) on delete cascade,
    original_reply bytea,
    issue_key text,
    run_id uuid,
    launch bigint,
    -- squawk-ignore prefer-bigint-over-int
    status integer check (status >= 400 and status < 500),
    code text check (code <> ''),
    reason text check (reason <> ''),
    submission_digest bytea check (octet_length(submission_digest) = 32),
    primary key (key_owner, request_key),
    foreign key (issue_key, run_id, launch)
        references public.workflow_run_launches (issue_key, run_id, launch) on delete cascade,
    constraint workflow_run_report_answer_is_one check (
        case when receipt_id is not null
             then num_nonnulls(issue_key, run_id, launch, status, code, reason) = 0
             else original_reply is null and num_nulls(issue_key, run_id, launch, status, code, reason) = 0 end)
);
create index workflow_run_report_answers_receipt on public.workflow_run_report_answers (receipt_id)
    where receipt_id is not null;
create index workflow_run_report_answers_launch on public.workflow_run_report_answers (issue_key, run_id, launch)
    where issue_key is not null;

-- dispatch_reader reads no text, since a text holds the binding_id of its start, and no request key,
-- digest or reply.
do $$
begin
    if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (task_text_plan_id, task_text_plan_version, task_text_bound_at, task_text_read_at)
            on public.workflow_run_launches to dispatch_reader;
        grant select (key_owner, submitter_session, receipt_id, issue_key, run_id, launch, status, code, reason)
            on public.workflow_run_report_answers to dispatch_reader;
    end if;
end
$$;

create function public.carry_launch_task_text() returns trigger
language plpgsql as $$
begin
    update public.workflow_run_launches
       set task_text = new.text, task_text_plan_id = new.plan_id, task_text_plan_version = new.plan_version,
           task_text_bound_at = new.bound_at, task_text_read_at = new.read_at
     where issue_key = new.issue_key and run_id = new.run_id and launch = new.launch;
    return null;
end;
$$;
revoke execute on function public.carry_launch_task_text() from public;
create trigger carry_launch_task_text
    after insert or update of text, plan_id, plan_version, bound_at, read_at on public.workflow_launch_task_texts
    for each row execute function public.carry_launch_task_text();

create function public.carry_run_report_refusal() returns trigger
language plpgsql as $$
begin
    insert into public.workflow_run_report_answers
        (key_owner, request_key, request_digest, submitter_session, issue_key, run_id, launch, status, code, reason, submission_digest)
    values (new.key_owner, new.request_key, new.request_digest, new.submitter_session, new.issue_key, new.run_id,
            new.launch, new.status, new.code, new.reason, new.submission_digest);
    return null;
end;
$$;
revoke execute on function public.carry_run_report_refusal() from public;
create trigger carry_run_report_refusal after insert on public.workflow_run_report_refusals
    for each row execute function public.carry_run_report_refusal();

create function public.carry_run_report_acceptance() returns trigger
language plpgsql as $$
begin
    insert into public.workflow_run_report_answers
        (key_owner, request_key, request_digest, submitter_session, receipt_id, original_reply, submission_digest)
    values (new.key_owner, new.request_key, new.request_digest, new.submitter_session, new.receipt_id, new.original_reply,
            new.submission_digest);
    return null;
end;
$$;
revoke execute on function public.carry_run_report_acceptance() from public;
create trigger carry_run_report_acceptance after insert on public.workflow_run_report_acceptances
    for each row execute function public.carry_run_report_acceptance();

update public.workflow_run_launches l
   set task_text = t.text, task_text_plan_id = t.plan_id, task_text_plan_version = t.plan_version,
       task_text_bound_at = t.bound_at, task_text_read_at = t.read_at
  from public.workflow_launch_task_texts t
 where (t.issue_key, t.run_id, t.launch) = (l.issue_key, l.run_id, l.launch);

insert into public.workflow_run_report_answers
    (key_owner, request_key, request_digest, submitter_session, receipt_id, original_reply, submission_digest)
select key_owner, request_key, request_digest, submitter_session, receipt_id, original_reply, submission_digest
from public.workflow_run_report_acceptances;

insert into public.workflow_run_report_answers
    (key_owner, request_key, request_digest, submitter_session, issue_key, run_id, launch, status, code, reason, submission_digest)
select key_owner, request_key, request_digest, submitter_session, issue_key, run_id, launch, status, code, reason, submission_digest
from public.workflow_run_report_refusals;

-- A receipt that a release stored before it kept the replies has none, so this stays not valid.
alter table public.workflow_run_report_answers
    add constraint workflow_run_report_answer_reply check (receipt_id is null or original_reply is not null) not valid;
