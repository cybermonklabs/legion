-- Retries need the original answer even after a later plan version is selected.
-- Keep this table on an image rollback so a later rollout can still replay accepted cancellations.

create table workflow_plan_cancellation_answers (
  plan_kind text generated always as ('plan'::text) stored not null,
  plan_id text not null,
  plan_version bigint not null,
  request_body jsonb not null,
  answer jsonb not null,
  event_id bigint not null,
  primary key (plan_id, plan_version),
  foreign key (plan_kind, plan_id) references workflow_nodes (kind, id) on delete cascade
);
