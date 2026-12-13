set local lock_timeout = '16s';

alter table public.refs add column from_rule_project text, add column to_rule_project text;
alter table public.refs add column from_source_rule_project text, add column to_source_rule_project text;
alter table public.refs add column to_check_rule_project text;
