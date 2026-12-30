-- The projects that are public in production now, for -public-projects: one line of JSON, which is the file.
-- Only public keys are read, so the file never holds the key of a private project.
--   psql "$PRODUCTION_READ_DSN" -XAtq -v ON_ERROR_STOP=1 -f public-projects.sql >public-projects.json
begin transaction read only;
select json_build_object(
  'read_at', to_char(now() at time zone 'utc', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'),
  'public_projects', coalesce(json_agg(key order by key), '[]'))
from projects where visibility = 'public';
commit;
