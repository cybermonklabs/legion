-- Give the column each answer only the table holds, as one a replica session or a restore wrote
-- past the triggers, so an image that reads the column replays it; then drop the table, its
-- triggers and their functions. A plan version whose two shapes hold different answers stops the
-- rollback before anything changes.
do $$
declare
  differing text;
begin
  select string_agg(format('plan %s version %s holds %s and %s', held.plan_id, held.plan_version,
    node.plan_cancellation_answers->(held.plan_version::text),
    plan_cancellation_answer_member(held.request_body, held.answer, held.event_id, held.event_ids)), '; ' order by held.plan_id, held.plan_version)
  into differing
  from workflow_plan_cancellation_answers held
  join workflow_nodes node on node.kind = 'plan' and node.id = held.plan_id
  where node.plan_cancellation_answers ? held.plan_version::text
    and plan_cancellation_answer_compared(node.plan_cancellation_answers->(held.plan_version::text))
      <> plan_cancellation_answer_compared(plan_cancellation_answer_member(held.request_body, held.answer, held.event_id, held.event_ids));
  if differing is not null then
    raise exception 'two different accepted cancellation answers for one plan version; nothing was rolled back: %', differing;
  end if;
end;
$$;

drop trigger plan_cancellation_answers_from_column on workflow_nodes;

update workflow_nodes plan
set plan_cancellation_answers = plan.plan_cancellation_answers || missing.members
from (
  select held.plan_id, jsonb_object_agg(held.plan_version::text,
    plan_cancellation_answer_member(held.request_body, held.answer, held.event_id, held.event_ids)) members
  from workflow_plan_cancellation_answers held
  join workflow_nodes node on node.kind = 'plan' and node.id = held.plan_id
  where not node.plan_cancellation_answers ? held.plan_version::text
  group by held.plan_id
) missing
where plan.kind = 'plan' and plan.id = missing.plan_id;

drop table workflow_plan_cancellation_answers;
drop function plan_cancellation_answers_from_column();
drop function plan_cancellation_answers_to_column();
drop function plan_cancellation_answer_event_ids(jsonb);
drop function plan_cancellation_answer_compared(jsonb);
drop function plan_cancellation_answer_member(jsonb, jsonb, bigint, bigint[]);
