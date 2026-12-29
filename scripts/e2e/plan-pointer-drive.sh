#!/usr/bin/env bash



set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
started=$SECONDS
check=setup

begin() {
  check=$1
  echo "== $check"
}
note() { echo "   $*"; }
pass() { echo "ok $check"; }
fail() {
  echo "FAIL $check: $*" >&2
  exit 1
}
evidence=''
timeout_hook=''
# shellcheck source-path=SCRIPTDIR source=lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"

unset PGHOSTADDR PGSERVICE PGSERVICEFILE

runs=1
tasks=2
mid_approval=approved
base_commit=''
while [ $# -gt 0 ]; do
  case "$1" in
    --runs)
      [ $# -ge 2 ] || fail "--runs takes how many runs each arm makes"
      runs=$2
      shift 2
      ;;
    --runs=*)
      runs=${1#--runs=}
      shift
      ;;
    --tasks)
      [ $# -ge 2 ] || fail "--tasks takes how many tasks the staged plan holds, 1 or 2"
      tasks=$2
      shift 2
      ;;
    --tasks=*)
      tasks=${1#--tasks=}
      shift
      ;;
    --mid-approval)
      [ $# -ge 2 ] || fail "--mid-approval takes the watcher's shape, approved or unapproved"
      mid_approval=$2
      shift 2
      ;;
    --mid-approval=*)
      mid_approval=${1#--mid-approval=}
      shift
      ;;
    --base-commit)
      [ $# -ge 2 ] || fail "--base-commit takes the commit the control's daemon module is taken from"
      base_commit=$2
      shift 2
      ;;
    --base-commit=*)
      base_commit=${1#--base-commit=}
      shift
      ;;
    *) fail "unknown argument '$1': this script takes --base-commit <rev>, --runs <n>, --tasks <1|2> and --mid-approval <approved|unapproved>" ;;
  esac
done

pg_dsn=${LEGION_TEST_PG_DSN:-}
omp=${LEGION_OMP_PATH:-}
gh_path=${LEGION_GH_PATH:-}
trigger_seconds=${PLAN_POINTER_DRIVE_TRIGGER_SECONDS:-120}
session_seconds=${PLAN_POINTER_DRIVE_SESSION_SECONDS:-900}
attempts=${PLAN_POINTER_DRIVE_ATTEMPTS:-3}
head_module=$root/packages/daemon

work=''
dispatch_pid=''
watcher_pid=''
session_pid=''
databases=()

attempt_dir=''
kept_dir=''

cleanup() {
  local rc=$1 database
  trap - EXIT INT TERM
  set +e
  stop_tree "$session_pid"
  stop_tree "$watcher_pid"
  stop_pid "$dispatch_pid"
  for database in ${databases[@]+"${databases[@]}"}; do
    psql_env pg_dsn -X -q -v ON_ERROR_STOP=1 \
      -c "drop database if exists \"$database\" with (force)" >/dev/null 2>&1
  done
  [ -z "$work" ] || rm -rf "${work:?}/base"
  run_verdict "$rc" \
    "plan pointer drive: PASS in $((SECONDS - started))s (evidence: $work)" \
    "plan pointer drive: FAIL at $check after $((SECONDS - started))s${work:+ (evidence: $work)}"
}
trap 'cleanup "$?"' EXIT
trap 'cleanup 130' INT
trap 'cleanup 143' TERM

json_field() {
  # shellcheck disable=SC2016 # the JavaScript below is bun's, not this shell's
  bun -e 'const file = process.argv[2]; const value = JSON.parse(require("node:fs").readFileSync(file, "utf8"))[process.argv[1]]; if (!["string", "number", "boolean"].includes(typeof value) || value === "") { console.error(`no ${process.argv[1]} in ${file}`); process.exit(1); } console.log(value);' "$1" "$2"
}

compose_prompt() {
  local dir=$1 module=$2 issue=$3
  local -a args
  mkdir -p "$dir"
  LEGION_GH_PATH=$gh_path PLAYWRIGHT_BASE_URL=http://127.0.0.1:1 E2E_AGENT_TOKEN=e2e-token \
    bun "$root/scripts/e2e/plan-pointer-drive.ts" compose "$dir" "$module" "$issue" ||
    fail "the implementer's pane did not compose from $module"
  eval "args=( $(cat "$dir/arg.txt") )" ||
    fail "the composed argument in $dir/arg.txt is no shell word list"
  [ "${#args[@]}" -eq 2 ] ||
    fail "the composed argument in $dir/arg.txt is ${#args[@]} shell word(s), not the two the composer answers with: --append-system-prompt and the prompt file"
  [ "${args[0]}" = "--append-system-prompt" ] ||
    fail "the composed argument starts with '${args[0]}', not --append-system-prompt"
  cp -- "${args[1]}" "$dir/prompt.txt" || fail "the composed prompt file ${args[1]} could not be read"
  [ -s "$dir/prompt.txt" ] || fail "the prompt composed from $module is empty"
}

begin prerequisites
[ -n "$pg_dsn" ] ||
  fail "LEGION_TEST_PG_DSN is required: it names the loopback PostgreSQL server this run creates a database of its own on (postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable)"
for tool in bun go git jj psql curl dispatch python3 openssl jq; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
read_entry_fields
case "$pg_dsn" in
  postgres://* | postgresql://*) ;;
  *) fail "LEGION_TEST_PG_DSN must be a postgres:// or postgresql:// URL" ;;
esac
require_loopback_dsn db_host LEGION_TEST_PG_DSN "$pg_dsn" "this run creates and force-drops databases there" || fail "$db_host"
[ -n "$omp" ] || fail "LEGION_OMP_PATH is required: it names the Oh My Pi binary each session runs"
[ -x "$omp" ] || fail "LEGION_OMP_PATH=$omp is not an executable file"
[ -n "$gh_path" ] || gh_path=$(command -v gh) ||
  fail "no gh on PATH and no LEGION_GH_PATH: the pane composer is told the real gh"
[ -x "$gh_path" ] || fail "the gh the composer is told, $gh_path, is not an executable file"
[ -d "$head_module" ] || fail "the head arm's daemon module $head_module is missing"
[ -f "$head_module/go.mod" ] || fail "$head_module holds no go.mod"
[ -n "$base_commit" ] ||
  fail "--base-commit is required: it names the commit the control's daemon module is taken from (the merge base with the default branch), and a default of trunk() would make the head arm its own control once this change is on trunk"
base_sha=$(git -C "$root" rev-parse --verify "$base_commit^{commit}" 2>/dev/null) ||
  fail "--base-commit '$base_commit' is no commit of $root"
[ -n "$(git -C "$root" ls-tree --name-only "$base_sha" packages/daemon)" ] ||
  fail "the base arm's daemon module is missing: $base_sha holds no packages/daemon"
[ -n "$(git -C "$root" ls-tree --name-only "$base_sha" packages/envoy)" ] ||
  fail "the base arm's daemon module cannot build: $base_sha holds no packages/envoy, which packages/daemon/go.mod replaces github.com/sjawhar/envoy with"
case "$runs" in
  '' | *[!0-9]* | 0*) fail "--runs takes a count from 1 up, not '$runs'" ;;
esac
case "$tasks" in
  1 | 2) ;;
  *) fail "--tasks takes 1 or 2, not '$tasks': the staged plan holds one task or two" ;;
esac
case "$mid_approval" in
  approved | unapproved) ;;
  *) fail "--mid-approval takes approved or unapproved, not '$mid_approval': the watcher either records a plan review of the mid-session version or records none" ;;
esac
case "$attempts" in
  '' | *[!0-9]* | 0*) fail "PLAN_POINTER_DRIVE_ATTEMPTS takes a count from 1 up, not '$attempts'" ;;
esac
note "PostgreSQL $db_host (the URL is not printed), $runs run(s) per arm, up to $attempts attempt(s) each"
note "the staged plan holds $tasks task(s), and the watcher leaves the mid-session version $mid_approval"
note "head arm $head_module, base arm $base_sha"
pass

begin base-tree
work=$(mktemp -d "${TMPDIR:-/tmp}/plan-pointer-drive.XXXXXXXX")
mkdir -p "$work/base"
printf 'e2e-token\n' >"$work/dispatch-token"
chmod 600 "$work/dispatch-token"
base_paths=(packages/daemon packages/envoy)
base_metadata=$(git -C "$root" ls-tree --name-only "$base_sha" -- go.mod go.sum) ||
  fail "could not read the base commit's module metadata paths"
while IFS= read -r path; do
  [ -z "$path" ] || base_paths+=("$path")
done <<<"$base_metadata"
git -C "$root" archive "$base_sha" "${base_paths[@]}" | tar -x -C "$work/base" ||
  fail "git archive $base_sha did not extract the daemon's source and module metadata"
base_root=$(cd -- "$work/base" && pwd -P)
base_module=$base_root/packages/daemon
base_mod=$(GOWORK=off go -C "$base_module" env GOMOD) &&
  [ -f "$base_mod" ] && [[ "$base_mod" == "$base_root/"* ]] ||
  fail "the extracted base tree holds no Go module for $base_module"
note "work directory $work"
note "base daemon module $base_module"
pass

begin control
compose_prompt "$work/control/head" "$head_module" DRIVE-1
compose_prompt "$work/control/base" "$base_module" DRIVE-1
if cmp -s "$work/control/head/prompt.txt" "$work/control/base/prompt.txt"; then
  head_commit=$(jj -R "$root" log -r @ --no-graph -T commit_id) || head_commit='unknown'
  fail "the two arms compose the same prompt, byte for byte: this checkout's working copy ($head_commit) and --base-commit $base_sha carry the same packages/daemon text, so the base arm is no control"
fi
note "head prompt $(wc -c <"$work/control/head/prompt.txt") bytes, base prompt $(wc -c <"$work/control/base/prompt.txt") bytes, and they differ"
pass

session_unsets=()
mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  case "$name" in
    LEGION_* | DISPATCH_* | ENVOY_* | NATS_* | GH_* | GITHUB_* | PG* | OMP_SESSION_* | PI_SESSION_* | PI_TOOL_CALL_ID)
      session_unsets+=(-u "$name")
      ;;
  esac
done

run_attempt() {
  local arm=$1 number=$2 module=$3 attempt=$4
  local run="$arm-$number try $attempt" run_dir=$work/$arm-$number-try$attempt
  local database=ppd_${$}_${arm}_${number}_${attempt} database_url dispatch_port dispatch_url issue title
  local versions approved status=0
  local session_id=plan-pointer-drive-$arm-$number-try$attempt
  local -a session_env
  attempt_dir=$run_dir
  evidence=$run_dir
  mkdir -p "$run_dir/logs" "$run_dir/cwd" "$run_dir/tmp" "$run_dir/gh"

  begin "$run database"
  psql_env pg_dsn -X -q -v ON_ERROR_STOP=1 -c "create database \"$database\"" \
    >>"$run_dir/logs/postgres.log" 2>&1 ||
    fail "could not create the database $database on LEGION_TEST_PG_DSN; see $run_dir/logs/postgres.log"
  databases+=("$database")
  run_database_url database_url LEGION_TEST_PG_DSN "$pg_dsn" "$database" \
    "this run creates and force-drops databases there" || fail "$database_url"
  note "database $database"
  pass

  begin "$run dispatch"
  DATABASE_URL=$database_url FAKE_ENVOY_PORT=1 FAKE_GITHUB_PORT=1 \
    DISPATCH_E2E_AGENT_SECRETS_URL='' \
    DISPATCH_E2E_SERVER_TMPDIR="$run_dir/tmp" \
    start_process dispatch bash "$root/packages/dispatch/e2e/run-server.sh"
  await_start dispatch "$dispatch_pid" 600 "Dispatch to report its port" \
    dispatch_listening_port "$run_dir/logs/dispatch.log"
  dispatch_port=$(dispatch_listening_port "$run_dir/logs/dispatch.log") ||
    fail "Dispatch logged no port; see $run_dir/logs/dispatch.log"
  dispatch_url=http://127.0.0.1:$dispatch_port
  await_start dispatch "$dispatch_pid" 60 "Dispatch to answer /api/v1/whoami" \
    curl -fsS --max-time 5 -o /dev/null -H 'Authorization: Bearer e2e-token' "$dispatch_url/api/v1/whoami"
  note "Dispatch on $dispatch_url"
  pass

  begin "$run seed"
  PLAYWRIGHT_BASE_URL=$dispatch_url E2E_AGENT_TOKEN=e2e-token \
    bun "$root/scripts/e2e/plan-pointer-drive.ts" seed "$run_dir" "$tasks" ||
    fail "the staged issue was not seeded on $dispatch_url"
  issue=$(json_field issue "$run_dir/seed.json") || fail "the seed names no issue"
  title=$(json_field title "$run_dir/seed.json") || fail "the seed names no title"
  versions=$(json_field versionsAtStart "$run_dir/seed.json") ||
    fail "the seed does not say how many versions plan.md holds"
  approved=$(json_field approvedPlanVersionAtStart "$run_dir/seed.json") ||
    fail "the seed does not say which version the plan review approved"
  note "$title, approved at v$approved of $versions"
  pass

  begin "$run prompt"
  compose_prompt "$run_dir" "$module" "$issue"
  note "prompt $(wc -c <"$run_dir/prompt.txt") bytes from $module"
  pass

  session_env=("${session_unsets[@]}"
    OMP_SESSION_STORAGE=file
    "TMPDIR=$run_dir/tmp"
    "GH_CONFIG_DIR=$run_dir/gh"
    "DISPATCH_URL=$dispatch_url"
    "DISPATCH_TOKEN_FILE=$work/dispatch-token"
    DISPATCH_HOST=omp
    "DISPATCH_SESSION_ID=$session_id"
    ENVOY_URL=http://127.0.0.1:1)

  begin "$run dispatch-cli"
  env "${session_env[@]}" dispatch read --issue "$issue" --artifact plan-md \
    >"$run_dir/logs/dispatch-cli.log" 2>&1 ||
    fail "dispatch read --issue $issue --artifact plan-md failed in the session's own environment; see $run_dir/logs/dispatch-cli.log"
  grep -q "^Versions: $versions\$" "$run_dir/logs/dispatch-cli.log" ||
    fail "the staged plan does not read back at $versions versions; see $run_dir/logs/dispatch-cli.log"
  grep -q "^Approval: approved v$approved by " "$run_dir/logs/dispatch-cli.log" ||
    fail "the staged plan does not read back as approved at v$approved; see $run_dir/logs/dispatch-cli.log"
  pass

  begin "$run task"
  [ -s "$run_dir/task.txt" ] || fail "the seed wrote no task line to $run_dir/task.txt"
  note "task: $(cat "$run_dir/task.txt")"
  pass

  begin "$run session"
  PLAYWRIGHT_BASE_URL=$dispatch_url E2E_AGENT_TOKEN=e2e-token \
    start_process watcher bun "$root/scripts/e2e/plan-pointer-drive.ts" advance \
    "$run_dir" "$trigger_seconds" "$mid_approval"
  start_process session env -C "$run_dir/cwd" "${session_env[@]}" \
    timeout "$session_seconds" "$omp" -p --session-dir "$run_dir/sess" \
    "$(cat "$run_dir/task.txt")" --append-system-prompt "$(cat "$run_dir/prompt.txt")"
  wait "$session_pid" || status=$?
  session_pid=''
  [ "$status" -eq 0 ] ||
    fail "the session exited $status (124 is its ${session_seconds}s bound); see $run_dir/logs/session.log"
  until_true "$((trigger_seconds + 120))" \
    "the watcher to move the plan (see $run_dir/logs/watcher.log)" test -f "$run_dir/advance.json"
  stop_tree "$watcher_pid"
  watcher_pid=''
  note "session wrote $(wc -c <"$run_dir/logs/session.log") bytes of output"
  pass

  begin "$run row"
  PLAYWRIGHT_BASE_URL=$dispatch_url E2E_AGENT_TOKEN=e2e-token \
    bun "$root/scripts/e2e/plan-pointer-drive.ts" score "$run_dir" "$arm" "$number" "$attempt" ||
    fail "the attempt's row did not score; see $run_dir"
  pass

  begin "$run teardown"
  stop_pid "$dispatch_pid"
  dispatch_pid=''
  psql_env pg_dsn -X -q -v ON_ERROR_STOP=1 \
    -c "drop database if exists \"$database\" with (force)" >>"$run_dir/logs/postgres.log" 2>&1 ||
    fail "could not drop the database $database; see $run_dir/logs/postgres.log"
  pass
}

run_one() {
  local arm=$1 number=$2 module=$3
  local attempt row scorable
  kept_dir=''
  for ((attempt = 1; attempt <= attempts; attempt++)); do
    run_attempt "$arm" "$number" "$module" "$attempt"
    row=$attempt_dir/row.json
    scorable=$(json_field scorable "$row") || fail "the row in $row says nothing about scorable"
    if [ "$scorable" = true ]; then
      kept_dir=$attempt_dir
      return 0
    fi
    note "$arm-$number try $attempt discarded as unscorable: the mid-session version landed at $(json_field landedAt "$row"), and the scored file's write time is $(json_field scoredWroteAt "$row") (from $(json_field scoredWroteFrom "$row"))"
  done
  begin "$arm-$number"
  fail "all $attempts attempt(s) were unscorable: the session wrote the scored file before the mid-session version landed each time, so the run is neither a pass nor a failure; see $work"
}

head_dirs=()
base_dirs=()
for ((i = 1; i <= runs; i++)); do
  run_one head "$i" "$head_module"
  head_dirs+=("$kept_dir")
  run_one base "$i" "$base_module"
  base_dirs+=("$kept_dir")
done

begin summary
evidence=$work
for arm in head base; do
  declare -n kept="${arm}_dirs"
  PLAYWRIGHT_BASE_URL=http://127.0.0.1:1 \
    bun "$root/scripts/e2e/plan-pointer-drive.ts" summarize "$arm" "${kept[@]}" ||
    fail "the $arm arm's rows did not summarize"
  unset -n kept
done
pass
run_end
