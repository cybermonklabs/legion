-- The projects of the credential that sent a post, where the post's row does not record them: a row records the
-- project of a credential that is held to one, and no list of any other.
-- The column is empty where the credential lists no project. It is null where the post's row records the project, on every
-- later try, and in each row of a build before it.
set local lock_timeout = '3s';

alter table public.delivery_intents add column writer_projects text[];

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (writer_projects) on public.delivery_intents to dispatch_reader;
  end if;
end
$$;
