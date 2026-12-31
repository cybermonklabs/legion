-- A row of merge_bot_judgements stores when the first merge bot group of its repository passed. 20261231004718 fills
-- the column and keeps it, so this file adds it alone: one table under a short lock_timeout.
set local lock_timeout = '3s';
alter table merge_bot_judgements add column first_group_at timestamptz;
grant select (first_group_at) on public.merge_bot_judgements to dispatch_reader;
