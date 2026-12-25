-- A plan keeps each accepted cancellation write by document version, along with its answer and
-- event ID. A retry reads the original answer after a newer plan version replaces the active one.
-- The default leaves earlier writers able to insert and update plans on the expanded schema.
-- Roll back the image alone before enabling reasoned writes. Keep the column on any rollback so
-- switching forward can replay accepted cancellations. Drop it only if that history is obsolete.

alter table workflow_nodes add column plan_cancellation_answers jsonb not null default '{}'::jsonb;
