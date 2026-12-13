set local lock_timeout = '16s';

alter table public.artifact_versions add column rule_project text;
