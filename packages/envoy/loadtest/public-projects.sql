-- The projects that are public in production now, for -public-projects: one line of JSON, which is the file.
-- Only public keys are read, so the file never holds the key of a private project, nor of one whose switch to
-- private stands: the server hides it although its visibility is still public (store.HiddenProjectSQL).
--   psql "$PRODUCTION_READ_DSN" -XAtq -v ON_ERROR_STOP=1 -f public-projects.sql >public-projects.json
begin transaction read only;
-- A login from which row security hides rows is refused: a project whose switch to private it cannot see would be
-- listed as public. PostgreSQL's own refusal, row_security = off, also refuses a login whose policy hides nothing.
do $$
begin
  if exists (
    select from (values ('public.projects'::regclass), ('public.project_privacy_preparations'::regclass)) t(held)
    where row_security_active(t.held)
      and (public.dispatch_request_role() or not exists (select from pg_policy p where p.polrelid = t.held
        and p.polname = 'dispatch_other_roles' and p.polpermissive and p.polroles = '{0}'))
  ) then
    raise exception 'row security can hide rows of projects or project_privacy_preparations from this login, so its list would be wrong';
  end if;
end $$;
select json_build_object(
  'read_at', to_char(now() at time zone 'utc', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'),
  'public_projects', coalesce(json_agg(key order by key), '[]'))
from projects p where p.visibility = 'public'
  and not coalesce((select latest.state <> 'cancelled' from project_privacy_preparations latest
    where latest.project_key = p.key order by latest.revision desc limit 1), false);
commit;
