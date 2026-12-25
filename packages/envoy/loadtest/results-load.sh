#!/usr/bin/env bash
set -uo pipefail
results_load_help() {
  cat <<'EOF'
results-load.sh: the results check on one machine, against one Dispatch binary, with the copy's
rules read from a hand-written copy.json.

  results-load.sh --pg ADMIN_URL --bin DIR --dispatch BINARY --label NAME --out DIR
                  [--multiple M] [--duration D] [--rate-multiple R] [--latency sample|0]
                  [--results-history [--main-dispatch MAIN]] [--results-fill before-window|at-minute:M|off]
  results-load.sh -h | --help

ADMIN_URL is a Postgres URL with createdb rights (the stack's, `stack.sh start`); DIR holds
loadgen, nats-server, fixturebuckets, envoy-listener and dev-oidc-issuer (the stack's bin,
`stack.sh setup`). NAME, lower case, names the database and the run's build.

loadgen copy writes to a scratch copy alone, so this run reads a hand-written copy.json at
multiple M, which names the multiple and the one project's clone issues, all that the replay and
loadgen pr-heads read of it:
  {"schema": 1, "multiple": 1, "project_spans": [{"project": "E2E", "issues": 10}]}

It makes the database results_load_<label>, starts its own NATS, the listener and its token
issuer, the GitHub fake (loadgen github-fake --latency) and BINARY with a throwaway App whose
DISPATCH_GITHUB_API_BASE names the fake, writes project E2E of 10 x M issues, each with a
Verification document holding a check CI proves, and pull request heads on clone issues 1 to 9
(1-6 open, 7-8 merged, 9 closed), then copy.json, loadgen pr-heads, the fake again, which reads
those heads from the database (-pg-file) to list their open pull requests and find their merged
ones, a replay of the results route for D
(default 10m) at R (default 2) times 432,000 requests a day with half moved to the checks route,
the sampler, the statements, judge-input and judge (loadgen judge -h gives the results.* and
github.* measures). It prints each results and GitHub line of OUT/step/report.json and the fake's
final counts, and stops every process it started. --multiple (1 to 99, default 1), --duration,
--rate-multiple and --latency (default sample) change the run's size, length, rate and the
fake's delay.

From the repository root:
  LOADTEST_ROOT=<root> packages/envoy/loadtest/stack.sh setup
  LOADTEST_ROOT=<root> packages/envoy/loadtest/stack.sh start
  packages/envoy/loadtest/results-load.sh \
    --pg "postgres://postgres@127.0.0.1:$(jq .ports.postgres <root>/stack.json)/postgres?sslmode=disable" \
    --bin <root>/bin --dispatch <the Dispatch binary of the commit> --label head --out <dir>

--results-history runs the results history of cluster.sh's replay-mix on this machine, the run
Verification v29's c-results-load asks for: the listener takes GitHub's webhooks with a throwaway
secret and the copy's listener's GitHub settings, and runs with ENVOY_GITHUB_BODIES=on, so each
pull request, review and push envelope carries GitHub's body; BINARY is stopped once the copy's
heads are written, so loadgen results-history-written puts the run's own left-out issue into the
database while no server runs (v29 asks for it before the server starts), and started again on the
same database, NATS, listener and fake; then, before the window, loadgen results-history-plan of
seeded-heads.json and that record (-written), loadgen results-history-feed (the history told to the
fake, CI, events and Verification documents through the listener), the history fill at its
placement, loadgen results-history-feed -results and the before capture (loadgen
results-history-capture -label before); loadgen results-history-window beside the run; then the
head capture and BINARY's log copied into the step as results-history-dispatch-head.log; with
--main-dispatch MAIN, BINARY stopped and MAIN started in its place with the same settings,
database, NATS, listener and fake, the main capture, and MAIN's log as
results-history-dispatch-main.log. Each capture reads every issue the plan captures with -pg-file
and -fake: its first 200 reads one at a time (-serial), each between two quiet spans of one length
with no read in flight, so the fake's request log says what each read sent; the rest 8 at a time.
--results-fill (default before-window with --results-history, else off) runs BINARY results-fill
once with BINARY's settings: before the window, where a fill that fails stops the run, or
started at minute M of the window (a whole minute below D, given in s, m or h), so its sends from
then to the window's end fall in the window, and waited for once the run ends; a BINARY that
answers results-fill as an unknown subcommand is recorded absent with its words. The step's
results-history-fill.json records the placement, start, end, exit status and last line; off runs
none and records that alone. With --results-fill and no --results-history, that record is the
step's only results-history file.

On the cluster copy, cluster.sh's --github-fake and --github-fake-image run
the same parts beside a run at ten times, with loadgen run's
-mix-change 'move 0.5 GET /api/v1/issues/{key}/results -> GET /api/v2/issues/{key}/checks'
(cluster.sh --help).
EOF
}
here=$(cd "$(dirname "$0")" && pwd)
pg_admin="" bin="" dispatch="" label="" out="" multiple=1 duration=10m rate=2 latency=sample history=false main_dispatch="" fill=""
while [ $# -gt 0 ]; do
  case $1 in
    --pg) pg_admin=$2; shift 2 ;;
    --bin) bin=$2; shift 2 ;;
    --dispatch) dispatch=$2; shift 2 ;;
    --label) label=$2; shift 2 ;;
    --out) out=$2; shift 2 ;;
    --multiple) multiple=$2; shift 2 ;;
    --duration) duration=$2; shift 2 ;;
    --rate-multiple) rate=$2; shift 2 ;;
    --results-history) history=true; shift ;;
    --main-dispatch) main_dispatch=$2; shift 2 ;;
    --results-fill) fill=$2; shift 2 ;;
    --latency) latency=$2; shift 2 ;;
    -h | --help)
      results_load_help
      exit 0
      ;;
    *)
      echo "results-load.sh: unknown argument $1" >&2
      results_load_help >&2
      exit 2
      ;;
  esac
done
die() { echo "results-load.sh: $*" >&2; exit 1; }
[ -n "$pg_admin" ] && [ -n "$bin" ] && [ -n "$dispatch" ] && [ -n "$out" ] || die "--pg, --bin, --dispatch, --label and --out are required"
[[ $label =~ ^[a-z][a-z0-9_]{0,30}$ ]] || die "--label '$label' is not a lower-case name"
[[ $multiple =~ ^[1-9][0-9]?$ ]] || die "--multiple '$multiple' is not a whole number from 1 to 99"
for tool in loadgen nats-server fixturebuckets envoy-listener dev-oidc-issuer; do [ -x "$bin/$tool" ] || die "$bin/$tool is not an executable"; done
for tool in psql jq curl openssl ss; do command -v "$tool" >/dev/null || die "$tool is not on PATH"; done
window_seconds() {
  [[ $1 =~ ^([1-9][0-9]*)(s|m|h)$ ]] || return 1
  case ${BASH_REMATCH[2]} in
    s) echo "${BASH_REMATCH[1]}" ;;
    m) echo $((BASH_REMATCH[1] * 60)) ;;
    h) echo $((BASH_REMATCH[1] * 3600)) ;;
  esac
}
if [ "$history" = true ]; then
  fill=${fill:-before-window}
else
  [ -z "$main_dispatch" ] || die "--main-dispatch belongs to --results-history: the main capture reads the history's issues on main's build"
fi
[ -z "$main_dispatch" ] || [ -x "$main_dispatch" ] || die "--main-dispatch '$main_dispatch' is not an executable"
fill_at=""
case ${fill:-off} in
  before-window | off) ;;
  at-minute:*)
    minute=${fill#at-minute:}
    if ! [[ $minute =~ ^(0|[1-9][0-9]{0,3})$ ]] || ! window=$(window_seconds "$duration") || ((minute * 60 >= window)); then
      die "--results-fill '$fill' names no whole minute of the --duration $duration window (a whole number of s, m or h)"
    fi
    fill_at=$((30 + minute * 60))
    ;;
  *) die "--results-fill '$fill' is not before-window, at-minute:<m> or off" ;;
esac
loadgen=$bin/loadgen
mkdir -p "$out"
dir=$(cd "$out" && pwd)
rm -rf -- "${dir:?}/run"
mkdir -p "$dir/run/home" "$dir/run/web" "$dir/run/nats" "$dir/step"
run=$dir/run step=$dir/step

read -r ephemeral_low _ </proc/sys/net/ipv4/ip_local_port_range
[ "$ephemeral_low" -gt 3024 ] || die "the ephemeral port range starts at $ephemeral_low, leaving no ports below it"
in_use() { for p in "$@"; do ss -Htln "sport = :$p" | grep -q . && return 0; done; return 1; }
while :; do
  base=$((1024 + RANDOM % (ephemeral_low - 1024 - 8)))
  in_use $base $((base + 1)) $((base + 2)) $((base + 3)) $((base + 4)) $((base + 5)) $((base + 6)) || break
done
dispatch_port=$base pprof_port=$((base + 2)) nats_port=$((base + 3)) nats_mon=$((base + 4))
fake_port=$((base + 5)) listener_port=$((base + 6))

db=results_load_$label
psql "$pg_admin" -qAtc "drop database if exists $db" -c "create database $db" || die "could not make database $db"
pg_url=$(jq -rn --arg u "$pg_admin" --arg d "$db" '$u | sub("/[^/?]*(?<q>\\?.*)?$"; "/" + $d + (.q // ""))')
umask 077
printf '%s\n' "$pg_url" >"$run/pg-url"
openssl rand -hex 24 >"$run/token"
openssl rand -hex 24 >"$run/listener-token"
[ "$history" = false ] || openssl rand -hex 24 >"$run/webhook-secret"
pem_b64=$(openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 2>/dev/null | base64 -w0)
[ ${#pem_b64} -gt 100 ] || die "openssl genpkey made no App key"
umask 022

pids=()
cleanup() { for p in "${pids[@]}"; do kill "$p" 2>/dev/null; done; wait 2>/dev/null; }
trap cleanup EXIT
"$bin/nats-server" -js -a 127.0.0.1 -p "$nats_port" -m "$nats_mon" -sd "$run/nats" >"$run/nats.log" 2>&1 &
pids+=($!)
provisioned=false
for _ in $(seq 1 30); do
  if "$bin/fixturebuckets" -url "nats://127.0.0.1:$nats_port" >"$run/fixturebuckets.log" 2>&1; then provisioned=true; break; fi
  sleep 1
done
[ "$provisioned" = true ] || die "fixturebuckets could not provision NATS (see $run/fixturebuckets.log)"
"$bin/dev-oidc-issuer" --token "envoy-listener-loadtest=system:serviceaccount:loadtest:dispatch=$run/dispatch-listener-token" >"$run/issuer.log" 2>&1 &
pids+=($!)
"$loadgen" github-fake -listen "127.0.0.1:$fake_port" -latency "$latency" -repos acme/widgets >"$run/fake.log" 2>&1 &
fake_pid=$!
pids+=($!)
issuer=""
for _ in $(seq 1 30); do
  issuer=$(grep -o 'issuer listening url=[^ ]*' "$run/issuer.log" | tail -n1 | cut -d= -f2-)
  [ -n "$issuer" ] && break
  sleep 1
done
[ -n "$issuer" ] || die "dev-oidc-issuer reported no URL (see $run/issuer.log)"
listener_github=()
[ "$history" = false ] ||
  listener_github=(ENVOY_WEBHOOKS=github "ENVOY_GITHUB_WEBHOOK_SECRET=$(cat "$run/webhook-secret")" ENVOY_REVIEWER_APP_ID=5341243
    ENVOY_VERDICT_APP_ID=5341240 ENVOY_MERGE_WINDOW_APP_ID=5341305 ENVOY_CI_VERIFY=on ENVOY_CI_LANE=on ENVOY_GITHUB_BODIES=on)
env -i PATH="$PATH" HOME="$run/home" PORT="$listener_port" ENVOY_LISTEN_HOST=127.0.0.1 ENVOY_MACHINE_ID="results-load-$label" \
  NATS_URLS="nats://127.0.0.1:$nats_port" ENVOY_API_TOKEN="$(cat "$run/listener-token")" ENVOY_OIDC_ISSUER="$issuer" \
  ENVOY_OIDC_AUDIENCE=envoy-listener-loadtest ENVOY_DISPATCH_PRINCIPAL=system:serviceaccount:loadtest:dispatch \
  ${listener_github[@]+"${listener_github[@]}"} "$bin/envoy-listener" >"$run/listener.log" 2>&1 &
pids+=($!)
dispatch_env=(PATH="$PATH" HOME="$run/home" XDG_CONFIG_HOME="$run/home" XDG_DATA_HOME="$run/home"
  DATABASE_URL="$pg_url" DISPATCH_AGENT_TOKEN="$(cat "$run/token")"
  DISPATCH_IDENTITY=header:X-Dispatch-User DISPATCH_IDENTITY_HEADER_TRUSTED=1
  DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_PORT="$dispatch_port" DISPATCH_SERVER_URL="http://127.0.0.1:$dispatch_port"
  DISPATCH_WEB_DIST="$run/web" DISPATCH_PPROF_PORT="$pprof_port"
  NATS_URLS="nats://127.0.0.1:$nats_port" ENVOY_URL="http://127.0.0.1:$listener_port"
  ENVOY_TOKEN="$(cat "$run/listener-token")" ENVOY_ACCOUNT_TOKEN_FILE="$run/dispatch-listener-token"
  DISPATCH_APP_CLIENT_ID="Iv1.$(openssl rand -hex 8)" DISPATCH_APP_PEM_B64="$pem_b64"
  DISPATCH_GITHUB_API_BASE="http://127.0.0.1:$fake_port")
dispatch_start() {
  # Appends, so a restart on the same log (the one the step keeps as the head build's) holds the
  # access lines of every server that ran before it too.
  env -i "${dispatch_env[@]}" "$1" >>"$2" 2>&1 &
  dispatch_pid=$!
  pids+=("$dispatch_pid")
  for _ in $(seq 1 240); do
    curl -fsS "http://127.0.0.1:$dispatch_port/healthz" >/dev/null 2>&1 && break
    sleep 1
  done
  curl -fsS "http://127.0.0.1:$dispatch_port/healthz" >/dev/null || die "Dispatch never served (see $2)"
}
dispatch_start "$dispatch" "$run/dispatch.log"
listener_sessions() {
  printf 'Authorization: Bearer %s' "$(cat "$run/listener-token")" |
    curl -fsS -o /dev/null -H @- "http://127.0.0.1:$listener_port/v1/sessions"
}
for _ in $(seq 1 120); do
  listener_sessions && break
  sleep 1
done
listener_sessions || die "the listener's session list never answered (see $run/listener.log)"
echo "results-load $label: Dispatch on $dispatch_port, listener on $listener_port, fake on $fake_port, NATS on $nats_port"
psql "$pg_url" -qAtc "create extension if not exists pg_stat_statements" || die "could not create pg_stat_statements in $db"

call() { curl -fsS -X "$1" "http://127.0.0.1:$dispatch_port$2" -H 'X-Dispatch-User: alice' -H 'Content-Type: application/json' -d "$3"; }
call POST /api/v1/projects '{"key":"E2E","name":"Results load"}' >/dev/null || die "could not make project E2E"
verification=$(printf '# Verification\n\n:::check{#gate ci_check="check-1" negative_control="Break one test and watch check-1 fail."}\nThe check-1 run passes at the head.\n:::\n')
for n in $(seq 1 $((10 * multiple))); do
  key=$(call POST /api/v1/issues "$(jq -nc --arg t "Results load issue $n" '{project: "E2E", title: $t, spec: "Ship the change once its CI passes.", force: true}')" | jq -r .key) ||
    die "could not make issue $n"
  call POST "/api/v1/issues/$key/artifacts" "$(jq -nc --arg c "$verification" '{name: "verification.md", content: $c}')" >/dev/null ||
    die "could not write $key's Verification document"
done
complete=$(psql "$pg_url" -qAtc "select count(*) from information_schema.columns where table_name = 'pull_request_heads' and column_name = 'attribution_complete'")
for n in $(seq 1 9); do
  state=open
  [ "$n" -le 6 ] || state=merged
  [ "$n" -ne 9 ] || state=closed
  extra_cols="" extra_vals=""
  [ "$complete" = 0 ] || { extra_cols=", attribution_complete"; extra_vals=", true"; }
  psql "$pg_url" -qAtc "insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, url, checked_at$extra_cols)
    values ('acme/widgets', $((100 + n)), md5('head-$n') || 'abcdef01', 'change-$n', 'main', '$state', 'E2E-$n', 'title', 'E2E-$n: change', 'https://github.com/acme/widgets/pull/$((100 + n))', now()$extra_vals)" ||
    die "could not write the head of E2E-$n"
done

jq -n --argjson m "$multiple" '{schema: 1, multiple: $m, project_spans: [{project: "E2E", issues: 10}]}' >"$run/copy.json"
jq '.routes = [.routes[0] | .route = "/api/v1/issues/{key}/results" | .family = "other" | .requests_per_day = 432000
      | .requests_per_hour = ([range(24)] | map(18000)) | .statuses = {"2xx": 432000} | .not_modified_share = 0 | .conditional = false
      | .caller_kinds = {"user": 432000} | .peers.caller_kinds = {"user": {"requests": 432000, "callers": 7}}
      | .keys = [{"hole": "key", "top": [{"key": "E2E-1", "weight": 0.05}], "distinct": 10, "rest_weight": 0.95}] | .modeled = []]
    | .sockets = [] | .hours = ([range(24)] | map(18000)) | .totals.request_lines = 432000
    | .sessions.day = {"mean": 2, "peak": 2, "answers_polls_per_second": 0}
    | .sessions.hours = ([range(24)] | map({"mean": 2, "peak": 2, "answers_polls_per_second": 0}))' \
  "$here/testdata/mix/mix-fixture.json" >"$step/mix-2026-11-30.json" || die "could not write the mix"

"$loadgen" pr-heads -pg-file "$run/pg-url" -copy "$run/copy.json" -out "$run/seeded-heads.json" || die "loadgen pr-heads failed"
kill "$fake_pid" && wait "$fake_pid" 2>/dev/null || true
"$loadgen" github-fake -listen "127.0.0.1:$fake_port" -latency "$latency" -repos acme/widgets -pg-file "$run/pg-url" >>"$run/fake.log" 2>&1 &
fake_pid=$!
pids+=($!)
for _ in $(seq 1 30); do
  curl -fsS -o /dev/null "http://127.0.0.1:$fake_port/_githubfake/counts" 2>/dev/null && break
  sleep 1
done
curl -fsS -o /dev/null "http://127.0.0.1:$fake_port/_githubfake/counts" || die "the GitHub fake did not serve again on the database's heads (see $run/fake.log)"

fill_run() {
  local started rc
  started=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  env -i "${dispatch_env[@]}" "$dispatch" results-fill >"$run/results-fill.log" 2>&1
  rc=$?
  printf '%s %s %s\n' "$rc" "$started" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" >"$run/results-fill.rc"
}
fill_record() {
  local started="" ended="" why="" last=""
  fill_exit="" fill_absent=""
  if [ "$fill" != off ]; then
    read -r fill_exit started ended <"$run/results-fill.rc" || die "the history fill left no exit status in $run/results-fill.rc"
    last=$(grep . "$run/results-fill.log" | tail -n 1)
    if [ "$fill_exit" = 2 ] && why=$(grep -m 1 -F 'unknown subcommand "results-fill"' "$run/results-fill.log"); then fill_absent=1; fi
  fi
  jq -n --arg c "$dispatch results-fill" --arg p "$fill" --arg a "$fill_absent" --arg w "$why" --arg s "$started" --arg e "$ended" \
    --arg x "$fill_exit" --arg l "$last" '{command: $c, placement: $p}
    + (if $p == "off" then {} else
        (if $a == "" then {} else {absent: true, why: $w} end) + {started: $s, ended: $e, exit: ($x | tonumber)}
        + (if $l == "" then {} else {last_line: $l} end)
      end)' >"$step/results-history-fill.json" || die "writing $step/results-history-fill.json failed"
  if [ -n "$fill_absent" ]; then
    echo "results-load $label: $dispatch has no results-fill, recorded absent: $why"
  elif [ "$fill" != off ]; then
    echo "results-load $label: $dispatch results-fill ($fill) exited $fill_exit: $last"
  fi
}
history_feed() {
  "$loadgen" results-history-feed -plan "$step/results-history-plan.json" -fake "http://127.0.0.1:$fake_port" \
    -listener "http://127.0.0.1:$listener_port/webhook/github" -secret-file "$run/webhook-secret" \
    -url "http://127.0.0.1:$dispatch_port" -token-file "$run/token" "$@" -out "$step/results-history-feed.json" >>"$run/results-history-feed.log" 2>&1 ||
    die "loadgen results-history-feed${*:+ $*} failed (see $run/results-history-feed.log)"
}
history_capture() {
  "$loadgen" results-history-capture -plan "$step/results-history-plan.json" -url "http://127.0.0.1:$dispatch_port" -token-file "$run/token" \
    -pg-file "$run/pg-url" -label "$1" -fake "http://127.0.0.1:$fake_port" -concurrency 8 -out "$step/results-history-answers-$1.json" >"$run/results-history-capture-$1.log" 2>&1 ||
    { echo "results-load $label: the $1 capture failed (see $run/results-history-capture-$1.log)" >&2; return 1; }
}
if [ "$history" = true ]; then
  # The left-out issue Verification v29 asks the harness to write for the run goes in while no
  # server runs: BINARY is stopped for it and started again on the same database, NATS, listener
  # and fake, so nothing of Dispatch's has read the issue's head before the window.
  kill -TERM "$dispatch_pid" 2>/dev/null && wait "$dispatch_pid" 2>/dev/null || true
  "$loadgen" results-history-written -pg-file "$run/pg-url" -heads "$run/seeded-heads.json" \
    -out "$step/results-history-written.json" >"$run/results-history-written.log" 2>&1 ||
    echo "results-load $label: loadgen results-history-written failed (see $run/results-history-written.log); its record says why and the judge fails results.withheld" >&2
  dispatch_start "$dispatch" "$run/dispatch.log"
  "$loadgen" results-history-plan -heads "$run/seeded-heads.json" -written "$step/results-history-written.json" \
    -out "$step/results-history-plan.json" >"$run/results-history-plan.log" 2>&1 ||
    die "loadgen results-history-plan failed (see $run/results-history-plan.log)"
  history_feed
fi
case ${fill:-off} in
  before-window)
    fill_run
    fill_record
    [ -n "$fill_absent" ] || [ "$fill_exit" = 0 ] || die "the history fill stopped the run before load: $dispatch results-fill exited $fill_exit (see $run/results-fill.log)"
    ;;
  off) [ -z "$fill" ] || fill_record ;;
esac
if [ "$history" = true ]; then
  history_feed -results
  history_capture before || die "the before capture failed"
fi

"$loadgen" scrape-processes -targets "127.0.0.1:$dispatch_port" -interval 5s -meta "$step/meta.json" -out "$step/envoy-processes.jsonl" >"$run/scrape.log" 2>&1 &
scrape=$!
"$loadgen" pg-statements -step "$step" -meta "$step/meta.json" -pg-file "$run/pg-url" >"$run/pg-statements.log" 2>&1 &
statements=$!
step_parts=pg_statements window_pid="" fill_pid=""
if [ "$history" = true ]; then
  step_parts+=,results_history
  "$loadgen" results-history-window -plan "$step/results-history-plan.json" -fake "http://127.0.0.1:$fake_port" \
    -listener "http://127.0.0.1:$listener_port/webhook/github" -secret-file "$run/webhook-secret" \
    -url "http://127.0.0.1:$dispatch_port" -token-file "$run/token" -pg-file "$run/pg-url" \
    -warmup 30s -duration "$duration" -out "$step/results-history-window.json" >"$run/results-history-window.log" 2>&1 &
  window_pid=$!
  pids+=("$window_pid")
fi
if [ -n "$fill_at" ]; then
  (sleep "$fill_at" && fill_run) &
  fill_pid=$!
  pids+=("$fill_pid")
fi
"$loadgen" run -source mix -name "results-load-$label" -events 0 -requests 0 -mix "$step/mix-2026-11-30.json" -copy "$run/copy.json" \
  -mix-hour day -rate-multiple "$rate" -session-multiple 1 -duration "$duration" -warmup 30s -grace 20s -rng-seed 1 -build-commit "$label" \
  -mix-change 'move 0.5 GET /api/v1/issues/{key}/results -> GET /api/v2/issues/{key}/checks' \
  -github-fake "http://127.0.0.1:$fake_port" \
  -allow-foreign -url "http://127.0.0.1:$dispatch_port" -listener "http://127.0.0.1:$listener_port" \
  -nats "nats://127.0.0.1:$nats_port" -nats-mon "http://127.0.0.1:$nats_mon" -pprof "http://127.0.0.1:$pprof_port" \
  -metrics "http://127.0.0.1:$dispatch_port" -pg-file "$run/pg-url" -token-file "$run/token" \
  -listener-token-file "$run/listener-token" -step-parts "$step_parts" -out "$step" >"$run/run.log" 2>&1
echo "results-load $label: loadgen run exited $? (see $run/run.log)"
if [ -n "$window_pid" ]; then
  wait "$window_pid"
  echo "results-load $label: loadgen results-history-window exited $? (see $run/results-history-window.log)"
fi
if [ -n "$fill_pid" ]; then
  wait "$fill_pid"
  fill_record
fi
kill -TERM "$statements"
sleep 12
kill -TERM "$scrape"
wait "$statements" "$scrape" 2>/dev/null
if [ "$history" = true ]; then
  history_capture head
  if [ -n "$main_dispatch" ]; then
    kill -TERM "$dispatch_pid" && wait "$dispatch_pid" 2>/dev/null
    cp -- "$run/dispatch.log" "$step/results-history-dispatch-head.log"
    dispatch_start "$main_dispatch" "$run/dispatch-main.log"
    history_capture main
    kill -TERM "$dispatch_pid" && wait "$dispatch_pid" 2>/dev/null
    cp -- "$run/dispatch-main.log" "$step/results-history-dispatch-main.log"
  else
    cp -- "$run/dispatch.log" "$step/results-history-dispatch-head.log"
  fi
fi
"$loadgen" judge-input -step "$step" -mix "$step/mix-2026-11-30.json" || die "loadgen judge-input failed"
"$loadgen" judge -step "$step" >"$run/judge.log" 2>&1
echo "results-load $label: loadgen judge exited $?"
jq -r '.measures[] | select(.id | test("^(results|github)\\.")) | [.id, (.value // "-"), .state, (.gated | tostring), (.reason // "")] | @tsv' "$step/report.json"
curl -fsS "http://127.0.0.1:$fake_port/_githubfake/counts" >"$run/fake-counts.json"
jq -c '.requests' "$run/fake-counts.json"
