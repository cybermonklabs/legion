#!/usr/bin/env bash
# corpus-copy.sh's last stage: check that pg_textsearch works on the restored copy, and leave the
# copy as it was. It creates the extension where no migration did, builds a bm25 index on issue
# titles, prints one report line naming the extension's version, and rolls all of it back.
#
# A migration can already have created the extension. A restored index may depend on it,
# so roll back only the probe's work. Its own connection needs time to index all titles.
#
#   corpus-copy-probe.sh PG_BIN DATABASE_URL
set -euo pipefail
[[ $# == 2 ]] || { echo 'usage: corpus-copy-probe.sh PG_BIN DATABASE_URL' >&2; exit 2; }
pg_bin=$1 database_url=$2
PGOPTIONS='-c statement_timeout=0' "$pg_bin/psql" -XqAt --no-password --set=ON_ERROR_STOP=1 --set=VERBOSITY=terse "$database_url" <<'SQL'
BEGIN;
CREATE EXTENSION IF NOT EXISTS pg_textsearch;
CREATE INDEX copy_run_probe_bm25 ON public.issues USING bm25 (title) WITH (text_config = 'english');
SELECT jsonb_build_object('kind','textsearch','extension',extname,'version',extversion,
  'index','copy_run_probe_bm25') FROM pg_extension WHERE extname = 'pg_textsearch';
ROLLBACK;
SQL
