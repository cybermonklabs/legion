-- A return reserves its request ID even when the failed attempt did not exist.
-- Old Take readers compare readiness before replaying a grant. Return rows carry zero,
-- which those readers never accept as a Take request's readiness revision.
alter table workflow_task_take_requests
    alter column attempt drop not null,
    add column return_digest text,
    add column refusal jsonb,
    add column event_id bigint,
    add constraint workflow_task_take_requests_issue_fkey
        foreign key (issue_key) references issues(key) on delete cascade not valid,
    add constraint workflow_task_take_requests_answer_check check (
        case when return_digest is null then
            readiness_revision > 0 and attempt is not null and refusal is null and event_id is null
        else
            readiness_revision = 0 and (
                (attempt is not null and refusal is null and event_id is not null and event_id > 0)
                or (attempt is null and refusal is not null and jsonb_typeof(refusal) = 'object' and event_id is null)
            )
        end
    ) not valid;
