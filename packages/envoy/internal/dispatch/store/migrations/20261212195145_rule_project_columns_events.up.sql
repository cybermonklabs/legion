set local lock_timeout = '20s';

alter table public.events add column rule_project text;
alter table public.events add column source_rule_project text;
