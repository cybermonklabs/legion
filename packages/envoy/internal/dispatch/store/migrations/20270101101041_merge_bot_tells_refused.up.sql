-- merge_bot_tells.refused: null where the notice was sent, else the words of the refusal: GitHub
-- refused the comment on a pull request for good (a locked pull request, or an App that may not write
-- there), or the merge bot has no GitHub client or repository name to send it with. The row still
-- ends the notice's turn, since each further try would get the same answer, but the staging's page
-- shows the notice as not told. The tell writes it, and mergebotstore's day reads and ForkToldTx
-- read it.
--
-- Rollout: a nullable column rewrites no row, and the release before this one names its columns in
-- every insert. That release reads no such column and counts each row as told. The catalog change
-- holds merge_bot_tells ACCESS EXCLUSIVE for its catalog write, and it locks no other table (README,
-- busy_tables.txt). The way back is an image rollback, or the .down.sql file.
set local lock_timeout = '3s';
alter table public.merge_bot_tells add column refused text;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (refused) on public.merge_bot_tells to dispatch_reader;
  end if;
end
$$;
