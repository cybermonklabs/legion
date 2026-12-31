#!/usr/bin/env bash
set -euo pipefail
umask 077

usage() {
  cat >&2 <<'EOF'
usage:
  card-questions.sh read --questions <tsv> --meaning-query <words> --meaning-project <key> --meaning-hit <href>
      [--reads 3] [--out <dir>]
  card-questions.sh load --corpus <dir> [--binary <envoy-dispatch>]
  card-questions.sh ask --questions <tsv> --frozen-hits <corpus>/frozen-search.jsonl [--tries <n>]
      [--binary <envoy-dispatch> | --server <url> --server-log <file>] [--person <login>] [--build <commit>]
      [--window-ms <ms>] [--bar <ms>] [--answer-share <ms>] [--delay-first-text <ms>] [--need-thinking] [--out <dir>]
  card-questions.sh grade-file [--out <dir>] <runs.jsonl>...
  card-questions.sh score [--key <grading-key.tsv>] <runs.jsonl>... <grades.tsv>
EOF
  exit 2
}

(($# > 0)) || usage
command="$1"
shift
for needed in curl python3; do
  command -v "$needed" >/dev/null || { printf 'UNKNOWN: %s is required\n' "$needed"; exit 2; }
done
measure="$(cd "$(dirname "$0")" && pwd)/card_questions.py"
readonly measure

workdir="$(mktemp -d)"
server_pid=""
facts_prepared=""
# shellcheck disable=SC2329 # cleanup runs through the EXIT trap below
cleanup() {
  local status=$?
  if ((status == 1)) && [[ -z "${bar_read:-}" ]]; then
    printf 'UNKNOWN: the harness failed before ask read the bar\n'
    status=2
  fi
  stop_server
  remove_facts || printf 'the schema by_hand stays in the database: drop it before the next load\n' >&2
  rm -rf "$workdir"
  exit "$status"
}
trap cleanup EXIT

stop_server() {
  if [[ -n "$server_pid" ]]; then
    kill "$server_pid" 2>/dev/null || true
    wait "$server_pid" 2>/dev/null || true
    server_pid=""
  fi
}

remove_facts() {
  [[ -n "$facts_prepared" ]] || return 0
  facts_prepared=""
  pg_url_run "$DATABASE_URL" psql -X -q -v ON_ERROR_STOP=1 -c 'drop schema by_hand cascade' >"${workdir}/facts.log" 2>&1 ||
    { cat "${workdir}/facts.log" >&2; return 1; }
}

unknown() {
  printf 'UNKNOWN: %s\n' "$1"
  exit 2
}

root="$(cd "$(dirname "$0")/../../.." && pwd)"
readonly root

check_binary() {
  local listed diagnostic fault probe_exit=0
  listed="$(env -i PATH="$PATH" "$binary" settings 2>"${workdir}/settings.err")" || probe_exit=$?
  diagnostic="$(<"${workdir}/settings.err")"
  if ((probe_exit == 2)) &&
    [[ "$diagnostic" == 'envoy-dispatch: unknown subcommand "settings"; the subcommands are '*', and envoy-dispatch with no argument serves' ]]; then
    return 0
  fi
  if ((probe_exit != 0)); then
    fault="its settings command failed with exit ${probe_exit}: ${diagnostic}"
  elif [[ "$listed" != *'"DISPATCH_TEST_EMBEDDER_OFF"'* ]]; then
    fault="its settings do not list DISPATCH_TEST_EMBEDDER_OFF"
  elif [[ "$command" == ask && "$listed" != *'"DISPATCH_TEST_GOING_FROZEN_SEARCH_FILE"'* &&
    "$listed" != *'"DISPATCH_TEST_GOING_FROZEN_SEARCH"'* ]]; then
    fault="its settings list neither DISPATCH_TEST_GOING_FROZEN_SEARCH_FILE nor DISPATCH_TEST_GOING_FROZEN_SEARCH"
  else
    return 0
  fi
  unknown "${binary} cannot serve ${command}: ${fault}; build one in packages/envoy with go build -tags testhooks -o <envoy-dispatch> ./cmd/dispatch"
}

prepare_binary() {
  if [[ -n "$binary" ]]; then
    check_binary
    return
  fi
  binary="${workdir}/envoy-dispatch"
  (cd "$(dirname "$0")/.." && go build -tags testhooks -o "$binary" ./cmd/dispatch) || unknown "envoy-dispatch did not build"
  [[ -n "$build" ]] || build="$(git -C "$root" describe --always --dirty --abbrev=40)"
}

start_server() {
  local log="$1"
  shift
  [[ -n "${DATABASE_URL:-}" ]] || unknown "DATABASE_URL must name the local database that holds the corpus"
  # shellcheck source-path=SCRIPTDIR source=../../../scripts/e2e/lib/port-file.sh
  . "${root}/scripts/e2e/lib/port-file.sh"
  mkdir -p "${workdir}/home"
  rm -f "${workdir}/port"
  local settings=("HOME=${workdir}/home" "DATABASE_URL=${DATABASE_URL}" DISPATCH_AGENT_TOKEN=card-questions-not-a-credential
    DISPATCH_IDENTITY=header:X-Dispatch-User DISPATCH_IDENTITY_HEADER_TRUSTED=1 DISPATCH_NATS_DISABLED=1
    DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_TEST_EMBEDDER_OFF=1
    DISPATCH_TEST_HOOKS=1 "$@")
  local passed=(--pass PATH) setting
  [[ -z "${TMPDIR:-}" ]] || settings+=("TMPDIR=${TMPDIR}")
  for setting in "${settings[@]}"; do
    passed+=(--pass "${setting%%=*}")
  done
  (
    # shellcheck disable=SC2163 # each of settings is a NAME=value setting, which export exports
    export "${settings[@]}"
    exec python3 "${root}/scripts/e2e/lib/held-port.py" exec --port-file "${workdir}/port" \
      --fd-env DISPATCH_LISTEN_FD "${passed[@]}" \
      --env 'DISPATCH_PORT={port}' --env 'DISPATCH_SERVER_URL=http://127.0.0.1:{port}' \
      -- "$binary"
  ) >"$log" 2>&1 &
  server_pid=$!
  local port="" waited=0
  read_port_file "${workdir}/port" "$server_pid" port || waited=$?
  if ((waited != 0)); then
    cat "$log" >&2
    unknown "the server held no port; its log is above"
  fi
  server="http://127.0.0.1:${port}"
  for _ in $(seq 1 600); do
    curl -fsS --max-time 2 "${server}/healthz" >/dev/null 2>&1 && return 0
    kill -0 "$server_pid" 2>/dev/null || { cat "$log" >&2; unknown "the server exited; its log is above"; }
    sleep 1
  done
  cat "$log" >&2
  unknown "the server did not answer /healthz within 10 minutes; its log is above"
}

binary=""
build=""
case "$command" in
  read | grade-file | score)
    python3 "$measure" "$command" "$@"
    ;;
  load)
    corpus=""
    while (($# > 0)); do
      case "$1" in
        --corpus) (($# > 1)) || usage; corpus="$2"; shift 2 ;;
        --binary) (($# > 1)) || usage; binary="$2"; shift 2 ;;
        *) usage ;;
      esac
    done
    [[ -n "$corpus" && -f "${corpus}/items.jsonl" ]] || usage
    command -v psql >/dev/null || unknown "psql is required"
    prepare_binary
    start_server "${corpus}/load-migrate.log"
    stop_server
    # shellcheck source-path=SCRIPTDIR source=lib/pg-url.sh
    . "$(dirname "$0")/lib/pg-url.sh"
    text_store="$(pg_url_run "$DATABASE_URL" psql -X -At -v ON_ERROR_STOP=1 -c \
      "select (to_regclass('public.document_block_text_store') is not null)::text" 2>"${workdir}/text-store.err")" ||
      { cat "${workdir}/text-store.err" >&2; unknown "the read of whether the database has the block text view failed"; }
    one_source="$(pg_url_run "$DATABASE_URL" psql -X -At -v ON_ERROR_STOP=1 -c \
      "select t.name from unnest(array['refs_one_source_owed', 'refs_one_source_seed_owed', 'refs_one_source_seed_cursor']) as t(name)
       where to_regclass('public.' || t.name) is not null" 2>"${workdir}/one-source.err")" ||
      { cat "${workdir}/one-source.err" >&2; unknown "the read of which one-source tables the database has failed"; }
    # shellcheck disable=SC2086 # one_source is a list of table names, one argument each
    python3 "$measure" load-plan --corpus "$corpus" --text-store "$text_store" \
      --one-source-tables $one_source >"${workdir}/load-plan.jsonl"
    accessor="$(pg_url_run "$DATABASE_URL" psql -X -At -v ON_ERROR_STOP=1 -c \
      "select (to_regprocedure('public.artifact_version_text(uuid, integer)') is not null)::text" 2>"${workdir}/accessor.err")" ||
      { cat "${workdir}/accessor.err" >&2; unknown "the read of whether the database has the version accessor failed"; }
    case "$accessor" in
      true)
        pg_url_run "$DATABASE_URL" psql -X -q -1 -v ON_ERROR_STOP=1 \
          -f "${root}/packages/envoy/internal/dispatch/store/storetest/facts/hand_written_rows.sql" >"${workdir}/facts.log" 2>&1 ||
          { cat "${workdir}/facts.log" >&2; unknown "the facts of the corpus's rows could not be prepared"; }
        facts_prepared=1
        if ! python3 -c 'import os, sys; os.execvpe(sys.argv[1], sys.argv[1:], {name: os.environ[name] for name in ("PATH", "DATABASE_URL")})' \
          "$binary" load-card-corpus "${workdir}/load-plan.jsonl" >"${corpus}/load.log" 2>&1; then
          tail -n 20 "${corpus}/load.log" >&2
          grep -q '^envoy-dispatch: unknown subcommand "load-card-corpus"; ' "${corpus}/load.log" &&
            unknown "the database has the version accessor, and the binary has no load-card-corpus to write through it"
          unknown "the corpus could not be loaded; the end of its log is above"
        fi
        remove_facts || unknown "what gave the corpus's rows their facts could not be removed"
        ;;
      false)
        python3 "$measure" plan-sql --plan "${workdir}/load-plan.jsonl" >"${workdir}/corpus.sql"
        pg_url_run "$DATABASE_URL" psql -X -q -v ON_ERROR_STOP=1 -f "${workdir}/corpus.sql" >"${corpus}/load.log" 2>&1 ||
          { tail -n 20 "${corpus}/load.log" >&2; unknown "the corpus could not be loaded; the end of its log is above"; }
        ;;
      *) unknown "the read of whether the database has the version accessor answered neither true nor false" ;;
    esac
    start_server "${corpus}/load-verify.log"
    python3 "$measure" verify --corpus "$corpus" --base "$server"
    stop_server
    pg_url_run "$DATABASE_URL" psql -X -q -At -v ON_ERROR_STOP=1 \
      -v view="${root}/packages/envoy/internal/dispatch/store/migrations/20261228084004_document_block_history.up.sql" \
      -f - >"${workdir}/blocks.json" 2>"${workdir}/blocks.err" <<'SQL' ||
begin;
select to_regclass('public.document_block_history') is null as no_view \gset
\if :no_view
  \i :view
\endif
select coalesce(json_agg(json_build_object('a', t.artifact_id, 'b', t.block_id, 't', t.text)), '[]')
from (select distinct on (artifact_id, block_id) artifact_id, block_id, text from document_block_history
      order by artifact_id, block_id, version desc) t;
rollback;
SQL
      { cat "${workdir}/blocks.err" >&2; unknown "the stored blocks could not be read"; }
    python3 "$measure" verify --corpus "$corpus" --blocks "${workdir}/blocks.json"
    ;;
  ask)
    passed=()
    server=""
    server_log=""
    out=""
    while (($# > 0)); do
      case "$1" in
        --binary) (($# > 1)) || usage; binary="$2"; shift 2 ;;
        --server) (($# > 1)) || usage; server="$2"; shift 2 ;;
        --server-log) (($# > 1)) || usage; server_log="$2"; shift 2 ;;
        --build) (($# > 1)) || usage; build="$2"; shift 2 ;;
        --out) (($# > 1)) || usage; out="$2"; shift 2 ;;
        --frozen-hits) (($# > 1)) || usage; frozen="$2"; passed+=("$1" "$frozen"); shift 2 ;;
        --questions) (($# > 1)) || usage; questions="$2"; passed+=("$1" "$questions"); shift 2 ;;
        *) passed+=("$1"); shift ;;
      esac
    done
    [[ -n "${frozen:-}" && -n "${questions:-}" ]] || usage
    python3 "$measure" check-seeds --questions "$questions" --frozen-hits "$frozen"
    out="${out:-$(mktemp -d "${TMPDIR:-/tmp}/card-questions.XXXXXX")}"
    mkdir -p "$out"
    if [[ -n "$server" ]]; then
      [[ -n "$server_log" ]] || { printf -- '--server needs --server-log, the file that server logs to\n' >&2; exit 2; }
    else
      prepare_binary
      models=()
      while IFS= read -r name; do
        case "$name" in
          DISPATCH_ANSWERER* | DISPATCH_CHAT_* | DISPATCH_COMMAND_BAR_MODEL_*) models+=("${name}=${!name}") ;;
        esac
      done < <(compgen -e)
      server_log="${out}/server.log"
      frozen_path="$(cd "$(dirname "$frozen")" && pwd)/$(basename "$frozen")"
      start_server "$server_log" "DISPATCH_TEST_GOING_FROZEN_SEARCH_FILE=${frozen_path}" "DISPATCH_TEST_GOING_FROZEN_SEARCH=${frozen_path}" "${models[@]}"
    fi
    bar_read=1
    python3 "$measure" ask --base "$server" --server-log "$server_log" --out "$out" ${build:+--build "$build"} "${passed[@]}"
    ;;
  *) usage ;;
esac
