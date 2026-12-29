-- Accepted plan cancellations live in workflow_plan_cancellation_answers: one row for each plan
-- version, with the plan event of the write (event_id) and every event ID the write committed
-- (event_ids). Two branches shipped version 20261225092611 with different schemas: one added the
-- jsonb column workflow_nodes.plan_cancellation_answers, and the other created this table. This
-- version supplies both shapes on a store that ran either text. It adds the column and creates the
-- table where each is missing, then copies each answer the column holds into the table. An answer
-- the column saved without event_ids keeps none here, and its replay observes its event_id alone.
-- The column stays, so an image that reads it can still replay the answers written before this
-- migration.

alter table workflow_nodes add column if not exists plan_cancellation_answers jsonb not null default '{}'::jsonb;

create table if not exists workflow_plan_cancellation_answers (
  plan_kind text generated always as ('plan'::text) stored not null,
  plan_id text not null,
  plan_version bigint not null,
  request_body jsonb not null,
  answer jsonb not null,
  event_id bigint not null,
  primary key (plan_id, plan_version),
  foreign key (plan_kind, plan_id) references workflow_nodes (kind, id) on delete cascade
);

alter table workflow_plan_cancellation_answers add column if not exists event_ids bigint[] not null default '{}';

insert into workflow_plan_cancellation_answers (plan_id, plan_version, request_body, answer, event_id, event_ids)
select plan.id, saved.key::bigint, saved.value->'body', saved.value->'record', (saved.value->>'event_id')::bigint,
       array(select e::bigint from jsonb_array_elements_text(coalesce(saved.value->'event_ids', '[]'::jsonb)) e)
from workflow_nodes plan, jsonb_each(plan.plan_cancellation_answers) saved
where plan.kind = 'plan'
on conflict (plan_id, plan_version) do nothing;
