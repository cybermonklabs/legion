#!/usr/bin/env bash
set -euo pipefail
dir=$1 db=$2 log=$(mktemp)
base=$(ls "$dir" | grep '_baseline.up.sql$')
covered=$(mktemp); grep -oP '^-- pgmigrate:covers \K\S+' "$dir/$base" | sort > "$covered"
server=${LEGION_TEST_PG_DSN%/*} query=""
case "$LEGION_TEST_PG_DSN" in *\?*) query="?${LEGION_TEST_PG_DSN#*\?}";; esac
psql "$LEGION_TEST_PG_DSN" -qc "drop database if exists $db" -c "create database $db"
for f in "$base" $(ls "$dir" | grep '\.up\.sql$' | sort | comm -23 - "$covered" | grep -vx "$base"); do
  flags=(-1); grep -qiP '^\s*(create|drop|reindex)\b.*\bconcurrently\b' "$dir/$f" && flags=()
  psql "$server/$db$query" -q -v ON_ERROR_STOP=1 "${flags[@]}" -f "$dir/$f" >"$log" 2>&1 || { echo "FAILED $f"; grep -m2 ERROR "$log"; }
done
