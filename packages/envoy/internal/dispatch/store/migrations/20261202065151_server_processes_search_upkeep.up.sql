-- Current servers register after-commit upkeep capability; the release before omits the
-- column and receives zero. The constant default does not rewrite a registered process.
set local lock_timeout = '500ms';

alter table public.server_processes add column search_upkeep smallint not null default 0;
