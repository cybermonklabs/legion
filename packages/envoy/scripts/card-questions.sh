#!/usr/bin/env bash
# Measures the command bar's card on a fixed set of questions (packages/envoy/scripts/README.md,
# "Measuring the card on a fixed set of questions"). Five subcommands:
#
#   read        reads, once, a slice of production through Dispatch's API with the operator's own
#               `dispatch api` (CARD_QUESTIONS_API names another command): each question's search
#               answer, read --reads times with its took_ms; every item those hits and the answers'
#               holders name, as the card reads it; each project; and the meaning control, one query
#               production must find with meaning search and not by keywords alone. A degraded read
#               is read again; one that stays degraded, or a failed control, is UNKNOWN.
#   load        loads that slice into DATABASE_URL, a local database it migrates first, with
#               production's keys, ids, block ids and read times, in one transaction: through the
#               binary's `load-card-corpus`, which writes each document version through the
#               server's version accessor, where the migrated database has that accessor, and as SQL
#               with each version a whole row where it has none (an older build's); then reads it
#               back through a local server and holds what the card reads to production's reads.
#   ask         asks each question --tries times, one run after another, of a server whose card is
#               seeded with production's frozen search answers (DISPATCH_TEST_GOING_FROZEN_SEARCH),
#               and writes one JSON line per run to runs.jsonl: the question, the try, the build, the
#               outcome, the answer and its citations, the client's time to the first text that
#               stays and to the end, the seed's hits and the item that holds the answer, and what
#               the run's record and steps line logged. It prints first text p50 and p90, a failed
#               run counted as the window, and the failed runs, and splits the first text into the
#               held seed (the seeding search step) and the answer's part. Where p90 misses --bar,
#               it says the held seed puts it over when the answer's part has p90 within
#               --answer-share (3,000 ms), and that the answer's part is over its share otherwise.
#   grade-file  writes grading.tsv, each answer as the bar shows it (its text rendered, then the
#               items it links), shuffled under random ids with ten controls of the same shape
#               mixed in, and grading-key.tsv, which a grader never sees.
#   score       joins a grader's grades back to the runs and prints the useful rate, overall and
#               by kind.
#
# load and ask start envoy-dispatch (built from this checkout, or --binary) against DATABASE_URL
# with a throwaway HOME, a made-up agent token, a trusted identity header, NATS off and the test
# hooks on (this checkout's build has them; a --binary is also given DISPATCH_TEST_HOOKS=1, for a
# build from before the testhooks tag), as search-smoke.sh does, with no embedder
# (DISPATCH_TEST_EMBEDDER_OFF=1), so every search but the card's frozen seed is the local keyword
# search. Of the caller's environment ask passes only the chat-model settings (those that start
# DISPATCH_ANSWERER, DISPATCH_CHAT_ or DISPATCH_COMMAND_BAR_MODEL_), so one script serves builds
# with either form. --server and
# --server-log point ask at a server already running and the file that server logs to instead.
#
# Exit codes: 0 a measurement; 1 a bar missed (--bar), and nothing else; 2 UNKNOWN (no question
# read, a corpus that is not whole or does not read back, a question the frozen search cannot seed,
# a run line without its times, its held seed or its tokens, or, with --need-thinking, without its
# thinking tokens; for score, a control graded wrong or an answer left ungraded; and a harness that
# could not run: a server that did not build, start or answer, a missing tool or setting, or any
# other failure) or a usage error. Every file goes to --out, a `mktemp -d` directory when not given,
# never the repository.
set -euo pipefail
# The corpus and the runs hold production's text: every file the harness writes is its user's alone.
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
# shellcheck disable=SC2329 # cleanup runs through the EXIT trap below
cleanup() {
  local status=$?
  # Exit 1 is a missed bar, which only ask's last step reads: any other step that ended the
  # harness with 1, under set -e, could not measure.
  if ((status == 1)) && [[ -z "${bar_read:-}" ]]; then
    printf 'UNKNOWN: the harness failed before ask read the bar\n'
    status=2
  fi
  stop_server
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

# unknown <reason>: says the harness could not measure, and why, and exits 2, so a harness that
# could not run is never read as a bar missed (exit 1).
unknown() {
  printf 'UNKNOWN: %s\n' "$1"
  exit 2
}

root="$(cd "$(dirname "$0")/../../.." && pwd)"
readonly root

# build_binary: the envoy-dispatch to run, built from this checkout when --binary named none; sets
# binary, built to 1 and build to the checkout's commit when it built one.
build_binary() {
  if [[ -z "$binary" ]]; then
    binary="${workdir}/envoy-dispatch"
    built=1
    (cd "$(dirname "$0")/.." && go build -tags testhooks -o "$binary" ./cmd/dispatch) || unknown "envoy-dispatch did not build"
    [[ -n "$build" ]] || build="$(git -C "$root" describe --always --dirty --abbrev=40)"
  fi
}

# start_server <log> [<setting>...]: starts the binary against DATABASE_URL with the settings
# given beside the harness's own, and sets server to its address once /healthz answers. The
# server's environment is exactly those settings and PATH (held-port.py --pass), so no other
# setting of the caller's environment reaches it. The settings reach it through the environment a
# subshell exports, never through env's arguments: DATABASE_URL and a key can hold secrets, and a
# process's arguments are any user's to read.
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
    DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_TEST_EMBEDDER_OFF=1 "$@")
  # A --binary may be a build from before the testhooks tag, which mounts its hooks and takes the
  # DISPATCH_TEST_* settings only with DISPATCH_TEST_HOOKS=1; this checkout's build, with the tag,
  # takes them without it.
  [[ -n "$built" ]] || settings+=(DISPATCH_TEST_HOOKS=1)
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
built=""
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
    build_binary
    # The server migrates the database it is given as it starts, so one start makes the schema the
    # corpus is written into; the second reads the corpus back.
    start_server "${corpus}/load-migrate.log"
    stop_server
    python3 "$measure" load-plan --corpus "$corpus" >"${workdir}/load-plan.jsonl"
    # shellcheck source-path=SCRIPTDIR source=lib/pg-url.sh
    . "$(dirname "$0")/lib/pg-url.sh"
    # A database the binary migrated with the version accessor (artifact_version_text) gets each
    # version through the accessor's writer, in load-card-corpus. One an older build migrated has no
    # accessor, and stores every version whole.
    accessor="$(pg_url_run "$DATABASE_URL" psql -X -At -v ON_ERROR_STOP=1 -c \
      "select (to_regprocedure('public.artifact_version_text(uuid, integer)') is not null)::text" 2>"${workdir}/accessor.err")" ||
      { cat "${workdir}/accessor.err" >&2; unknown "the read of whether the database has the version accessor failed"; }
    case "$accessor" in
      true)
        # The load gets DATABASE_URL and PATH alone, as the server gets only its settings and
        # PATH, so no variable of the caller's, such as a PG* one, changes what it opens. python3
        # sets that environment: env -i would put the URL, which can hold a password, on a command
        # line that any local user can read.
        if ! python3 -c 'import os, sys; os.execvpe(sys.argv[1], sys.argv[1:], {name: os.environ[name] for name in ("PATH", "DATABASE_URL")})' \
          "$binary" load-card-corpus "${workdir}/load-plan.jsonl" >"${corpus}/load.log" 2>&1; then
          tail -n 20 "${corpus}/load.log" >&2
          grep -q '^envoy-dispatch: unknown subcommand "load-card-corpus"; ' "${corpus}/load.log" &&
            unknown "the database has the version accessor, and the binary has no load-card-corpus to write through it"
          unknown "the corpus could not be loaded; the end of its log is above"
        fi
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
    # The card reads a hit's passage from each block's stored text, which no route serves: it is
    # read from the database as the server, which has run meanwhile, left it.
    stop_server
    pg_url_run "$DATABASE_URL" psql -X -At -v ON_ERROR_STOP=1 -c "select coalesce(json_agg(json_build_object('a', t.artifact_id, 'b', t.block_id, 't', t.text)), '[]')
      from (select distinct on (artifact_id, block_id) artifact_id, block_id, text from document_block_texts
            order by artifact_id, block_id, version desc) t" >"${workdir}/blocks.json" 2>"${workdir}/blocks.err" ||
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
      build_binary
      models=()
      while IFS= read -r name; do
        case "$name" in
          DISPATCH_ANSWERER* | DISPATCH_CHAT_* | DISPATCH_COMMAND_BAR_MODEL_*) models+=("${name}=${!name}") ;;
        esac
      done < <(compgen -e)
      server_log="${out}/server.log"
      start_server "$server_log" "DISPATCH_TEST_GOING_FROZEN_SEARCH=$(cd "$(dirname "$frozen")" && pwd)/$(basename "$frozen")" "${models[@]}"
    fi
    bar_read=1
    python3 "$measure" ask --base "$server" --server-log "$server_log" --out "$out" ${build:+--build "$build"} "${passed[@]}"
    ;;
  *) usage ;;
esac
