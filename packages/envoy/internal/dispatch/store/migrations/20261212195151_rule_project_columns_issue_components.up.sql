set local lock_timeout = '16s';

alter table public.issue_components add column rule_project text;
