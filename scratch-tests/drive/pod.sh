#!/usr/bin/env bash
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
script=$1; name=$2
dsn() { printf "%s/%s?%s" "${LEGION_TEST_PG_DSN%/*}" "$1" "${LEGION_TEST_PG_DSN##*\?}"; }
admin=$(dsn postgres)
psql "$admin" -qAtc "drop database if exists $name with (force)" -c "create database $name"
psql "$(dsn "$name")" -qAtc "create extension if not exists vector" || true
work=$(mktemp -d "$TMPDIR/t10504/run-$name.XXXX")
echo "work $work"
cd "$here"
DATABASE_URL="$(dsn "$name")" WORK=$work ROOT=$LEGION_WORKSPACE BINS=${BINS:-$TMPDIR/t10504/bin} bun "$here/$script"
