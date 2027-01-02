-- A return reserves its request ID even when the failed attempt did not exist.
-- Old Take readers compare readiness before replaying a grant. Return rows carry zero,
-- which those readers never accept as a Take request's readiness revision.
alter table workflow_task_take_requests
    add column return_digest text,
    add column refusal jsonb,
    add column event_id bigint,
    add constraint workflow_task_take_requests_issue_fkey
        foreign key (issue_key) references issues(key) on delete cascade not valid,
    add constraint workflow_task_take_requests_answer_check check (
        case when return_digest is null then
            readiness_revision > 0 and refusal is null and event_id is null
        else
            readiness_revision = 0 and (
                (refusal is null and event_id is not null and event_id > 0)
                or (refusal is not null and jsonb_typeof(refusal) = 'object' and event_id is null)
            )
        end
    ) not valid;

create table workflow_task_return_refusals (
    issue_key text not null references issues(key) on delete cascade,
    request_id uuid not null,
    team_run uuid not null,
    team_project text not null,
    return_digest text not null,
    refusal jsonb not null check (jsonb_typeof(refusal) = 'object'),
    primary key (issue_key, request_id)
);
