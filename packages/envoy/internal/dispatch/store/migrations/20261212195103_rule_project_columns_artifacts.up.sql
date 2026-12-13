set local lock_timeout = '23s';

alter table public.artifacts add column rule_project text;
