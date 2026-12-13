set local lock_timeout = '16s';

alter table public.issue_links add column rule_project text, add column target_rule_project text;
