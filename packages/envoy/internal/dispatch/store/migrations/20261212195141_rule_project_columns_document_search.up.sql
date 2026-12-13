set local lock_timeout = '16s';

alter table public.document_search add column rule_project text;
