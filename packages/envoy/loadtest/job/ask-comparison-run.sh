#!/usr/bin/env bash
set -euo pipefail

usage='usage: ask-comparison-run.sh 1 | 2 | 3 | 3 tenfold | 3 today | 4 | database today | database tenfold'
case ${1:-} in
  help | -h | --help)
    printf '%s\n\n' "$usage"
    cat <<'HELP'
Measures what comparing a new question with the answered ones costs between two builds of Dispatch,
with loadgen ask-comparison. ask-comparison-job.yaml runs it in a Kubernetes Job.

  database today, database tenfold
      makes that database and keeps it, and measures nothing; a run makes the one it needs if it is
      not kept yet
  1   20 questions each at the head, the merge base and the negative control, on today's number of
      answered questions
  2   200 questions each at the head and the merge base, at 180 a minute, on ten times that number,
      judged by what the comparisons cost the creates beside them
  3 tenfold
      1,000 questions a side at 180 a minute on ten times that number, judged by how much slower the
      create is at the head; where that lies within 4 ms of its bound, 1,000 more a side decide. It
      begins with 200 at the negative control, and stops if those are not slow. A comparison may be
      left out for its time alone
  3 today
      455 questions at the head at 18 a minute on today's number, judged by the time of the search,
      how many comparisons are not made and how many refusals come in time
  3   the two after each other; as two Jobs, each with an ASK_RUN of its own, they run side by side
  4   1,000 questions each at the head and the merge base, at 180 a minute on ten times that number,
      each tried before it is created at both, judged by the time of the head's search with its wait
      for a turn, by how many comparisons are not made and by the creates beside them. It fails where
      the merge base's search is not slow
  help, -h, --help
      prints this help

It reads these variables:

  ASK_LOAD_COMMIT    the commit whose driver, seed and script run
  ASK_HEAD_COMMIT    the build of Dispatch that compares
  ASK_BASE_COMMIT    the build that it is measured against; the seed's migrations must be this one's
  ASK_RUN            the run's name
  ASK_BUCKET         gs://<bucket>/<path> that the results and the databases go under
  ASK_EMBED_DELAYS   the gs:// file of the times for stub-embed
  ASK_VERDICTS       the gs:// file of the verdicts for stub-model
  ASK_REPO           the repository to clone (this one)
  ASK_WORK           the directory to work in (/scratch)

The machine must give it 20 CPUs: 16 for Dispatch and PostgreSQL, 4 for the driver and the stand-ins.

Each database is kept twice under $ASK_BUCKET/databases/<name>-<merge base>/: before.tar from before
a server started on it, and after.tar from after the merge base's first start, once the database was
quiet and owed its server nothing. Every part of a run starts from a fresh after.tar.
Before that first start, the script empties the queues of texts to index for references, since the
seed has indexed them: a server would index each one again, for hours on the larger database. It also
gives the questions of the largest project as many vectors as production's have
(ask-comparison-pieces.sql), since the seed gives each one alone, and lets the server build each
project's graphs, which the search walks. The copy is kept once all are built. Each
Dispatch runs with DISPATCH_VERSION_PASS=off, so none packs the seeded document versions beside a
measurement.

The negative control is the head with ask-comparison-negative-control.patch, which makes a create
wait for its comparison. The script stops before it builds or seeds anything when that patch is
missing or does not apply.

Each block is saved under $ASK_BUCKET/$ASK_RUN/<part>/ as soon as it ends, so a start with the same
name goes on after the last pair of blocks that is whole, or after the last block of the head where
the merge base is not measured. The same name with another commit is refused. A block that failed is
kept under failed/, and the report counts those. Beside each block, <block>.waits.gz holds what the
sessions of PostgreSQL waited for, read once a second.

Exit 0: every part passed. Exit 1: a measurement failed. Exit 3: a part is outside its bounds.
Exit 4: it could not measure, for example because the node stayed busy. The Job starts it again
after 4 or a lost node, and never after 1 or 3.
HELP
    exit 0
    ;;
esac
readonly embed_address=127.0.0.1:8443 model_address=127.0.0.1:8444 embed_deployment=example-embed
readonly embedder=azure:$embed_address/$embed_deployment
readonly block_most=500 first_start_seconds=10800 start_seconds=900
readonly patch_name=ask-comparison-negative-control.patch pieces_name=ask-comparison-pieces.sql

finished=false
stand_ins=()

stop_stand_ins() {
  local pid
  for pid in "${stand_ins[@]}"; do kill "$pid" 2>/dev/null || true; done
  for pid in "${stand_ins[@]}"; do wait "$pid" 2>/dev/null || true; done
  stand_ins=()
}

finish() {
  local status=$1
  shift
  finished=true
  [ $# = 0 ] || printf 'ask-comparison-run: %s\n' "$*" >&2
  stop_stand_ins
  if [ -n "${lt:-}" ] && [ -f "$work/root/stack.json" ]; then
    "$lt/stack.sh" stop >>"$out/stack.log" 2>&1 || say 'the stack did not stop, so the kept logs may lack their last lines'
    local dirs=(out) dir
    for dir in root/logs root/pg/log; do [ ! -d "$work/$dir" ] || dirs+=("$dir"); done
    if tar -C "$work" -czf "$work/logs.tgz" "${dirs[@]}" && gcloud storage cp --quiet "$work/logs.tgz" "$run_url/logs-$started.tgz" >/dev/null; then
      say "the logs are at $run_url/logs-$started.tgz"
    else
      say 'the logs could not be kept'
    fi
  fi
  exit "$status"
}
fail() { finish 4 "FAILED: $*"; }
say() { printf 'ask-comparison-run: %s\n' "$*" >&2; }

on_exit() {
  local status=$?
  trap - EXIT
  [ "$finished" = true ] || (finish 4 "FAILED: stopped with status $status") || exit 4
}
trap on_exit EXIT

step=${1:-} database=${2:-}
case "$#:$step:$database" in
  1:[1234]: | 2:3:today | 2:3:tenfold | 2:database:today | 2:database:tenfold) ;;
  *) fail "$usage" ;;
esac

need_commit() { [[ ${!1:-} =~ ^[0-9a-f]{40}$ ]] || fail "$1='${!1:-}' is not a 40-hex commit"; }
need_url() { [[ ${!1:-} =~ ^gs://[a-z0-9][a-z0-9._-]*[a-z0-9](/[A-Za-z0-9._-]+)+$ ]] || fail "$1='${!1:-}' is not a gs://<bucket>/<path>"; }
need_commit ASK_LOAD_COMMIT
need_commit ASK_BASE_COMMIT
need_url ASK_BUCKET
[[ ${ASK_RUN:-} =~ ^[A-Za-z0-9._-]+$ && $ASK_RUN != databases ]] || fail "ASK_RUN='${ASK_RUN:-}' may hold only letters, digits, '.', '_' and '-', and may not be databases"
if [ "$step" != database ]; then
  need_commit ASK_HEAD_COMMIT
  need_url ASK_EMBED_DELAYS
  need_url ASK_VERDICTS
fi

repo=${ASK_REPO:-https://github.com/cybermonklabs/legion.git}
work=${ASK_WORK:-/scratch}
out=$work/out
run_url=$ASK_BUCKET/$ASK_RUN
databases_url=$ASK_BUCKET/databases
started=$(date -u +%Y%m%dT%H%M%SZ)
export HOME=$work/home TMPDIR=$work/tmp GOCACHE=$work/go-build GOMODCACHE=$work/go-mod CLOUDSDK_CONFIG=$work/gcloud
src=$work/src
rm -rf -- "$src" "$work/control" "$out"
mkdir -p -- "$HOME" "$TMPDIR" "$GOCACHE" "$GOMODCACHE" "$CLOUDSDK_CONFIG" "$out"

copy() { gcloud storage cp --quiet "$1" "$2" >/dev/null || fail "could not copy $1 to $2"; }

list_kept() {
  gcloud storage ls "$1/**" >"$2" 2>"$work/ls.err" && return
  grep -q 'matched no objects' "$work/ls.err" || fail "could not list $1: $(<"$work/ls.err")"
  : >"$2"
}

git init -q "$src"
git -C "$src" remote add origin "$repo"
commits=("$ASK_LOAD_COMMIT" "$ASK_BASE_COMMIT")
[ "$step" = database ] || commits+=("$ASK_HEAD_COMMIT")
git -C "$src" fetch -q --depth 1 origin "${commits[@]}" || fail "could not fetch ${commits[*]} from $repo"
git -C "$src" -c advice.detachedHead=false checkout -q "$ASK_LOAD_COMMIT" || fail "could not check out $ASK_LOAD_COMMIT"
lt=$src/packages/envoy/loadtest
[ -x "$lt/stack.sh" ] || fail "$ASK_LOAD_COMMIT holds no loadtest/stack.sh"
[ -f "$lt/job/$pieces_name" ] || fail "$ASK_LOAD_COMMIT holds no loadtest/job/$pieces_name"
goroot=$(GOTOOLCHAIN=auto go -C "$src/packages/envoy" env GOROOT) || fail "no Go release that the go.mod of $ASK_LOAD_COMMIT takes"
export PATH=$goroot/bin:$PATH
seed_tree=$(git -C "$src" rev-parse "$ASK_LOAD_COMMIT:packages/envoy/cmd/dispatch-seed") || fail "$ASK_LOAD_COMMIT holds no cmd/dispatch-seed"

export LOADTEST_ROOT=$work/root LOADTEST_SRC=$src LOADTEST_PG_BINDIR=${LOADTEST_PG_BINDIR:-/usr/lib/postgresql/18/bin} LOADTEST_SERVER_CPUS=0-15
unset LOADTEST_GENERATOR_CPUS LOADTEST_GOMAXPROCS LOADTEST_DISPATCH_COMMIT LOADTEST_DISPATCH_SRC LOADTEST_DISPATCH_ENV LOADTEST_ENVOY_RTT LOADTEST_PG_DIRECT
# shellcheck source=packages/envoy/loadtest/common.sh
# shellcheck disable=SC1091
source "$lt/common.sh"
resolve_paths
pieces=$(sha256_of "$lt/job/$pieces_name") || fail "could not read $pieces_name"

check_cpu_pinning
server_cpus=$(server_cpu_count)
driver_cpus=$(cpu_count "${LOADTEST_GENERATOR_CPUS:-}") || driver_cpus=no
[ "$server_cpus:$driver_cpus" = 16:4 ] || fail "this machine has $server_cpus CPUs for the server and $driver_cpus for the driver, not 16 and 4"

control_commit=
commit_control() {
  local patch=$lt/job/$patch_name
  [ -f "$patch" ] || fail "$ASK_LOAD_COMMIT holds no loadtest/job/$patch_name, the change that makes a create wait for its comparison"
  git -C "$src" worktree add -q --detach "$work/control" "$ASK_HEAD_COMMIT" || fail "could not check out the head $ASK_HEAD_COMMIT beside the harness"
  git -C "$work/control" apply --check "$patch" >"$out/control-apply.log" 2>&1 ||
    fail "$patch_name does not apply to the head $ASK_HEAD_COMMIT, so nothing was built: $(<"$out/control-apply.log")"
  git -C "$work/control" apply --index "$patch"
  GIT_AUTHOR_DATE='2026-01-01T00:00:00Z' GIT_COMMITTER_DATE='2026-01-01T00:00:00Z' \
    git -C "$work/control" -c user.name='ask-comparison-run' -c user.email='ask-comparison-run@example.com' -c commit.gpgsign=false \
    commit -q -m 'The negative control: a create waits for its comparison'
  control_commit=$(git -C "$work/control" rev-parse HEAD)
}

stack() { "$lt/stack.sh" "$@"; }
logged() { "$@" >>"$out/stack.log" 2>&1 || { tail -n 40 -- "$out/stack.log" >&2; fail "$* failed (out/stack.log)"; }; }

built=
build() {
  [ "$built" != "$1" ] || return 0
  LOADTEST_DISPATCH_COMMIT=$1 logged stack setup
  built=$1
}

write_settings() {
  (umask 077 && printf 'stub-key\n' >"$work/stub-key")
  cat >"$work/base.env" <<ENV
DISPATCH_EMBEDDER=azure
DISPATCH_AZURE_EMBED_ENDPOINT=https://$embed_address
DISPATCH_AZURE_EMBED_DEPLOYMENT=$embed_deployment
DISPATCH_AZURE_EMBED_KEY=stub-key
DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE=1000000
DISPATCH_VERSION_PASS=off
SSL_CERT_FILE=$work/stub-embed.pem
ENV
}

start_stand_in() {
  local name=$1 log=$out/$1.log pid
  "$lt/stack.sh" loadgen "$@" >"$log" 2>&1 &
  pid=$!
  stand_ins+=("$pid")
  for _ in $(seq 1 100); do
    ! grep -q serving "$log" || return 0
    kill -0 "$pid" 2>/dev/null || fail "loadgen $name exited: $(<"$log")"
    sleep 0.1
  done
  fail "loadgen $name did not say that it serves: $(<"$log")"
}

start_embedder() {
  start_stand_in stub-embed -listen "$embed_address" -key-file "$work/stub-key" -cert-out "$work/stub-embed.pem" "$@"
}

start_dispatch_within() {
  LOADTEST_DISPATCH_ENV=$2 LOADTEST_DISPATCH_HEALTHZ_SECONDS=$1 logged stack start-dispatch "$3"
}

keep_data() {
  logged stack stop
  tar -C "$LOADTEST_ROOT/pg" -cf - data | gcloud storage cp --quiet - "$1.tar" >/dev/null || fail "could not keep the database at $1.tar"
  copy "$2" "$1.json"
}

restore_data() {
  logged stack stop
  rm -rf -- "$LOADTEST_ROOT/pg/data"
  gcloud storage cat "$1.tar" | tar -C "$LOADTEST_ROOT/pg" -xf - || fail "could not restore the database from $1.tar"
  logged stack start
}

forget_indexed_texts() {
  sql_dispatch -c 'truncate refs_grammar_owed, refs_forms_owed, refs_decisions_forms_owed, refs_decisions_forms_seed_owed,
    refs_store_forms_owed, refs_result_forms_owed, refs_one_source_owed, refs_one_source_seed_owed' >/dev/null ||
    fail "could not empty the queues of the texts whose references the seed indexed"
}

give_the_questions_their_pieces() {
  sql_dispatch -f "$lt/job/$pieces_name" >"$out/pieces-$1.log" 2>&1 ||
    { tail -n 5 -- "$out/pieces-$1.log" >&2; fail "could not give the questions of the database $1 as many vectors as production's have (out/pieces-$1.log)"; }
  sql_dispatch -c 'update public.meaning_vectors_fill set paused = false' >/dev/null || fail "could not let the server build the graphs of the database $1"
}

wait_until_nothing_is_owed() {
  local began=$SECONDS owed
  while ((SECONDS - began < first_start_seconds)); do
    owed=$(sql_dispatch -At -c "select concat_ws(', ',
      case when exists (select from backlink_pending) then 'backlink counts' end,
      case when exists (select from refs_grammar_owed) or exists (select from refs_forms_owed) then 'references' end,
      case when exists (select from document_block_versions where windows_owed_at is not null)
        or exists (select from comment_block_state where windows_owed_at is not null)
        or exists (select from message_block_state where windows_owed_at is not null)
        or exists (select from ask_block_state where windows_owed_at is not null) then 'embedding windows' end)") ||
      fail "could not read what the database $1 owes its server"
    [ -n "$owed" ] || return 0
    sleep 1
  done
  fail "after ${first_start_seconds}s the database $1 still owes its server work that would run beside a measurement: $owed"
}

keep_database() {
  local name=$1 url=$databases_url/$1-$ASK_BASE_COMMIT scale answered largest record=$work/$1.json began seconds kept
  case $name in
    today) scale=0.1 answered=11042 largest=5735 ;;
    tenfold) scale=1 answered=110420 largest=57350 ;;
  esac
  list_kept "$url" "$work/kept-databases.txt"
  for kept in after before; do
    grep -qxF "$url/$kept.json" "$work/kept-databases.txt" || continue
    copy "$url/$kept.json" "$record"
    jq -e --arg tree "$seed_tree" --arg embedder "$embedder" --arg root "$LOADTEST_ROOT" --arg kept "$kept" --arg pieces "$pieces" \
      '.seed_tree == $tree and .embedder == $embedder and .root == $root and ($kept == "before" or .pieces_sha256 == $pieces)' "$record" >/dev/null ||
      fail "the database at $url was made by another cmd/dispatch-seed or another $pieces_name, for another embedder or under another directory: $(jq -c . "$record"). Give this one an ASK_BUCKET of its own, or remove that copy"
    [ "$kept" = before ] || return 0
    break
  done
  build "$ASK_BASE_COMMIT"
  if [ -s "$record" ]; then
    say "the seed of the database $name is kept at $url/before.tar"
    restore_data "$url/before"
  else
    say "seeding the database $name at --scale $scale"
    logged stack start
    sql_dispatch -d postgres -c 'drop database if exists dispatch' >/dev/null
    sql_dispatch -d postgres -c 'create database dispatch' >/dev/null
    began=$SECONDS
    env -i PATH=/usr/local/bin:/usr/bin:/bin HOME="$LOADTEST_ROOT/home" TMPDIR="$LOADTEST_ROOT/tmp" \
      "$LOADTEST_ROOT/bin/dispatch-seed-harness" --database-url "$(database_url)" --scale "$scale" \
      --answered-questions "$answered" --answered-in-largest "$largest" --embedder-identity "$embedder" >"$out/seed-$name.log" 2>&1 ||
      { tail -n 40 -- "$out/seed-$name.log" >&2; fail "the seed of the database $name failed (out/seed-$name.log)"; }
    jq -n --arg name "$name" --arg scale "$scale" --argjson answered "$answered" --argjson largest "$largest" --arg embedder "$embedder" \
      --arg tree "$seed_tree" --arg load "$ASK_LOAD_COMMIT" --arg base "$ASK_BASE_COMMIT" --arg root "$LOADTEST_ROOT" --argjson seconds "$((SECONDS - began))" \
      '{name: $name, scale: $scale, answered_questions: $answered, answered_questions_in_project: $largest, embedder: $embedder,
        seed_tree: $tree, seeded_at_commit: $load, first_started_at_commit: $base, root: $root, seed_seconds: $seconds}' >"$record"
    keep_data "$url/before" "$record"
    logged stack start
  fi
  forget_indexed_texts
  give_the_questions_their_pieces "$name"
  began=$SECONDS
  start_embedder
  start_dispatch_within "$first_start_seconds" "$work/base.env" "$out/first-start-$name.log"
  seconds=$((SECONDS - began))
  wait_until_nothing_is_owed "$name"
  database_url >"$work/pg-url"
  stack loadgen ask-comparison ready -pg-file "$work/pg-url" -embedder "$embedder" -quiet-wait "${first_start_seconds}s" -out "$work/ready.json" >"$out/ready-$name.log" 2>&1 ||
    { tail -n 5 -- "$out/ready-$name.log" >&2; fail "the database $name is not ready to be measured (out/ready-$name.log)"; }
  jq -e --argjson answered "$answered" --argjson largest "$largest" '.answered_questions == $answered and .answered_questions_in_project == $largest' "$work/ready.json" >/dev/null ||
    fail "the database $name does not hold the $answered answered questions asked for, $largest of them in the largest project: $(jq -c . "$work/ready.json")"
  logged stack stop
  stop_stand_ins
  jq --slurpfile ready "$work/ready.json" --argjson seconds "$seconds" --argjson bytes "$(du -sb -- "$LOADTEST_ROOT/pg/data" | cut -f1)" --arg pieces "$pieces" \
    '. + $ready[0] + {first_start_seconds: $seconds, bytes: $bytes, pieces_sha256: $pieces}' "$record" >"$record.new"
  mv -- "$record.new" "$record"
  keep_data "$url/after" "$record"
  say "the database $name is kept at $url: $(jq -c . "$record")"
}

database_url() { printf 'postgres://postgres@127.0.0.1:%s/dispatch?sslmode=disable\n' "$(jq -er .ports.postgres "$LOADTEST_ROOT/stack.json")"; }

write_settings
if [ "$step" = database ]; then
  keep_database "$database"
  finish 0
fi

copy "$ASK_EMBED_DELAYS" "$work/embed-delays"
copy "$ASK_VERDICTS" "$work/verdicts"
if [ "$step" = 1 ]; then
  awk '$1 <= 10000000 && $2 == "yes" && !yes { yes = $0 } $1 <= 10000000 && $2 == "no" && n < 19 { no[++n] = $0 }
    END { if (yes == "") exit; print yes; for (i = 1; i <= n; i++) print no[i] }' "$work/verdicts" >"$work/verdicts-used"
  [ -s "$work/verdicts-used" ] || fail "$ASK_VERDICTS holds no verdict that names a question within 10 s"
else
  cp -- "$work/verdicts" "$work/verdicts-used"
fi

jq -n --arg step "$step${database:+ $database}" --arg load "$ASK_LOAD_COMMIT" --arg head "$ASK_HEAD_COMMIT" --arg base "$ASK_BASE_COMMIT" \
  --arg delays "$(sha256_of "$work/embed-delays")" --arg verdicts "$(sha256_of "$work/verdicts")" \
  '{step: $step, load_commit: $load, head_commit: $head, base_commit: $base, embed_delays_sha256: $delays, verdicts_sha256: $verdicts}' >"$out/run.json"
list_kept "$run_url" "$work/saved.txt"
if grep -qxF "$run_url/run.json" "$work/saved.txt"; then
  copy "$run_url/run.json" "$work/run-before.json"
  cmp -s "$out/run.json" "$work/run-before.json" ||
    fail "the run $ASK_RUN belongs to other commits, another step or other input files, and its blocks count for those alone: $(jq -c . "$work/run-before.json"). Give this run a name of its own"
  say "going on with the run $ASK_RUN"
fi
[[ $step = [24] || $step:$database = 3:today ]] || commit_control
grep -qxF "$run_url/run.json" "$work/saved.txt" || copy "$out/run.json" "$run_url/run.json"

restored=
part='' part_database='' part_rate=''
saved() { grep -qxF "$run_url/$part/$1-$2.json" "$work/saved.txt"; }

prepare_part() {
  [ "$restored" != "$part" ] || return 0
  stop_stand_ins
  restore_data "$databases_url/$part_database-$ASK_BASE_COMMIT/after"
  start_embedder -query-delays "$work/embed-delays" -delay-documents
  start_stand_in stub-model -listen "$model_address" -key-file "$work/stub-key" -verdicts "$work/verdicts-used"
  {
    cat -- "$work/base.env"
    printf 'DISPATCH_ASK_COMPARE_MODEL_%s\n' KIND=anthropic "ENDPOINT=http://$model_address" DEPLOYMENT=example-model \
      "KEY_FILE=$work/stub-key" "TOKENS_PER_MINUTE=$(token_limit)"
  } >"$work/compare.env"
  (umask 077 && jq -r .dispatch_token "$LOADTEST_ROOT/stack.json" >"$work/token")
  database_url >"$work/pg-url"
  restored=$part
}

sampler='' sampler_session=ask-comparison-waits
sample_waits() {
  sql_dispatch -At >"$1" 2>>"$out/stack.log" <<SQL &
set application_name = '$sampler_session';
select to_char(clock_timestamp() at time zone 'utc', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'),
  backend_type, coalesce(state, '-'), coalesce(wait_event_type, '-'), coalesce(wait_event, '-'), count(*)
  from pg_stat_activity where pid <> pg_backend_pid() group by 2, 3, 4, 5 order by 6 desc \\watch i=1
SQL
  sampler=$!
}

stop_sampling() {
  while kill -0 "$sampler" 2>/dev/null; do
    sql_dispatch -At -c "select pg_terminate_backend(pid) from pg_stat_activity where application_name = '$sampler_session'" >/dev/null ||
      fail 'could not end the sampling of what PostgreSQL waits for'
    sleep 0.2
  done
  wait "$sampler" || true
}

token_limit() { printf '%s\n' "$((325000 * part_rate / 18))"; }

measure_block() {
  local side=$1 pair=$2 creates=$3 of=$4 commit settings=$work/compare.env name=$1-$2 dir=$out/$part status=0 where tries=()
  case $side in
    head) commit=$ASK_HEAD_COMMIT ;;
    base)
      commit=$ASK_BASE_COMMIT
      if [ "$step" = 4 ]; then tries=(-try); else settings=$work/base.env; fi
      ;;
    control) commit=$control_commit ;;
  esac
  prepare_part
  build "$commit"
  wait_for_quiet_box
  mkdir -p -- "$dir"
  start_dispatch_within "$start_seconds" "$settings" "$dir/$name.log"
  say "$part: block $name, $creates questions at $part_rate a minute"
  sample_waits "$dir/$name.waits"
  stack loadgen ask-comparison block -side "$side" "${tries[@]}" -build "$commit" -pair "$pair" -creates "$creates" -of "$of" -rate "$part_rate" \
    -url "http://127.0.0.1:$(jq -er .ports.dispatch "$LOADTEST_ROOT/stack.json")" -pg-file "$work/pg-url" -token-file "$work/token" \
    -log "$dir/$name.log" -embedder "$embedder" -model-url "http://$model_address" -out "$dir/$name.json" >"$dir/$name.txt" 2>&1 || status=$?
  stop_sampling
  logged stack stop dispatch
  gzip -f -- "$dir/$name.log" "$dir/$name.waits"
  where=$run_url/$part/$name
  [ "$status" = 0 ] || where=$run_url/$part/failed/$name-$started
  copy "$dir/$name.log.gz" "$where.log.gz"
  copy "$dir/$name.waits.gz" "$where.waits.gz"
  copy "$dir/$name.txt" "$where.txt"
  if [ "$status" != 0 ]; then
    cat -- "$dir/$name.txt" >&2
    finish 1 "FAILED: $part: block $name failed; it is kept at $where.txt, and the blocks before it are saved"
  fi
  copy "$dir/$name.json" "$where.json"
  printf '%s\n' "$where.json" >>"$work/saved.txt"
}

outside=false undecided=false
measure_part() {
  local creates=$4 bases=$5 controls=$6 control_first=$7 open blocks most pair size side order whole files=() sides failed
  part=$1 part_database=$2 part_rate=$3
  shift 7
  keep_database "$part_database"
  open=$(jq -er .open_issues "$work/$part_database.json")
  most=$((open < block_most ? open : block_most))
  blocks=$(((creates + most - 1) / most))
  sides=(-side "head=$creates")
  [ "$bases" = 0 ] || sides+=(-side "base=$creates")
  [ "$controls" = 0 ] || sides+=(-side "control=$controls")

  if [ "$control_first" = true ]; then
    saved control 1 || measure_block control 1 "$controls" "$controls"
    fetch_block control 1
    stack loadgen ask-comparison report -side "control=$controls" -need slow-control-p95 -out "$out/$part/control.json" "$out/$part/control-1.json" >"$out/$part/control.md" 2>&1 ||
      { cat -- "$out/$part/control.md" >&2; finish 1 "FAILED: $part: the negative control was not slow, so this run would not show a create that waits for its comparison"; }
  fi
  for ((pair = 1; pair <= blocks; pair++)); do
    size=$((creates / blocks + (pair <= creates % blocks ? 1 : 0)))
    order=(head)
    [ "$bases" = 0 ] || order=(head base)
    [ "$bases" = 0 ] || ((pair % 2)) || order=(base head)
    whole=true
    for side in "${order[@]}"; do saved "$side" "$pair" || whole=false; done
    for side in "${order[@]}"; do
      [ "$whole" = true ] || measure_block "$side" "$pair" "$size" "$creates"
      fetch_block "$side" "$pair"
      files+=("$out/$part/$side-$pair.json")
    done
  done
  if [ "$controls" != 0 ]; then
    saved control 1 || measure_block control 1 "$controls" "$controls"
    fetch_block control 1
    files+=("$out/$part/control-1.json")
  fi

  failed=$(grep -c "^$run_url/$part/failed/.*\.txt$" "$work/saved.txt" || true)
  local status=0 notes=(
    -note "Head $ASK_HEAD_COMMIT, merge base $ASK_BASE_COMMIT, driver and seed $ASK_LOAD_COMMIT; run $ASK_RUN, step $step, part $part"
    -note "$server_cpus CPUs for Dispatch and PostgreSQL together, and $driver_cpus CPUs for the driver and the stand-ins, as the scripts derive them"
    -note "The model may take $(token_limit) tokens a minute. A seeded question is shorter than a real one, so this limit binds less than in production"
    -note "Both blocks of a pair ask on the same issues, in different words")
  [ "$failed" = 0 ] || notes+=(-note "$failed $([ "$failed" = 1 ] && printf block || printf blocks) of this run failed before and $([ "$failed" = 1 ] && printf was || printf were) measured again: $run_url/$part/failed/")
  stack loadgen ask-comparison report "${sides[@]}" "$@" "${notes[@]}" -out "$out/$part/report.json" "${files[@]}" >"$out/$part/report.md" 2>&1 || status=$?
  cat -- "$out/$part/report.md"
  copy "$out/$part/report.md" "$run_url/$part/report-$creates.md"
  case $status in
    0 | 3 | 5) copy "$out/$part/report.json" "$run_url/$part/report-$creates.json" ;;
    *) finish 1 "FAILED: $part: the report failed ($run_url/$part/report-$creates.md)" ;;
  esac
  [ "$status" != 3 ] || outside=true
  [ "$status" != 5 ] || undecided=true
}

fetch_block() {
  mkdir -p -- "$out/$part"
  [ -s "$out/$part/$1-$2.json" ] || copy "$run_url/$part/$1-$2.json" "$out/$part/$1-$2.json"
}

build "$ASK_BASE_COMMIT"
case $step in
  1) measure_part first today 18 20 1 20 false -need comparisons-made,refusal,slow-control-median ;;
  2) measure_part overlap tenfold 180 200 1 0 false -judge-overlap -need made-but-for-time ;;
  3)
    if [ "$database" != today ]; then
      measure_part tenfold tenfold 180 1000 1 200 true -judge -margin 4 -need slow-control-p95,made-but-for-time
      [ "$undecided" = false ] || measure_part tenfold tenfold 180 2000 1 200 true -judge -need slow-control-p95,made-but-for-time
    fi
    [ "$database" = tenfold ] || measure_part today-18 today 18 455 0 0 false -judge
    ;;
  4) measure_part search tenfold 180 1000 1 0 false -judge-search -need slow-base-search ;;
esac
[ "$outside" = false ] || finish 3 "at least one part is outside its bounds"
finish 0 "every part of step $step${database:+ $database} passed"
