set local lock_timeout = '23s';

alter table public.graph_tuples add column from_rule_project text, add column to_rule_project text;
alter table public.graph_tuples add column from_check_rule_project text, add column to_check_rule_project text;
alter table public.graph_tuples add column from_source_rule_project text, add column to_source_rule_project text;
