#!/usr/bin/env bash
# Exercise vector-set-night.sh without a Postgres: a stand-in pg_dump records each call's arguments
# and writes, as pg_dump --compress=gzip does, a gzipped dump of its table holding one COPY block.
# The cases hold the night to the layout corpus-copy.sh reads (one <table>.sql.gz in
# DIR/YYYY-MM-DD for each table of corpus-copy-tables.txt and of the vector set catalog that
# corpus-copy.sh loads), and a failed or refused run to leaving no night, whole or in part.
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
mkdir "$work/bin" "$work/out"
export NIGHT_TEST_WORK="$work"
database_url='postgres://tester@127.0.0.1:5999/seed?sslmode=disable'

cat > "$work/bin/pg_dump" <<'FAKE'
#!/usr/bin/env bash
set -euo pipefail
work=$NIGHT_TEST_WORK
# One write for the whole line: the night dumps several tables at once, and an append of this
# size is atomic, where three writes of one line could interleave with another dump's.
printf 'pg_dump%s\n' "$(printf ' %s' "$@")" >> "$work/calls"
table= file=
while (($#)); do
  case $1 in
    --table=public.*) table=${1#--table=public.} ;;
    --file) file=$2; shift ;;
  esac
  shift
done
if [[ $table == "${NIGHT_TEST_MISSING:-}" ]]; then
  printf 'pg_dump: error: no matching tables were found for pattern "public.%s"\n' "$table" >&2
  exit 1
fi
printf 'CREATE TABLE public.%s (id integer);\nCOPY public.%s (id) FROM stdin;\n1\n\\.\n' "$table" "$table" | gzip -n > "$file"
FAKE
chmod +x "$work/bin/pg_dump"

mapfile -t inventory < "$here/corpus-copy-tables.txt"
set_tables=(embedding_sets embedding_set_rows embedding_set_moves)
# The night's tables are corpus-copy.sh's own: its inventory and the catalog's tables it loads.
grep -Fxq "set_tables=(${set_tables[*]})" "$here/corpus-copy.sh" ||
  { printf 'FAIL: corpus-copy.sh loads other vector set tables than %s\n' "${set_tables[*]}" >&2; exit 1; }
expected=$(printf '%s.sql.gz\n' "${inventory[@]}" "${set_tables[@]}" | LC_ALL=C sort)

status=0
run_night() {
  : > "$work/calls"
  status=0
  DATABASE_URL=$database_url bash "$here/vector-set-night.sh" --pg-bin "$work/bin" --out "$work/out" "$@" \
    > "$work/stdout" 2> "$work/err" || status=$?
}
case_name=
fail() {
  printf 'FAIL: %s (exit %s)\n' "$case_name" "$status" >&2
  cat "$work/err" "$work/stdout" >&2
  exit 1
}
pass() { printf 'PASS: %s\n' "$case_name"; }
# night_files NIGHT prints the names of the files of NIGHT's directory, sorted.
night_files() { (cd -- "$work/out/$1" && printf '%s\n' * | LC_ALL=C sort); }
# only_nights NIGHT... succeeds when --out holds the directories NIGHT... and nothing else, a
# hidden directory included.
only_nights() {
  local entries
  entries=$(shopt -s dotglob nullglob; cd -- "$work/out" && printf '%s\n' *)
  [[ $entries == "$(printf '%s\n' "$@")" ]]
}
# dumped TABLE succeeds when pg_dump wrote TABLE's file of the night, from the database the run
# names, with the options the copy Job's round trip dumps a table with.
dumped() {
  grep -Fxq -- "pg_dump --dbname $database_url --table=public.$1 --no-owner --no-privileges --compress=gzip --file $2/$1.sql.gz" "$work/calls"
}

case_name='a night holds a file of each export table and of each table of the vector set catalog, in the layout corpus-copy.sh reads'
run_night --night 2026-01-01
[[ $status == 0 && $(tail -n 1 "$work/stdout") == "$work/out/2026-01-01" ]] &&
  [[ $(night_files 2026-01-01) == "$expected" ]] && only_nights 2026-01-01 &&
  [[ $(grep -c '' "$work/calls") == $((${#inventory[@]} + ${#set_tables[@]})) ]] || fail
partial=$(sed -nE 's#^pg_dump .* --file (.*)/schema_migrations\.sql\.gz$#\1#p' "$work/calls")
[[ $partial == "$work/out/.2026-01-01."* ]] || fail
for table in "${inventory[@]}" "${set_tables[@]}"; do
  [[ $(gunzip -c -- "$work/out/2026-01-01/$table.sql.gz") == *$'\nCOPY public.'"$table"$' (id) FROM stdin;\n1\n\\.' ]] &&
    dumped "$table" "$partial" || fail
done
pass

case_name='a night that exists is refused and left as it is'
before=$(night_files 2026-01-01)
run_night --night 2026-01-01
[[ $status == 1 && ! -s $work/calls && $(night_files 2026-01-01) == "$before" ]] &&
  grep -Fq 'night 2026-01-01 already exists' "$work/err" && only_nights 2026-01-01 || fail
pass

case_name='a table pg_dump cannot dump leaves no night and no part of one'
NIGHT_TEST_MISSING=embedding_set_moves run_night --night 2026-01-02
[[ $status == 1 && ! -e $work/out/2026-01-02 ]] && grep -Fq 'could not dump public.embedding_set_moves' "$work/err" &&
  only_nights 2026-01-01 || fail
pass

case_name='the night defaults to the date in UTC'
today=$(date -u +%F)
run_night
[[ $status == 0 && $(tail -n 1 "$work/stdout") == "$work/out/$today" && $(night_files "$today") == "$expected" ]] || fail
rm -rf -- "${work:?}/out/$today"
pass

case_name='an invalid night, a missing value or a missing database is a usage error that dumps nothing'
for arguments in '--night 2026-13-01x' '--night 2026-01-03 --out'; do
  # shellcheck disable=SC2086 # each entry is a list of arguments
  run_night $arguments
  [[ $status == 2 && ! -s $work/calls ]] || fail
done
: > "$work/calls"
status=0
DATABASE_URL='' bash "$here/vector-set-night.sh" --pg-bin "$work/bin" --out "$work/out" --night 2026-01-03 \
  > "$work/stdout" 2> "$work/err" || status=$?
[[ $status == 2 && ! -s $work/calls ]] && grep -Fq 'DATABASE_URL must name the Postgres to dump' "$work/err" &&
  only_nights 2026-01-01 || fail
pass
