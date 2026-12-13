set local lock_timeout = '16s';

alter table public.comments add column rule_project text;
