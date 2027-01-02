-- 20270101182000_component_time_columns.up.sql: the columns of components for the values of component_facts: when a component was
-- made, when it last changed and the digest that tells a change. 20270101182001 fills them.
--
-- The release before this one names no column of the three, so it goes on beside them. A rollback is an image rollback.
set local lock_timeout = '500ms';

alter table public.components
  add column made_at timestamptz,
  add column changed_at timestamptz,
  add column digest text;

grant select (made_at, changed_at, digest) on public.components to dispatch_reader;
