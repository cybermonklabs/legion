set local lock_timeout = '16s';

alter table public.document_block_texts add column rule_project text;
