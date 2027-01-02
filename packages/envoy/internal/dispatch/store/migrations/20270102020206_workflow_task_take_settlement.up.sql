-- An older reader sees a settled refusal before it tries to use the missing attempt.
alter table workflow_task_take_requests
    add column take_body jsonb,
    alter column attempt drop not null,
    drop constraint workflow_task_take_requests_answer_check,
    add constraint workflow_task_take_requests_answer_check check (
        case when return_digest is null then
            readiness_revision > 0 and event_id is null and (
                (attempt is not null and refusal is null)
                or (attempt is null and take_body is not null and refusal is not null
                    and jsonb_typeof(refusal) = 'object' and (refusal->>'reason') is not null)
            )
        else
            attempt is not null and take_body is null and readiness_revision = 0 and (
                (refusal is null and event_id is not null and event_id > 0)
                or (refusal is not null and jsonb_typeof(refusal) = 'object' and event_id is null)
            )
        end
    ) not valid;
