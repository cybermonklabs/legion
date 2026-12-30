-- Hand each answer the table holds back to the column, so an image that reads the column replays it.
update workflow_nodes plan
set plan_cancellation_answers = plan.plan_cancellation_answers || kept.answers
from (
  select plan_id, jsonb_object_agg(plan_version::text, jsonb_build_object('body', request_body, 'record', answer,
         'event_id', event_id, 'event_ids', to_jsonb(case when event_ids = '{}' then array[event_id] else event_ids end))) answers
  from workflow_plan_cancellation_answers
  group by plan_id
) kept
where plan.kind = 'plan' and plan.id = kept.plan_id;

drop table workflow_plan_cancellation_answers;
