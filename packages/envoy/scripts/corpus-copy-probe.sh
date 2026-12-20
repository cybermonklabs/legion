#!/usr/bin/env bash
# corpus-copy.sh's last stage: check that pg_textsearch works on the restored copy, and leave the
# copy as it was. It creates the extension where no migration did, builds a bm25 index on issue
# titles, prints one report line naming the extension's version, and rolls all of it back.
#
# The restore has already applied production's recorded migrations, and 20261208053027 creates
# pg_textsearch, so on every current night the extension is there before this runs: hence
# `if not exists`. A copy's own bm25 indexes depend on the extension, so the probe never drops it;
# the rollback removes the probe's index, and the extension too where the probe made it.
#
#   corpus-copy-probe.sh PG_BIN DATABASE_URL
#
# corpus-copy-probe.test.sh runs it against a real PostgreSQL with pg_textsearch preloaded.
set -euo pipefail
[[ $# == 2 ]] || { echo 'usage: corpus-copy-probe.sh PG_BIN DATABASE_URL' >&2; exit 2; }
pg_bin=$1 database_url=$2
"$pg_bin/psql" -XqAt --no-password --set=ON_ERROR_STOP=1 --set=VERBOSITY=terse "$database_url" <<'SQL'
BEGIN;
CREATE EXTENSION pg_textsearch;
CREATE INDEX copy_run_probe_bm25 ON public.issues USING bm25 (title) WITH (text_config = 'english');
SELECT jsonb_build_object('kind','textsearch','extension',extname,'version',extversion,
  'index','copy_run_probe_bm25') FROM pg_extension WHERE extname = 'pg_textsearch';
DROP INDEX public.copy_run_probe_bm25;
DROP EXTENSION pg_textsearch;
COMMIT;
SQL
