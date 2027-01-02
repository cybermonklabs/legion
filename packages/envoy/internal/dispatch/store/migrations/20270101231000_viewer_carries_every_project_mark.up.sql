-- 20270101231000_viewer_carries_every_project_mark.up.sql: who sees every project reads the rows that are for such readers.
--
-- A row whose second projects hold '*' is for readers of every project. Four tables have a rule that lets such a reader in.
-- The others compare the row's second projects with the projects of the reader, which never held the mark. So once a project
-- is private, nobody reads the row there, and nobody writes one.
--
-- An open viewer gets the mark while nothing is private, and then only while the keys that the server installed name every
-- project. A limited person gets none, and nor does an agent whose list lacks a private project. No viewer gets '!'.
-- The server still may not install a mark itself (store.Prepare): only this function adds it.
--
-- This replaces one function. It neither reads nor locks any table.
create or replace function public.dispatch_viewer_projects() returns text[]
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select case
    when current_setting('dispatch.viewer_open', true) is distinct from 'true' then installed.keys
    when not public.dispatch_privacy_active()
      then installed.keys || array(
        select p.key from public.projects p
        where not exists (select from unnest(installed.keys) installed_key where installed_key = p.key)) || '*'::text
    when public.dispatch_projects_cover_all(installed.keys) then installed.keys || '*'::text
    else installed.keys
  end
  from (select coalesce(string_to_array(nullif(current_setting('dispatch.viewer_sees', true), ''), ','), '{}'::text[]) as keys) installed
$$;
