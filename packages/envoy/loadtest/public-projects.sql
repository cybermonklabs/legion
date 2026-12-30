-- The projects that are public in production now, for -public-projects: one line of JSON, which is the file.
-- Only public keys are read, so the file never holds the key of a private project, nor of one whose switch to
-- private stands: the server hides it although its visibility is still public (store.HiddenProjectSQL).
--   psql "$PRODUCTION_READ_DSN" -XAtq -v ON_ERROR_STOP=1 -f public-projects.sql >public-projects.json
begin transaction read only;
select json_build_object(
  'read_at', to_char(now() at time zone 'utc', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'),
  'public_projects', coalesce(json_agg(key order by key), '[]'))
from projects p where p.visibility = 'public'
  and not coalesce((select latest.state <> 'cancelled' from project_privacy_preparations latest
    where latest.project_key = p.key order by latest.revision desc limit 1), false);
commit;
