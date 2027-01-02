-- The row of kind judgement in merge_bot_marks stores when the first merge bot group of its repository passed.
-- 20270101190418 fills the column and keeps it, so this file adds it alone: one table under a short lock_timeout.
set local lock_timeout = '3s';
alter table merge_bot_marks add column first_group_at timestamptz;
grant select (first_group_at) on public.merge_bot_marks to dispatch_reader;
