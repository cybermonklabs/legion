set local lock_timeout = '16s';

alter table public.document_blocks add column rule_project text;
