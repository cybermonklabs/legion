set local lock_timeout = '16s';

alter table public.comment_block_texts add column rule_project text;
