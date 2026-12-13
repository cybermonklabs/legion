set local lock_timeout = '23s';

alter table public.graph_nodes add column rule_project text, add column check_rule_project text;
alter table public.graph_nodes add column source_rule_project text;
