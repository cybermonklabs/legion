set local lock_timeout = '16s';

alter table public.messages add column rule_project text;
