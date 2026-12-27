-- Give the column each answer only the table holds, as a replica session can leave one, so an image
-- that reads the column replays it; then drop the table, its triggers and their functions. The
-- column stays: 20261225092611 added it, and this file undoes only 20261227072855. A plan version
-- that holds two different answers stops the rollback before anything changes. The drops come last,
-- after the copy, because they take ACCESS EXCLUSIVE on workflow_nodes until this file's transaction
-- ends.
do $$
declare
  differing text := plan_cancellation_answers_differing();
begin
  if differing is not null then
    raise exception 'two different accepted cancellation answers for one plan version; nothing was rolled back: %', differing;
  end if;
end;
$$;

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

drop function plan_cancellation_answers_differing();
drop table workflow_plan_cancellation_answers;
drop trigger plan_cancellation_answers_from_column on workflow_nodes;
drop function plan_cancellation_answers_from_column();
drop function plan_cancellation_answers_hold_plan();
drop function plan_cancellation_answers_to_column();
drop function plan_cancellation_answer_event_ids(jsonb);
drop function plan_cancellation_answer_compared(jsonb);
drop function plan_cancellation_answer_member(jsonb, jsonb, bigint, bigint[]);
