set local lock_timeout = '16s';

alter table public.ask_block_refs add column rule_project text;
