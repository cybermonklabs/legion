set local lock_timeout = '16s';

alter table public.comment_blocks add column rule_project text;
