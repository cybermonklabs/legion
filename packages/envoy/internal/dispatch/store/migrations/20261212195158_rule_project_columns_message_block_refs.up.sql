set local lock_timeout = '16s';

alter table public.message_block_refs add column rule_project text;
alter table public.message_block_refs add column source_rule_project text;
