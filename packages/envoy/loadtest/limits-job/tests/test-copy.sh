#!/usr/bin/env bash
# test-copy.sh [CASE...]: script tests of the copy of the settled template (copy.sh) and of lib.sh's
# bucket functions, in the issue pod, with no database. The functions run as run.sh runs them, with
# three things replaced: Cloud Storage by fake-gcs.py on 127.0.0.1 (gcs_curl sends there, every other
# word of each call unchanged), the stack's Postgres by stubs of stack, q, qf and psql that record
# their calls and answer as a test sets, and nothing else; moto's file store runs from its pinned
# environment (uvx, as start_file_store runs it). Each case prints PASS or FAIL with its log; the run
# exits 1 if any case fails. JOB_DIR names the Job scripts to test (default: this directory's
# parent), which controls.sh points at a copy with one rule broken.
set -uo pipefail
export PYTHONDONTWRITEBYTECODE=1
JOB=${JOB_DIR:-$(cd "$(dirname "$0")/.." && pwd)}
TESTS=$(cd "$(dirname "$0")" && pwd)
WORK=$(mktemp -d "${TMPDIR:-/tmp}/copy-tests.XXXXXX")
mkdir -p "$WORK/gcs"
python3 "$TESTS/fake-gcs.py" "$WORK/gcs" > "$WORK/gcs.out" 2>&1 &
GCS_PID=$!
trap 'kill "$GCS_PID" 2> /dev/null; rm -rf "$WORK"' EXIT
GCS_PORT=''
for _ in $(seq 1 100); do
  GCS_PORT=$(sed -n 's/^PORT //p' "$WORK/gcs.out")
  [ -n "$GCS_PORT" ] && break
  sleep 0.1
done
[ -n "$GCS_PORT" ] || { cat "$WORK/gcs.out"; echo "fake-gcs.py reported no port"; exit 1; }

# functions_of FILE NAME...: the definitions of the named functions of FILE, for eval: a one-line
# definition, or the lines from "NAME() {" to the next line that is "}" alone.
functions_of() {
  local file=$1 name
  shift
  for name in "$@"; do
    awk -v n="$name() {" '!on && index($0, n) == 1 { print; if ($0 ~ /[{]$/) { on = 1; next } exit } on { print; if ($0 == "}") exit }' "$file"
  done
}

want() { grep -qF -- "$2" <<< "$1" || { echo "MISSING: $2"; return 1; }; }
want_not() { ! grep -qF -- "$2" <<< "$1" || { echo "UNEXPECTED: $2"; return 1; }; }

# job_env NAME: the variables and functions run.sh has when it calls copy.sh, under $WORK/NAME, with
# the stubs: stack, q and qf append their calls to $ROOT/calls; q answers through q_answer, qf
# through the files $ROOT/catalog.jsonl and $ROOT/clone.jsonl; $PGBIN/psql answers $ROOT/kept-answer.
job_env() {
  ROOT=$WORK/$1
  mkdir -p "$ROOT/lt/pg/data" "$ROOT/lt/bin" "$ROOT/in" "$ROOT/out/02-template" "$ROOT/out/03-writes" "$ROOT/tmp" "$ROOT/pgbin" "$ROOT/src"
  P=IR LOADTEST_ROOT=$ROOT/lt IN=$ROOT/in OUT=$ROOT/out BIN=$ROOT/lt/bin TMPDIR=$ROOT/tmp SRC=$ROOT/src
  BUCKET=theorem-build-io OUT_OBJECTS=out/infra/infra-7290/test/pod/ PHASE_DIR=$ROOT/out/02-template PGBIN=$ROOT/pgbin
  FAILED_CHECKS=() FILE_STORE_BUCKET=loadtest-files RUN_ID=test POD_NAME=test-pod
  export TMPDIR
  eval "$(functions_of "$JOB/lib.sh" say fail urlenc get_object object_meta put_object upload verdict file_store_env drains one_source_settle)"
  eval "$(sed -n -e '/^DRAIN_TABLES=/p' -e '/^FILE_TEXT_UNTRIED=/p' -e '/^declare -gA DRAIN_UNWAITED=(/,/^)/p' "$JOB/lib.sh")"
  # The file store's environment lines as start_file_store writes them, read from lib.sh itself.
  DISPATCH_ENV_BASE=$ROOT/dispatch-base.env
  grep -E '^(AWS_REGION|AWS_ACCESS_KEY_ID|AWS_SECRET_ACCESS_KEY)=' "$JOB/lib.sh" > "$DISPATCH_ENV_BASE"
  eval "$(functions_of "$JOB/run.sh" template_gates v1same_subids_say)"
  # shellcheck source=../kept-settle.sh
  source "$JOB/kept-settle.sh"
  # shellcheck source=../copy.sh
  source "$JOB/copy.sh"
  : > "$ROOT/calls"
  stack() { echo "stack $*" >> "$ROOT/calls"; stack_answer "$@"; }
  stack_answer() { :; }
  q() { echo "q $1 ${2%%$'\n'*}" >> "$ROOT/calls"; q_answer "$@"; }
  qf() {
    echo "qf $1 $(basename "$2")" >> "$ROOT/calls"
    case $2 in */catalog.sql) cat "$ROOT/catalog.jsonl" ;; esac
  }
  # compare_physical.py read is CompareRule's, tested by its own suite; here its output is given.
  physical_measures() { echo "physical_measures $1" >> "$ROOT/calls"; cat "$ROOT/measures.txt"; }
  pg_port() { echo 5432; }
  pg_url() { echo "postgres://postgres@127.0.0.1:5432/$1?sslmode=disable"; }
  here=$JOB
  echo on > "$ROOT/autovacuum"
  gcs_curl() {
    local from=https://storage.googleapis.com to=http://127.0.0.1:$GCS_PORT a
    local -a args=()
    for a in "$@"; do args+=("${a/"$from"/"$to"}"); done
    curl -fsS --retry 5 --retry-all-errors "${args[@]}"
  }
  IDENTITY_SERVER='{"version": "PostgreSQL 18.7 (test)", "server_version_num": 180007, "settings": {"max_connections": "800", "shared_buffers": "131072", "shared_preload_libraries": "pg_textsearch,pg_stat_statements"}}'
  IDENTITY_EXT='{"vector": {"installed": "0.8.1", "available": "0.8.1"}}'
  printf '#!/bin/sh\ncat "%s"\n' "$ROOT/kept-answer" > "$PGBIN/psql" && chmod +x "$PGBIN/psql"
  printf '#!/bin/sh\necho "%s"\n' "$ROOT/share" > "$PGBIN/pg_config" && chmod +x "$PGBIN/pg_config"
  mkdir -p "$ROOT/share/extension" && touch "$ROOT/share/extension/pg_visibility.control" "$ROOT/share/extension/pgstattuple.control"
  echo 'kept=present asks=2 rows=2 missing=0 marks=0 pending=0 definitions=1 storages=1 epoch=1 newest_count_age_s=9 settled=t' > "$ROOT/kept-answer"
}

q_answer() {
  case $2 in
    "show pg_stat_statements.max") echo 10000 ;;
    *"'version', version()"*) echo "$IDENTITY_SERVER" ;;
    *"from pg_extension e"*) echo "$IDENTITY_EXT" ;;
    "alter system set autovacuum = off") echo off > "$ROOT/autovacuum" ;;
    "alter system reset autovacuum") echo on > "$ROOT/autovacuum" ;;
    "show autovacuum") cat "$ROOT/autovacuum" ;;
    *"backend_type = 'autovacuum worker'"*) echo 0 ;;
    "select version()") echo "PostgreSQL 18.7 (test)" ;;
    "show shared_preload_libraries") echo "pg_textsearch,pg_stat_statements" ;;
    "select max(version) from schema_migrations") echo 20261201000000 ;;
    *pg_database_size*) echo 4096 ;;
    *"select v.artifact_id"*) echo "a1 versions=3 owner=PRJA-1 slug=spec" ;;
    *) : ;;
  esac
}

# fixture_job: the staged inputs, the base binary's record and the run's own cluster files of a run
# at base ccd91893, its counted relations, and the physical readings its stubs answer.
fixture_job() {
  BASE=ccd91893fa34555c182f7d76a900ce083359971d HEAD=f98ad18bfd4b4450651e43e4d316429197eb8cc0
  MEASURE=15f1e19d5698a2c012ebb1d3461ba1a8e654def3 RNG_SEED=20261203 SCRIPTS_COMMIT=0123456789abcdef0123456789abcdef01234567
  printf '{"shapes": 3}\n' > "$IN/shapes.json"
  printf '{"documents":[],"coverage":[],"steps":[]}\n' > "$IN/writes.json"
  printf '{"key":"PRJA-1"}\n' > "$IN/links-read.jsonl"
  printf '{"cohort":["PRJA-1","PRJA-2"],"variants":[]}\n' > "$IN/workload.json"
  printf '# counted\npublic.issues\npublic.issue_backlink_counts\npg_catalog.pg_class\n' > "$IN/counted-relations.txt"
  INPUTS=$(for n in shapes.json writes.json links-read.jsonl workload.json counted-relations.txt; do echo "$n test/$n 1 $(sha256sum "$IN/$n" | cut -d' ' -f1)"; done)
  WORKLOAD=$IN/workload.json LINKS_READ=$IN/links-read.jsonl TARGETS=$IN/targets.json FILLER=$PHASE_DIR/filler.json
  printf '{"dispatch_binary_sha256":"%s","newest_migration":"20261201000000"}\n' "$(printf base | sha256sum | cut -d' ' -f1)" > "$BIN/dispatch-base.json"
  echo loadgen > "$BIN/loadgen"
  echo 'port = 5432 # the run'"'"'s own' > "$LOADTEST_ROOT/pg/data/postgresql.conf"
  for f in postgresql.auto.conf pg_hba.conf pg_ident.conf; do echo "the run's own $f" > "$LOADTEST_ROOT/pg/data/$f"; done
  echo 'the run cluster' > "$LOADTEST_ROOT/pg/data/RUN_CLUSTER"
  TEMPLATE_SNAPSHOT='x 1 0000000000000000000000000000000000000000000000000000000000000000' copy_mode_check > /dev/null
  cat > "$ROOT/catalog.jsonl" << 'JSON'
{"relation": "pg_catalog.pg_class", "toast_of": null, "listed": true, "present": true, "kind": "table", "am": "heap", "relpages": 14, "relallvisible": 1, "reltuples": 400, "n_live_tup": 400, "n_dead_tup": 3, "vacuum_count": 0, "autovacuum_count": 0, "last_vacuum": null, "last_autovacuum": null}
{"relation": "public.issues", "toast_of": null, "listed": true, "present": true, "kind": "table", "am": "heap", "relpages": 10, "relallvisible": 10, "reltuples": 3, "n_live_tup": 3, "n_dead_tup": 0, "vacuum_count": 1, "autovacuum_count": 0, "last_vacuum": "2026-12-23T01:00:00+00:00", "last_autovacuum": null}
{"relation": "public.issues_pkey", "toast_of": null, "listed": false, "present": true, "kind": "index", "am": "btree", "relpages": 2, "relallvisible": 0, "reltuples": 3, "n_live_tup": null, "n_dead_tup": null, "vacuum_count": null, "autovacuum_count": null, "last_vacuum": null, "last_autovacuum": null}
{"relation": "toast:public.issues", "toast_of": "public.issues", "listed": false, "present": true, "kind": "toast table", "am": "heap", "relpages": 1, "relallvisible": 1, "reltuples": 0, "n_live_tup": 0, "n_dead_tup": 0, "vacuum_count": 0, "autovacuum_count": 0, "last_vacuum": null, "last_autovacuum": null}
JSON
  cat > "$ROOT/measures.txt" << 'TXT'
TABLE pg_catalog.pg_class pages=14 bytes=131072 all_visible=1 dead=3
TABLE public.issues pages=10 bytes=106496 all_visible=10 dead=0
INDEX public.issues_pkey on=public.issues pages=2 bytes=16384
TABLE toast:public.issues pages=1 bytes=24576 all_visible=1 dead=0
TXT
}

# fixture_copy NAME: a copy laid out as copy_produce lays one out, its meta.json written by copy_meta,
# archived as copy_produce archives it into $ROOT/NAME.tar.zst and uploaded as
# results/INFRA-7290/copies/test/NAME/copy.tar.zst; sets OBJECT, GENERATION and SHA.
fixture_copy() {
  local name=$1 stage=$COPY_ROOT/stage identity answer
  rm -rf "$COPY_ROOT" && mkdir -p "$stage/copy/files" "$stage/data/base/1" || return 1
  printf '{"issues": {"PRJA-1": {}}, "artifacts": {"a1": {}}}\n' > "$stage/copy/targets.json"
  printf '[{"key": "AAA-1", "links": 2}]\n' > "$stage/copy/filler.json"
  printf '{"message": {"id": "m-1"}}\n' > "$stage/copy/message.json"
  printf '{"id": "h-1"}\n' > "$stage/copy/handoff.json"
  printf '[{"name": "issues with links", "copy": 5, "floor": 5, "fails": false}, {"name": "PRJA-1 links", "copy": 2, "floor": 2, "fails": false}]\n' > "$stage/copy/copy-gate.json"
  : > "$stage/copy/files/manifest.jsonl"
  printf 'Database cluster state:               shut down\nLatest checkpoint location:           0/1A2B3C4\n' > "$stage/copy/pg_controldata.txt"
  copy_readings dispatch_seed source "$stage/copy/physical-source" > /dev/null || return 1
  identity=$(copy_identity) || return 1
  PHASE_DIR=$ROOT/out/03-writes copy_meta "$identity" "$stage/copy/meta.json" || return 1
  echo 18 > "$stage/data/PG_VERSION"
  echo "$name" > "$stage/data/base/1/1259"
  echo 'port = 9999 # the copy'"'"'s' > "$stage/data/postgresql.conf"
  tar -C "$stage" -cf - copy data | zstd -q -c > "$ROOT/$name.tar.zst" || return 1
  OBJECT=results/INFRA-7290/copies/test/$name/copy.tar.zst
  answer=$(put_object "$ROOT/$name.tar.zst" "$OBJECT") || return 1
  GENERATION=$(jq -r .generation <<< "$answer") SHA=$(sha256sum "$ROOT/$name.tar.zst" | cut -d' ' -f1)
  rm -rf "$COPY_ROOT"
}

# stored_file OBJECT GENERATION: where fake-gcs.py keeps that object's bytes.
stored_file() { echo "$WORK/gcs/objects/${1//\//_}.$2"; }

case_mode_check() {
  local out st
  job_env mode_check && fixture_job
  out=$( (SNAPSHOT_TEMPLATE=1 TEMPLATE_SNAPSHOT="o 1 $(printf x | sha256sum | cut -d' ' -f1)" copy_mode_check) 2>&1)
  [ $? = 1 ] && want "$out" "a run stores a copy or restores one, not both" || return 1
  out=$( (SNAPSHOT_TEMPLATE=1 SCRIPTS_COMMIT='' copy_mode_check) 2>&1)
  [ $? = 1 ] && want "$out" "SNAPSHOT_TEMPLATE needs SCRIPTS_COMMIT" || return 1
  printf 'public.issues\nissues without schema\n' > "$IN/counted-relations.txt"
  out=$( (SNAPSHOT_TEMPLATE=1 copy_mode_check) 2>&1)
  [ $? = 1 ] && want "$out" "counted-relations.txt: 'issues without schema' is no schema-qualified relation name" || return 1
  rm -f "$IN/counted-relations.txt"
  out=$( (SNAPSHOT_TEMPLATE=1 copy_mode_check) 2>&1)
  [ $? = 1 ] && want "$out" "no staged counted-relations.txt" || return 1
  printf '# c\n\npublic.issues\npg_catalog.pg_class\n' > "$IN/counted-relations.txt"
  out=$(SNAPSHOT_TEMPLATE=1 copy_mode_check 2>&1) || { echo "$out"; return 1; }
  want "$out" "COPY-EXTENSIONS pg_visibility and pgstattuple in $ROOT/share/extension" || return 1
  SNAPSHOT_TEMPLATE=1 copy_mode_check > /dev/null || return 1
  [ "$COUNTED_NAMES" = '["public.issues","pg_catalog.pg_class"]' ] && [ "$COUNTED_SQL" = "array['public.issues','pg_catalog.pg_class']::text[]" ] ||
    { echo "COUNTED_NAMES=$COUNTED_NAMES COUNTED_SQL=$COUNTED_SQL"; return 1; }
  rm -f "$ROOT/share/extension/pgstattuple.control"
  out=$( (SNAPSHOT_TEMPLATE=1 copy_mode_check) 2>&1)
  [ $? = 1 ] && want "$out" "FAILED the image's Postgres holds no pgstattuple" || { echo "$out"; echo "a producing run went on without pgstattuple"; return 1; }
  out=$( (TEMPLATE_SNAPSHOT="o 1 $(printf x | sha256sum | cut -d' ' -f1)" copy_mode_check) 2>&1) || { echo "$out"; return 1; }
  want "$out" "COPY-EXTENSIONS the image's Postgres holds no pgstattuple: the physical readings leave its fields null"
}

case_lineage() {
  local old=0000000000000000000000000000000000000b1b
  job_env lineage && fixture_job && fixture_copy lineage || return 1
  [ "$(copy_lineage)" = "{\"seeded_base\":\"$BASE\",\"migrated_by\":[]}" ] || { copy_lineage; echo "a seeded copy's lineage"; return 1; }
  printf '{"base": {"commit": "%s"}, "lineage": {"seeded_base": "%s", "migrated_by": []}}\n' "$old" "$old" > "$ROOT/source-meta.json"
  [ "$(COPY_SOURCE_META=$ROOT/source-meta.json copy_lineage)" = "{\"seeded_base\":\"$old\",\"migrated_by\":[\"$BASE\"]}" ] ||
    { COPY_SOURCE_META=$ROOT/source-meta.json copy_lineage; echo "a copy carried from $old to $BASE"; return 1; }
  printf '{"base": {"commit": "%s"}, "lineage": {"seeded_base": "%s", "migrated_by": ["%s"]}}\n' "$BASE" "$old" "$BASE" > "$ROOT/source-meta.json"
  [ "$(COPY_SOURCE_META=$ROOT/source-meta.json copy_lineage)" = "{\"seeded_base\":\"$old\",\"migrated_by\":[\"$BASE\"]}" ] ||
    { COPY_SOURCE_META=$ROOT/source-meta.json copy_lineage; echo "a carried copy stored again at its own base"; return 1; }
  mkdir -p "$ROOT/x" && get_object "$OBJECT" "$GENERATION" "$ROOT/x.tar.zst" && zstd -q -dc "$ROOT/x.tar.zst" | tar -xf - -C "$ROOT/x" || return 1
  [ "$(jq -c .lineage "$ROOT/x/copy/meta.json")" = "{\"seeded_base\":\"$BASE\",\"migrated_by\":[]}" ] || { jq .lineage "$ROOT/x/copy/meta.json"; return 1; }
}

case_tools_replaces() {
  local out old=15f1e19d5698a2c012ebb1d3461ba1a8e654def3 why="the base's schema refused it: no embedded migration carries 20261222194310"
  job_env tools_replaces && fixture_job || return 1
  MEASURE=0000000000000000000000000000000000000b2b
  out=$( (SNAPSHOT_TEMPLATE=1 TOOLS_REPLACES=15f1e19d copy_mode_check) 2>&1)
  [ $? = 1 ] && want "$out" "TOOLS_REPLACES='15f1e19d': want '<the replaced tools commit> <why>'" || { echo "$out"; return 1; }
  out=$( (SNAPSHOT_TEMPLATE=1 TOOLS_REPLACES=$old copy_mode_check) 2>&1)
  [ $? = 1 ] || { echo "$out"; echo "a replaced tools commit went without its reason"; return 1; }
  out=$(SNAPSHOT_TEMPLATE=1 TOOLS_REPLACES="$old $why" copy_mode_check 2>&1) || { echo "$out"; return 1; }
  want "$out" "COPY-TOOLS $MEASURE replaces $old: $why" || return 1
  TOOLS_REPLACES="$old $why" COPY_NOTE="run22's shapes.json is gone" fixture_copy replaced || return 1
  mkdir -p "$ROOT/x" && get_object "$OBJECT" "$GENERATION" "$ROOT/x.tar.zst" && zstd -q -dc "$ROOT/x.tar.zst" | tar -xf - -C "$ROOT/x" || return 1
  [ "$(jq -c '.tools | [.commit, .replaces]' "$ROOT/x/copy/meta.json")" = "[\"$MEASURE\",{\"commit\":\"$old\",\"why\":\"$why\"}]" ] ||
    { jq .tools "$ROOT/x/copy/meta.json"; return 1; }
  [ "$(jq -r .note "$ROOT/x/copy/meta.json")" = "run22's shapes.json is gone" ] || { jq .note "$ROOT/x/copy/meta.json"; echo "the maker's note is not in meta.json"; return 1; }
  fixture_copy pinned && rm -rf "$ROOT/x" && mkdir -p "$ROOT/x" && get_object "$OBJECT" "$GENERATION" "$ROOT/x.tar.zst" &&
    zstd -q -dc "$ROOT/x.tar.zst" | tar -xf - -C "$ROOT/x" || return 1
  [ "$(jq -c '[.tools.replaces, .note]' "$ROOT/x/copy/meta.json")" = '[null,null]' ] || { jq '.tools, .note' "$ROOT/x/copy/meta.json"; echo "a copy on the pinned tools names a replaced commit or a note"; return 1; }
}

case_key_check_pass() {
  local out
  job_env key_check_pass && fixture_job && fixture_copy pass || return 1
  mkdir -p "$ROOT/x" && get_object "$OBJECT" "$GENERATION" "$ROOT/x.tar.zst" && zstd -q -dc "$ROOT/x.tar.zst" | tar -xf - -C "$ROOT/x" || return 1
  out=$( (copy_key_check "$ROOT/x/copy/meta.json") 2>&1) || { echo "$out"; return 1; }
  want "$out" "COPY-KEY base $BASE binary $(jq -r .dispatch_binary_sha256 "$BIN/dispatch-base.json")" && want "$out" "RNG_SEED 20261203: the copy's"
}

case_key_check_binary() {
  local out
  job_env key_check_binary && fixture_job && fixture_copy binary || return 1
  mkdir -p "$ROOT/x" && get_object "$OBJECT" "$GENERATION" "$ROOT/x.tar.zst" && zstd -q -dc "$ROOT/x.tar.zst" | tar -xf - -C "$ROOT/x" || return 1
  printf '{"dispatch_binary_sha256":"%s","newest_migration":"20261201000000"}\n' "$(printf other | sha256sum | cut -d' ' -f1)" > "$BIN/dispatch-base.json"
  out=$( (copy_key_check "$ROOT/x/copy/meta.json") 2>&1)
  [ $? = 1 ] || { echo "$out"; echo "copy_key_check passed a copy of another base binary"; return 1; }
  want "$out" "COPY-KEY-DIFFERS base binary sha256: copy $(printf base | sha256sum | cut -d' ' -f1), this run $(printf other | sha256sum | cut -d' ' -f1)" &&
    want "$out" "FAILED the copy's key is not this run's" && want_not "$out" "COPY-KEY base"
}

case_key_check_input() {
  local out
  job_env key_check_input && fixture_job && fixture_copy input || return 1
  mkdir -p "$ROOT/x" && get_object "$OBJECT" "$GENERATION" "$ROOT/x.tar.zst" && zstd -q -dc "$ROOT/x.tar.zst" | tar -xf - -C "$ROOT/x" || return 1
  printf '{"shapes": 4}\n' > "$IN/shapes.json"
  out=$( (copy_key_check "$ROOT/x/copy/meta.json") 2>&1)
  [ $? = 1 ] || { echo "$out"; echo "copy_key_check passed a copy of other shapes"; return 1; }
  want "$out" "COPY-KEY-DIFFERS shapes.json sha256: copy" && want "$out" "FAILED the copy's key is not this run's"
}

case_postgres_same() {
  local out
  job_env postgres_same && fixture_job && fixture_copy same || return 1
  mkdir -p "$ROOT/x" && get_object "$OBJECT" "$GENERATION" "$ROOT/x.tar.zst" && zstd -q -dc "$ROOT/x.tar.zst" | tar -xf - -C "$ROOT/x" || return 1
  out=$( (copy_postgres_check "$ROOT/x/copy/meta.json") 2>&1) || { echo "$out"; return 1; }
  want "$out" "COPY-POSTGRES the producing run's version, packages, extensions and 3 settings: PostgreSQL 18.7 (test)"
}

case_postgres_setting_differs() {
  local out
  job_env postgres_setting_differs && fixture_job && fixture_copy setting || return 1
  mkdir -p "$ROOT/x" && get_object "$OBJECT" "$GENERATION" "$ROOT/x.tar.zst" && zstd -q -dc "$ROOT/x.tar.zst" | tar -xf - -C "$ROOT/x" || return 1
  IDENTITY_SERVER=${IDENTITY_SERVER/'"131072"'/'"262144"'}
  IDENTITY_EXT=${IDENTITY_EXT//0.8.1/0.8.2}
  out=$( (copy_postgres_check "$ROOT/x/copy/meta.json") 2>&1)
  [ $? = 1 ] || { echo "$out"; echo "copy_postgres_check passed another shared_buffers and pgvector"; return 1; }
  want "$out" "COPY-POSTGRES-DIFFERS copy: settings.shared_buffers=131072" && want "$out" "COPY-POSTGRES-DIFFERS this run: settings.shared_buffers=262144" &&
    want "$out" "COPY-POSTGRES-DIFFERS this run: extensions.dispatch_seed.vector.available=0.8.2" &&
    want "$out" "FAILED the restored copy runs on another Postgres version, extension or setting"
}

case_upload_stream() {
  local out size=$((2 << 30))
  job_env upload_stream
  truncate -s "$size" "$ROOT/big"
  # 1 GiB of address space for curl and everything else of this shell: a body read into memory
  # (curl --data-binary @file) cannot fit, one sent from the file as it is read (-T) does.
  out=$( (ulimit -v 1048576 && put_object "$ROOT/big" results/test/big) 2>&1) || { echo "$out"; echo "put_object failed under a 1 GiB address space"; return 1; }
  [ "$(jq -r .size <<< "$out")" = "$size" ] || { echo "$out"; return 1; }
  out=$( (ulimit -v 1048576 && upload "$ROOT/big" big-phase.tar.gz) 2>&1) || { echo "$out"; echo "upload failed under a 1 GiB address space"; return 1; }
  want "$out" "UPLOADED gs://theorem-build-io/out/infra/infra-7290/test/pod/big-phase.tar.gz bytes=$size" || return 1
  [ "$(object_meta out/infra/infra-7290/test/pod/big-phase.tar.gz '' | jq -r .size)" = "$size" ] || { echo "fake-gcs.py did not receive $size bytes"; return 1; }
}

# restore_stubs: start_file_store, file_store_import and write_credentials recorded, not run.
restore_stubs() {
  start_file_store() { echo "start_file_store" >> "$ROOT/calls"; }
  file_store_import() { echo "file_store_import $1" >> "$ROOT/calls"; }
  write_credentials() { echo "write_credentials" >> "$ROOT/calls"; }
}

case_restore_ok() {
  local out
  job_env restore_ok && fixture_job && fixture_copy ok && restore_stubs || return 1
  TEMPLATE_SNAPSHOT="$OBJECT $GENERATION $SHA"
  out=$( (copy_restore_template && echo "FILLER=$FILLER") 2>&1) || { echo "$out"; return 1; }
  want "$out" "COPY-OBJECT gs://theorem-build-io/$OBJECT generation=$GENERATION sha256=$SHA" && want "$out" "COPY-KEY base $BASE" &&
    want "$out" "COPY-POSTGRES the producing run's version" && want "$out" "PHYSICAL-READING stage=restored database=dispatch_seed" &&
    want "$out" "PHYSICAL-COMPARE same=4 differ=0 listed_differ=0 (fields: pages bytes all_visible dead;" && want "$out" "COPY-RESTORED gs://theorem-build-io/$OBJECT#$GENERATION sha256=$SHA at schema 20261201000000: seeded at base $BASE, migrated by 0 later bases" &&
    want "$out" "AUTOVACUUM off for the physical reading, no worker running" && want "$out" "AUTOVACUUM on again" &&
    want "$out" "COPY-LINEAGE seeded at base $BASE; migrated since by no base" && want "$out" "FILLER=$ROOT/out/02-template/filler.json" || return 1
  grep -q '^stack stop postgres$' "$ROOT/calls" && grep -q '^stack start$' "$ROOT/calls" || { cat "$ROOT/calls"; echo "no stop and start of Postgres around the swap"; return 1; }
  [ "$(cat "$LOADTEST_ROOT/pg/data/base/1/1259")" = ok ] && [ ! -e "$LOADTEST_ROOT/pg/data/RUN_CLUSTER" ] || { echo "the data directory is not the copy's"; return 1; }
  grep -q "the run's own" "$LOADTEST_ROOT/pg/data/postgresql.conf" && grep -q "the run's own pg_hba.conf" "$LOADTEST_ROOT/pg/data/pg_hba.conf" ||
    { echo "the restored cluster did not keep this run's configuration files"; return 1; }
  [ "$(jq -c 'select(.relation == "public.issue_backlink_counts")' "$ROOT/out/02-template/physical-restored.jsonl")" = '{"relation":"public.issue_backlink_counts","listed":true,"present":false}' ] ||
    { echo "the listed relation the copy lacks is not marked absent"; return 1; }
  [ "$(jq -c '[.object, .generation, .sha256, .lineage]' "$ROOT/out/02-template/copy-restored.json")" = "[\"gs://theorem-build-io/$OBJECT\",\"$GENERATION\",\"$SHA\",{\"seeded_base\":\"$BASE\",\"migrated_by\":[]}]" ] ||
    { cat "$ROOT/out/02-template/copy-restored.json"; echo "the template phase's evidence does not name the copy's sha256 and lineage"; return 1; }
  # The template phase's FILLER and COPY_ROOT carry into the writes phase, as run.sh's one shell does.
  FILLER=$ROOT/out/02-template/filler.json
  zstd -q -dc "$ROOT/ok.tar.zst" | (mkdir -p "$COPY_ROOT/restore" && tar -xf - -C "$COPY_ROOT/restore" copy) || return 1
  PHASE_DIR=$ROOT/out/03-writes
  stack_answer() { [ "$1 $2" != "loadgen issue-reads-copy-gate" ] || cp "$COPY_ROOT/restore/copy/copy-gate.json" "$PHASE_DIR/copy-gate.json"; }
  out=$( (copy_restore_writes) 2>&1) || { echo "$out"; return 1; }
  want "$out" "V1SAME-SUBIDS PRJA-1: message m-1, implement handoff h-1" && want "$out" "KEPT-SETTLED server=base-template-copy" &&
    want "$out" "ONE-SOURCE-SETTLED build=base-template at=restored db=dispatch_seed: dispatch_seed holds none, so nothing to wait for" &&
    want "$out" "VERDICT copy-gate PASS" && want "$out" "LARGEST-WALK a1 versions=3" &&
    want "$out" "COPY-GATE-SOURCE equal: each of the 2 counts reads as the producing run read it" || return 1
  cmp -s "$TARGETS" "$ROOT/out/03-writes/targets.json" && grep -q PRJA-1 "$TARGETS" || { echo "targets.json not restored"; return 1; }
}

# restore_refused OUT: the restore stopped before anything was unpacked into place: exit 1, the
# stack's Postgres never stopped, the run's own cluster where it was.
restore_refused() {
  [ "$2" = 1 ] || { echo "$1"; echo "the restore exited $2, not 1"; return 1; }
  ! grep -q '^stack stop postgres' "$ROOT/calls" || { echo "$1"; echo "the restore stopped Postgres"; return 1; }
  [ -e "$LOADTEST_ROOT/pg/data/RUN_CLUSTER" ] || { echo "the run's cluster was replaced"; return 1; }
}

case_restore_damaged_byte() {
  local out st file
  job_env restore_damaged_byte && fixture_job && fixture_copy damaged && restore_stubs || return 1
  file=$(stored_file "$OBJECT" "$GENERATION")
  printf '\377' | dd of="$file" bs=1 seek=$(($(stat -c %s "$file") / 2)) conv=notrunc status=none
  TEMPLATE_SNAPSHOT="$OBJECT $GENERATION $SHA"
  out=$( (copy_restore_template) 2>&1)
  st=$?
  restore_refused "$out" "$st" && want "$out" "FAILED the copy's object gs://theorem-build-io/$OBJECT#$GENERATION: sha256" &&
    want "$out" "want $SHA; nothing is restored"
}

case_restore_other_bytes() {
  local out st object generation good
  job_env restore_other_bytes && fixture_job && fixture_copy other && restore_stubs || return 1
  object=$OBJECT generation=$GENERATION good=$SHA
  # Another well-formed copy's bytes under this object and generation: no unpack can tell them apart.
  fixture_copy impostor && cp -f "$ROOT/impostor.tar.zst" "$(stored_file "$object" "$generation")" || return 1
  TEMPLATE_SNAPSHOT="$object $generation $good"
  out=$( (copy_restore_template) 2>&1)
  st=$?
  restore_refused "$out" "$st" && want "$out" "want $good; nothing is restored"
}

case_restore_wrong_generation() {
  local out st
  job_env restore_wrong_generation && fixture_job && fixture_copy generation && restore_stubs || return 1
  TEMPLATE_SNAPSHOT="$OBJECT $((GENERATION + 1)) $SHA"
  out=$( (copy_restore_template) 2>&1)
  st=$?
  restore_refused "$out" "$st" && want "$out" "FAILED read the copy's object gs://theorem-build-io/$OBJECT#$((GENERATION + 1))"
}

# gate_env NAME: a restoring run's writes phase after its template phase: the copy unpacked under
# COPY_ROOT/restore, PHASE_DIR the writes phase's.
gate_env() {
  job_env "$1" && fixture_job && fixture_copy "$1" || return 1
  FILLER=$ROOT/out/02-template/filler.json
  zstd -q -dc "$ROOT/$1.tar.zst" | (mkdir -p "$COPY_ROOT/restore" && tar -xf - -C "$COPY_ROOT/restore" copy) || return 1
  cp "$COPY_ROOT/restore/copy/filler.json" "$FILLER"
  PHASE_DIR=$ROOT/out/03-writes
}

case_copy_gate_differs() {
  local out
  gate_env copy_gate_differs || return 1
  stack_answer() {
    [ "$1 $2" = "loadgen issue-reads-copy-gate" ] || return 0
    printf '[{"name": "issues with links", "copy": 5, "floor": 5, "fails": false}, {"name": "PRJA-1 links", "copy": 3, "floor": 2, "fails": false}]\n' > "$PHASE_DIR/copy-gate.json"
  }
  out=$( (copy_restore_writes) 2>&1) || { echo "$out"; return 1; }
  want "$out" "COPY-GATE-SOURCE differs: PRJA-1 links: copy 2, restored 3;"
}

case_copy_gate_fails() {
  local out st
  gate_env copy_gate_fails || return 1
  stack_answer() {
    [ "$1 $2" = "loadgen issue-reads-copy-gate" ] || return 0
    echo "short PRJA-1 links: copy 1, floor 2"
    printf '[{"name": "PRJA-1 links", "copy": 1, "floor": 2, "fails": true}]\n' > "$PHASE_DIR/copy-gate.json"
    return 1
  }
  out=$( (copy_restore_writes) 2>&1)
  st=$?
  [ "$st" = 1 ] || { echo "$out"; echo "the restore's writes phase exited $st after a short copy-gate count"; return 1; }
  want "$out" "VERDICT copy-gate FAIL loadgen issue-reads-copy-gate exit=1" && want "$out" "FAILED the copy of R7 holds less than its read" &&
    want_not "$out" "LARGEST-WALK" && want_not "$out" "COPY-GATE-SOURCE"
}

case_copy_gate_unsettled() {
  local out st
  gate_env copy_gate_unsettled || return 1
  echo 'kept=present asks=2 rows=1 missing=1 marks=0 pending=0 definitions=1 storages=1 epoch=1 newest_count_age_s=9 settled=f' > "$ROOT/kept-answer"
  out=$( (copy_restore_writes) 2>&1)
  st=$?
  [ "$st" = 1 ] && want "$out" "KEPT-SETTLE-TIMEOUT server=base-template-copy" && want "$out" "FAILED the copy's ask kept count does not read settled" &&
    want_not "$out" "COPY-GATE" || { echo "$out"; return 1; }
}

case_readings_absent() {
  local out
  job_env readings_absent && fixture_job || return 1
  out=$( (copy_readings dispatch_seed restored "$ROOT/r") 2>&1) || { echo "$out"; return 1; }
  want "$out" "PHYSICAL-READING stage=restored database=dispatch_seed files=$ROOT/r.txt,$ROOT/r.jsonl relations=4 measured=4 listed=2 listed_absent=1 pg_visibility=available pgstattuple=available measures=yes" || return 1
  cmp -s "$ROOT/r.txt" "$ROOT/measures.txt" || { echo "the measures file is not compare_physical.py read's output"; return 1; }
  [ "$(jq -c 'select(.present | not)' "$ROOT/r.jsonl")" = '{"relation":"public.issue_backlink_counts","listed":true,"present":false}' ] &&
    [ "$(jq -c 'select(.relation == "public.issues") | [.pages, .bytes, .all_visible, .dead, .n_dead_tup]' "$ROOT/r.jsonl")" = '[10,106496,10,0,0]' ] &&
    [ "$(jq -c 'select(.relation == "toast:public.issues") | [.toast_of, .pages, .all_visible]' "$ROOT/r.jsonl")" = '["public.issues",1,1]' ] &&
    [ "$(jq -c 'select(.relation == "public.issues_pkey") | [.pages, .all_visible, .dead]' "$ROOT/r.jsonl")" = '[2,null,null]' ] ||
    { cat "$ROOT/r.jsonl"; return 1; }
  grep -q "^q postgres create database copy_readings template dispatch_seed strategy file_copy$" "$ROOT/calls" &&
    grep -q '^physical_measures copy_readings$' "$ROOT/calls" && grep -q '^q postgres drop database copy_readings$' "$ROOT/calls" &&
    ! grep -q '^q dispatch_seed create' "$ROOT/calls" ||
    { cat "$ROOT/calls"; echo "the extensions and the measures were not confined to a throwaway clone"; return 1; }
  q_answer() { case $2 in 'create extension pg_visibility'*) return 1 ;; esac; }
  out=$( (copy_readings dispatch_seed restored "$ROOT/u") 2>&1) || { echo "$out"; return 1; }
  want "$out" "measured=0 listed=2 listed_absent=1 pg_visibility=unavailable pgstattuple=available measures=no" || return 1
  [ "$(jq -c 'select(.relation == "public.issues") | [.pages, .all_visible, .dead, .n_dead_tup]' "$ROOT/u.jsonl")" = '[null,null,null,0]' ] ||
    { cat "$ROOT/u.jsonl"; return 1; }
  out=$( (SNAPSHOT_TEMPLATE=1 copy_readings dispatch_seed source "$ROOT/s") 2>&1)
  [ $? = 1 ] && want "$out" "FAILED the source reading: pg_visibility unavailable, pgstattuple available" ||
    { echo "$out"; echo "a producing run stored a reading without the visibility map"; return 1; }
}

# moto_server NAME: a moto 5.2.6 server as start_file_store starts one (its pinned uvx), with the
# bucket loadtest-files; prints its URL. It runs in a session of its own whose id $ROOT/moto.pids
# keeps, and the case's EXIT trap stops that session.
moto_server() {
  local log=$ROOT/moto-$1.log port=''
  setsid bash -c 'echo "$$" >> "$0"; exec uvx --exclude-newer 2026-12-03T00:00:00Z --from "moto[server]==5.2.6" moto_server -H 127.0.0.1 -p 0' \
    "$ROOT/moto.pids" > "$log" 2>&1 < /dev/null &
  for _ in $(seq 1 600); do
    port=$(grep -o 'Running on http://127\.0\.0\.1:[0-9]*' "$log" | head -n1 | sed 's/.*://')
    [ -n "$port" ] && break
    sleep 0.2
  done
  [ -n "$port" ] && curl -fsS -X PUT -o /dev/null "http://127.0.0.1:$port/loadtest-files" || { cat "$log" >&2; return 1; }
  echo "http://127.0.0.1:$port"
}

# s3 URL ACTION: the test's own S3 calls, through boto3 of the file store's environment: put writes
# three objects as Dispatch's Put writes them (a SHA-256 key, a content type, the SHA-256 checksum),
# one of them with user metadata; read prints each object's key, content type, checksum, metadata and
# body sha256, one JSON line each.
s3() {
  local -a store_env
  mapfile -t store_env < <(file_store_env)
  env "${store_env[@]}" "${FILE_STORE_PY[@]}" "$1" "$2" << 'S3'
import base64, hashlib, json, sys
import boto3
from botocore.config import Config
url, action = sys.argv[1:3]
s3 = boto3.client("s3", endpoint_url=url,
                  config=Config(s3={"addressing_style": "path"}, request_checksum_calculation="when_required", response_checksum_validation="when_required"))
if action == "put":
    for body, kind, meta in ((b"# A spec\n", "text/markdown", {}), (bytes(range(256)) * 4096, "image/png", {"origin": "seed"}), (b"\x00" * 10, "application/octet-stream", {})):
        digest = hashlib.sha256(body).digest()
        s3.put_object(Bucket="loadtest-files", Key="files/" + digest.hex(), Body=body, ContentType=kind, Metadata=meta,
                      ChecksumAlgorithm="SHA256", ChecksumSHA256=base64.b64encode(digest).decode())
else:
    for item in s3.list_objects_v2(Bucket="loadtest-files").get("Contents", []):
        got = s3.get_object(Bucket="loadtest-files", Key=item["Key"], ChecksumMode="ENABLED")
        print(json.dumps({"key": item["Key"], "type": got.get("ContentType"), "checksum": got.get("ChecksumSHA256"),
                          "metadata": got.get("Metadata"), "sha256": hashlib.sha256(got["Body"].read()).hexdigest()}, sort_keys=True))
S3
}

case_filestore_roundtrip() {
  local a b out before after
  job_env filestore_roundtrip || return 1
  trap '[ ! -f "$ROOT/moto.pids" ] || while read -r p; do kill -- "-$p" 2> /dev/null; done < "$ROOT/moto.pids"' EXIT
  a=$(moto_server a) && b=$(moto_server b) || return 1
  s3 "$a" put || return 1
  before=$(s3 "$a" read) || return 1
  [ "$(wc -l <<< "$before")" = 3 ] && [ "$(jq -s 'map(select(.checksum != null)) | length' <<< "$before")" = 3 ] ||
    { echo "$before"; echo "moto did not keep three objects with their checksums"; return 1; }
  FILE_STORE_URL=$a
  out=$( (file_store_export "$ROOT/files") 2>&1) || { echo "$out"; return 1; }
  want "$out" "FILE-STORE-EXPORT objects=3 bytes=1048595 with_checksum=3 content_types=3" || return 1
  FILE_STORE_URL=$b
  out=$( (file_store_import "$ROOT/files") 2>&1) || { echo "$out"; return 1; }
  want "$out" "FILE-STORE-IMPORT objects=3 bytes=1048595 with_checksum=3 content_types=3" || return 1
  after=$(s3 "$b" read) || return 1
  [ "$before" = "$after" ] || { diff <(echo "$before") <(echo "$after"); echo "the file store's objects differ after the round trip"; return 1; }
}

case_filestore_damaged() {
  local a b out st
  job_env filestore_damaged || return 1
  trap '[ ! -f "$ROOT/moto.pids" ] || while read -r p; do kill -- "-$p" 2> /dev/null; done < "$ROOT/moto.pids"' EXIT
  a=$(moto_server a) && b=$(moto_server b) || return 1
  s3 "$a" put && FILE_STORE_URL=$a && (file_store_export "$ROOT/files") > /dev/null 2>&1 || return 1
  printf 'X' | dd of="$ROOT/files/objects/0" bs=1 seek=0 conv=notrunc status=none
  FILE_STORE_URL=$b
  out=$( (file_store_import "$ROOT/files") 2>&1)
  st=$?
  [ "$st" = 1 ] && want "$out" "file store import: objects/0" && want "$out" "the manifest's" &&
    want "$out" "FAILED load the copy's file store objects" || { echo "$out"; return 1; }
}

# The template's first migration (run.sh, from the drop of dispatch to the schema check): an empty
# database dispatch, migrated by the base binary's own migrate command with the stack's environment,
# the database's URL and $DISPATCH_ENV_BASE's lines, and no stack.sh reset, whose clone of an empty
# template refuses the commit-time trigger; then the role's statement_timeout default in that
# database reset before anything else runs there (the seed's bulk statements outlast its 30 s). The
# base binary is a stub that records its words and environment; the base's binary then serves the
# stack, as after a reset.
case_template_migrate() {
  local out s e calls
  job_env template-migrate
  eval "$(functions_of "$JOB/lib.sh" migrate_on use_binary server_line)"
  DISPATCH_ENV_BASE=$ROOT/dispatch-base.env PHASE_DIR=$ROOT/out/02-template
  printf 'AWS_REGION=us-east-1\nDISPATCH_TEST_HOOKS=1\n' > "$DISPATCH_ENV_BASE"
  printf '#!/bin/sh\n{ echo "args $*"; env | sort; } > "%s"\n' "$ROOT/migrate.out" > "$BIN/dispatch-base" && chmod +x "$BIN/dispatch-base"
  echo '{"dispatch_commit": "c565fefa", "dispatch_binary_sha256": "b", "newest_migration": "20261201000000"}' > "$BIN/dispatch-base.json"
  s=$(grep -n -F "q postgres 'drop database if exists dispatch' > /dev/null" "$JOB/run.sh" | head -n 1 | cut -d: -f1)
  e=$(grep -n -F "= \"\$BASE_NEWEST\" ] || fail" "$JOB/run.sh" | head -n 1 | cut -d: -f1)
  [ -n "$s" ] && [ -n "$e" ] || { echo "run.sh holds no template migration lines"; return 1; }
  out=$(eval "$(sed -n "${s},${e}p" "$JOB/run.sh")" 2>&1) || { echo "$out"; return 1; }
  calls=$(grep '^q dispatch ' "$ROOT/calls")
  want "$(cat "$ROOT/calls")" "q postgres create database dispatch" && want_not "$(cat "$ROOT/calls")" "stack reset" &&
    want "$(cat "$ROOT/migrate.out" 2> /dev/null)" "args migrate" &&
    want "$(cat "$ROOT/migrate.out")" "DATABASE_URL=postgres://postgres@127.0.0.1:5432/dispatch?sslmode=disable" &&
    want "$(cat "$ROOT/migrate.out")" "DISPATCH_TEST_HOOKS=1" && want "$(cat "$ROOT/migrate.out")" "HOME=$ROOT/lt/home" &&
    cmp -s "$BIN/dispatch-base" "$BIN/envoy-dispatch" && want "$out" "IR-MIGRATED base database=dispatch" &&
    [ "$(head -n 1 <<< "$calls")" = "q dispatch alter role current_user in database dispatch reset statement_timeout" ] ||
    { echo "$out"; cat "$ROOT/calls"; return 1; }
}

CASES=(mode_check lineage tools_replaces key_check_pass key_check_binary key_check_input postgres_same postgres_setting_differs upload_stream
  restore_ok restore_damaged_byte restore_other_bytes restore_wrong_generation copy_gate_differs copy_gate_fails
  copy_gate_unsettled readings_absent filestore_roundtrip filestore_damaged template_migrate)
[ "$#" = 0 ] || CASES=("$@")
failed=0
for c in "${CASES[@]}"; do
  if ("case_$c") > "$WORK/$c.log" 2>&1; then
    echo "PASS $c"
  else
    echo "FAIL $c"
    tail -n 25 "$WORK/$c.log" | sed 's/^/  | /'
    failed=1
  fi
done
exit "$failed"
