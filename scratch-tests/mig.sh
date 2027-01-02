# mig.sh <db> <binary...>: make a database, migrate it with each binary in turn, dump its schema
set -eu
dsn() { printf "%s/%s?%s" "${LEGION_TEST_PG_DSN%/*}" "$1" "${LEGION_TEST_PG_DSN##*\?}"; }
db=$1; shift
psql "$(dsn postgres)" -qAtc "drop database if exists $db with (force)" -c "create database $db" 2>/dev/null
psql "$(dsn "$db")" -qAtc "create extension if not exists vector" 2>/dev/null || true
for b in "$@"; do DATABASE_URL="$(dsn "$db")" "$b" migrate > "$TMPDIR/t10504/mig-$db-$(basename "$b").log" 2>&1 || { echo "migrate by $b failed"; tail -3 "$TMPDIR/t10504/mig-$db-$(basename "$b").log"; }; done
pg_dump --schema-only --no-owner "$(dsn "$db")" | grep -v '^\\\(un\)\?restrict' > "$TMPDIR/t10504/schema-$db.sql"
psql "$(dsn "$db")" -Atc "select count(*), max(version) from schema_migrations" 2>/dev/null || true
wc -l "$TMPDIR/t10504/schema-$db.sql"
