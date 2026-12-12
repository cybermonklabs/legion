#!/usr/bin/env bash
# Write a night of the evaluation export from a Postgres: one gzipped pg_dump file for each table
# that the export of dispatch://INFRA-5539 lists (corpus-copy-tables.txt, the list corpus-copy.sh
# keeps) and for each table of the vector set catalog (embedding_sets, embedding_set_rows and
# embedding_set_moves), in the layout corpus-copy.sh restores. So a copy can be restored from a
# seeded database on which a build moved search to a set of the new store (dispatch://INFRA-5538,
# the check cc-copy-run), as it will be from production's export once that carries the catalog.
# Only a seeded or otherwise synthetic database may be written this way: the night holds every row
# of the tables it dumps.
#
# Usage: DATABASE_URL=postgres://... vector-set-night.sh --out DIR [--night YYYY-MM-DD] [--pg-bin DIR]
# DATABASE_URL: the Postgres to dump. pg_dump is given it without its password, and the password in
#   PGPASSWORD (lib/pg-url.sh).
# --out DIR: the directory corpus-copy.sh --source reads; the night is written to DIR/YYYY-MM-DD.
# --night YYYY-MM-DD: the night's date, today in UTC by default. A night that exists is refused.
# --pg-bin DIR: PostgreSQL binaries (otherwise use PG_BIN, or find pg_config on PATH).
# Each file is pg_dump --table=public.<table> --no-owner --no-privileges --compress=gzip, as the
# copy Job's round trip dumps its tables. The files are written into a hidden directory beside the
# night and moved into place once every one is whole, so corpus-copy.sh never chooses a night in
# part; a failure leaves no night. The last stdout line on success is the night's directory.
set -euo pipefail
set +x
umask 077

fail() { printf 'vector-set-night: %s\n' "$*" >&2; exit 1; }
usage_error() { printf 'vector-set-night: %s\nSee the usage in vector-set-night.sh.\n' "$*" >&2; exit 2; }

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
table_list="$here/corpus-copy-tables.txt"
[[ -f $table_list && -r $table_list ]] && mapfile -t tables < "$table_list" &&
  ((${#tables[@]})) || fail 'cannot read a nonempty corpus-copy-tables.txt'
# The catalog's tables, which corpus-copy.sh loads when a night holds all three (its set_tables).
tables+=(embedding_sets embedding_set_rows embedding_set_moves)
for table in "${tables[@]}"; do
  [[ $table =~ ^[a-z_]+$ ]] || fail 'invalid table name in corpus-copy-tables.txt'
done

out= night= pg_bin=${PG_BIN:-}
while (($#)); do
  case $1 in
    --out|--night|--pg-bin) [[ -n ${2:-} && $2 != --* ]] || usage_error "missing value for $1" ;;
    *) usage_error "unknown argument: $1" ;;
  esac
  case $1 in
    --out) out=$2 ;;
    --night) night=$2 ;;
    --pg-bin) pg_bin=$2 ;;
  esac
  shift 2
done
[[ -n $out ]] || usage_error '--out is required'
[[ -d $out ]] || usage_error '--out is not a directory'
[[ -n ${DATABASE_URL:-} ]] || usage_error 'DATABASE_URL must name the Postgres to dump'
if [[ -z $night ]]; then night=$(date -u +%F); fi
[[ $night =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}$ ]] || usage_error 'expected --night YYYY-MM-DD'
if [[ -z $pg_bin ]]; then pg_bin=$(pg_config --bindir); fi
[[ -x $pg_bin/pg_dump ]] || fail "$pg_bin/pg_dump is required"
destination="${out%/}/$night"
[[ ! -e $destination ]] || fail "night $night already exists in $out"

# shellcheck source-path=SCRIPTDIR source=lib/pg-url.sh
. "$here/lib/pg-url.sh"

partial=$(mktemp -d "${out%/}/.$night.XXXXXX")
trap 'rm -rf -- "$partial"' EXIT

# dump_table URL TABLE: pg_url_run hands the URL without its password as the first argument.
dump_table() {
  "$pg_bin/pg_dump" --dbname "$1" --table="public.$2" --no-owner --no-privileges \
    --compress=gzip --file "$partial/$2.sql.gz"
}
# The tables are dumped a few at a time: each pg_dump takes a snapshot of its own and the tables
# share nothing, and the seeded embeddings and embedding_set_rows take most of a night's time.
# A started dump is always waited for before the night is judged, so the EXIT trap never removes
# $partial under a pg_dump that is still writing into it.
dump_at_once=4
started=() dumping=()
await_dumps() {
  local index failed=''
  for index in "${!started[@]}"; do
    if wait "${started[index]}"; then
      printf 'Dumped public.%s\n' "${dumping[index]}" >&2
    elif [[ -z $failed ]]; then
      failed=${dumping[index]}
    fi
  done
  started=() dumping=()
  [[ -z $failed ]] || fail "could not dump public.$failed"
}
for table in "${tables[@]}"; do
  pg_url_run "$DATABASE_URL" dump_table "$table" &
  started+=("$!")
  dumping+=("$table")
  ((${#started[@]} < dump_at_once)) || await_dumps
done
await_dumps
mv -T -- "$partial" "$destination"
trap - EXIT
printf '%s\n' "$destination"
