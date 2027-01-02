-- A row of pull_request_heads says whether the merge bot's record of its first readiness misses history. 20270101190418
-- reads the column, so this file adds it alone: one table under a short lock_timeout.
set local lock_timeout = '3s';
-- The constant default changes the catalog alone.
-- squawk-ignore adding-field-with-default
alter table pull_request_heads add column merge_bot_readiness_history_incomplete boolean not null default false;
grant select (merge_bot_readiness_history_incomplete) on public.pull_request_heads to dispatch_reader;
