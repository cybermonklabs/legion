-- owner: platform
-- The registration refusal of a build at owner-lock protocol 0.
create or replace function public.owner_lock_legacy_registration() returns trigger language plpgsql as $$
begin
  raise exception using
    message = pg_catalog.format('%s refuses owner-lock protocol 0; use a build that carries 91be99d7ce57 or later (the rollback floor in docs/site/src/content/docs/dispatch/server/processes.md)', tg_table_name);
end $$;
