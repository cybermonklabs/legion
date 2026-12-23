#!/usr/bin/env bash
# results-load.sh: the results check on one machine, against one Dispatch binary, with the copy's
# rules read from a hand-written copy.json.
#
#   results-load.sh --pg ADMIN_URL --bin DIR --dispatch BINARY --label NAME --out DIR
#                   [--multiple M] [--duration D] [--rate-multiple R] [--latency sample|0]
#                   [--seed-intake]
#   results-load.sh -h | --help
#
# ADMIN_URL is a Postgres URL with createdb rights (the stack's, `stack.sh start`); DIR holds
# loadgen, nats-server, fixturebuckets, envoy-listener and dev-oidc-issuer (the stack's bin,
# `stack.sh setup`). NAME, lower case, names the database and the run's build.
#
# loadgen copy writes to a scratch copy alone, so this run reads a hand-written copy.json at
# multiple M, which names the multiple and the one project's clone issues, all that the replay and
# loadgen pr-heads read of it:
#   {"schema": 1, "multiple": 1, "project_spans": [{"project": "E2E", "issues": 10}]}
#
# It makes the database results_load_<label>, starts its own NATS, the listener and its token
# issuer, the GitHub fake (loadgen github-fake --latency) and BINARY with a throwaway App whose
# DISPATCH_GITHUB_API_BASE names the fake, writes project E2E of 10 x M issues, each with a
# Verification document holding a check CI proves, and pull request heads on clone issues 1 to 9
# (1-6 open, 7-8 merged, 9 closed), then copy.json, loadgen pr-heads, the fake again, which reads
# those heads from the database (-pg-file) to list their open pull requests and find their merged
# ones, with --seed-intake loadgen ci-revisions-seed (for a build that reads intake's revisions;
# without it the copy of intake's record stays empty), a replay of the results route for D
# (default 10m) at R (default 2) times 432,000 requests a day with half moved to the checks route,
# the sampler, the statements, judge-input and judge (loadgen judge -h gives the results.* and
# github.* measures). It prints each results and GitHub line of OUT/step/report.json and the fake's
# final counts, and stops every process it started. --multiple (1 to 99, default 1), --duration,
# --rate-multiple and --latency (default sample) change the run's size, length, rate and the
# fake's delay.
#
# From the repository root:
#   LOADTEST_ROOT=<root> packages/envoy/loadtest/stack.sh setup
#   LOADTEST_ROOT=<root> packages/envoy/loadtest/stack.sh start
#   packages/envoy/loadtest/results-load.sh \
#     --pg "postgres://postgres@127.0.0.1:$(jq .ports.postgres <root>/stack.json)/postgres?sslmode=disable" \
#     --bin <root>/bin --dispatch <the Dispatch binary of the commit> --label head --out <dir> --seed-intake
#
# On the cluster copy, cluster.sh's --github-fake, --github-fake-image and --ci-revisions-seed run
# the same parts beside a run at ten times, with loadgen run's
# -mix-change 'move 0.5 GET /api/v1/issues/{key}/results -> GET /api/v2/issues/{key}/checks'
# (cluster.sh --help).
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
pg_admin="" bin="" dispatch="" label="" out="" multiple=1 duration=10m rate=2 latency=sample seed_intake=false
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
    --latency) latency=$2; shift 2 ;;
    --seed-intake) seed_intake=true; shift ;;
    -h | --help)
      sed -n '2,/^set -uo/p' "$0" | sed '$d; s/^# \{0,1\}//'
      exit 0
      ;;
    *) echo "results-load.sh: unknown argument $1" >&2; exit 2 ;;
  esac
done
die() { echo "results-load.sh: $*" >&2; exit 1; }
[ -n "$pg_admin" ] && [ -n "$bin" ] && [ -n "$dispatch" ] && [ -n "$out" ] || die "--pg, --bin, --dispatch, --label and --out are required"
[[ $label =~ ^[a-z][a-z0-9_]{0,30}$ ]] || die "--label '$label' is not a lower-case name"
[[ $multiple =~ ^[1-9][0-9]?$ ]] || die "--multiple '$multiple' is not a whole number from 1 to 99"
for tool in loadgen nats-server fixturebuckets envoy-listener dev-oidc-issuer; do [ -x "$bin/$tool" ] || die "$bin/$tool is not an executable"; done
for tool in psql jq curl openssl ss; do command -v "$tool" >/dev/null || die "$tool is not on PATH"; done
loadgen=$bin/loadgen
mkdir -p "$out"
dir=$(cd "$out" && pwd)
rm -rf -- "${dir:?}/run"
mkdir -p "$dir/run/home" "$dir/run/web" "$dir/run/nats" "$dir/step"
run=$dir/run step=$dir/step

# Ports no process listens on now, below the machine's ephemeral range, which an outbound
# connection of any process may take a port from between the check and the bind.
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
pem_b64=$(openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 2>/dev/null | base64 -w0)
[ ${#pem_b64} -gt 100 ] || die "openssl genpkey made no App key"
umask 022

pids=()
cleanup() { for p in "${pids[@]}"; do kill "$p" 2>/dev/null; done; wait 2>/dev/null; }
trap cleanup EXIT
"$bin/nats-server" -js -a 127.0.0.1 -p "$nats_port" -m "$nats_mon" -sd "$run/nats" >"$run/nats.log" 2>&1 &
pids+=($!)
# The buckets a listener copies, which no listener creates (stack.sh's start_nats).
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
env -i PATH="$PATH" HOME="$run/home" PORT="$listener_port" ENVOY_LISTEN_HOST=127.0.0.1 ENVOY_MACHINE_ID="results-load-$label" \
  NATS_URLS="nats://127.0.0.1:$nats_port" ENVOY_API_TOKEN="$(cat "$run/listener-token")" ENVOY_OIDC_ISSUER="$issuer" \
  ENVOY_OIDC_AUDIENCE=envoy-listener-loadtest ENVOY_DISPATCH_PRINCIPAL=system:serviceaccount:loadtest:dispatch \
  "$bin/envoy-listener" >"$run/listener.log" 2>&1 &
pids+=($!)
env -i PATH="$PATH" HOME="$run/home" XDG_CONFIG_HOME="$run/home" XDG_DATA_HOME="$run/home" \
  DATABASE_URL="$pg_url" DISPATCH_AGENT_TOKEN="$(cat "$run/token")" \
  DISPATCH_IDENTITY=header:X-Dispatch-User DISPATCH_IDENTITY_HEADER_TRUSTED=1 \
  DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_PORT="$dispatch_port" DISPATCH_SERVER_URL="http://127.0.0.1:$dispatch_port" \
  DISPATCH_WEB_DIST="$run/web" DISPATCH_PPROF_PORT="$pprof_port" \
  NATS_URLS="nats://127.0.0.1:$nats_port" ENVOY_URL="http://127.0.0.1:$listener_port" \
  ENVOY_TOKEN="$(cat "$run/listener-token")" ENVOY_ACCOUNT_TOKEN_FILE="$run/dispatch-listener-token" \
  DISPATCH_APP_CLIENT_ID="Iv1.$(openssl rand -hex 8)" DISPATCH_APP_PEM_B64="$pem_b64" \
  DISPATCH_GITHUB_API_BASE="http://127.0.0.1:$fake_port" \
  "$dispatch" >"$run/dispatch.log" 2>&1 &
pids+=($!)
for _ in $(seq 1 240); do
  curl -fsS "http://127.0.0.1:$dispatch_port/healthz" >/dev/null 2>&1 && break
  sleep 1
done
curl -fsS "http://127.0.0.1:$dispatch_port/healthz" >/dev/null || die "Dispatch never served (see $run/dispatch.log)"
# loadgen run's guard reads the listener's session list, which answers 503 while it refills after
# a start. The token goes to curl on standard input, so no process list shows it.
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
# The clone's heads are the rows intake's writer stores; a build that has the column
# attribution_complete gets it true, as that writer sets it.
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

# The hand-written copy record: the multiple and the one project's clone issues, all the replay
# and the head seed read of it.
jq -n --argjson m "$multiple" '{schema: 1, multiple: $m, project_spans: [{project: "E2E", issues: 10}]}' >"$run/copy.json"
# The results route alone, at 432,000 requests a day, with two live sessions, which loadgen run
# needs to register at the listener.
jq '.routes = [.routes[0] | .route = "/api/v1/issues/{key}/results" | .family = "other" | .requests_per_day = 432000
      | .requests_per_hour = ([range(24)] | map(18000)) | .statuses = {"2xx": 432000} | .not_modified_share = 0 | .conditional = false
      | .caller_kinds = {"user": 432000} | .peers.caller_kinds = {"user": {"requests": 432000, "callers": 7}}
      | .keys = [{"hole": "key", "top": [{"key": "E2E-1", "weight": 0.05}], "distinct": 10, "rest_weight": 0.95}] | .modeled = []]
    | .sockets = [] | .hours = ([range(24)] | map(18000)) | .totals.request_lines = 432000
    | .sessions.day = {"mean": 2, "peak": 2, "answers_polls_per_second": 0}
    | .sessions.hours = ([range(24)] | map({"mean": 2, "peak": 2, "answers_polls_per_second": 0}))' \
  "$here/testdata/mix/mix-fixture.json" >"$step/mix-2026-11-30.json" || die "could not write the mix"

"$loadgen" pr-heads -pg-file "$run/pg-url" -copy "$run/copy.json" -out "$run/seeded-heads.json" || die "loadgen pr-heads failed"
# The fake reads each repository's open and merged heads from the database at its start
# (-pg-file), and the heads were written after Dispatch first called it: start it again on its port
# now, before the replay's window, whose counts it reads at the window's start and end.
kill "$fake_pid" && wait "$fake_pid" 2>/dev/null || true
"$loadgen" github-fake -listen "127.0.0.1:$fake_port" -latency "$latency" -repos acme/widgets -pg-file "$run/pg-url" >>"$run/fake.log" 2>&1 &
fake_pid=$!
pids+=($!)
for _ in $(seq 1 30); do
  curl -fsS -o /dev/null "http://127.0.0.1:$fake_port/_githubfake/counts" 2>/dev/null && break
  sleep 1
done
curl -fsS -o /dev/null "http://127.0.0.1:$fake_port/_githubfake/counts" || die "the GitHub fake did not serve again on the database's heads (see $run/fake.log)"
if [ "$seed_intake" = true ]; then
  "$loadgen" ci-revisions-seed -nats "nats://127.0.0.1:$nats_port" -heads "$run/seeded-heads.json" \
    -dispatch "http://127.0.0.1:$dispatch_port" -replicas 1 -max-bytes 1073741824 -wait 5m -read-back 30 \
    -out "$run/ci-revisions-seed.json" || die "loadgen ci-revisions-seed failed"
fi

# The server serves /metrics on its own port, beside its API. Its one Dispatch process is this
# script's child, which nothing restarts, so the run names no pod_restarts part; it names the
# statements it reads, whose missing file the judge then finds unmeasured.
"$loadgen" scrape-processes -targets "127.0.0.1:$dispatch_port" -interval 5s -meta "$step/meta.json" -out "$step/envoy-processes.jsonl" >"$run/scrape.log" 2>&1 &
scrape=$!
"$loadgen" pg-statements -step "$step" -meta "$step/meta.json" -pg-file "$run/pg-url" >"$run/pg-statements.log" 2>&1 &
statements=$!
"$loadgen" run -source mix -name "results-load-$label" -events 0 -requests 0 -mix "$step/mix-2026-11-30.json" -copy "$run/copy.json" \
  -mix-hour day -rate-multiple "$rate" -session-multiple 1 -duration "$duration" -warmup 30s -grace 20s -rng-seed 1 -build-commit "$label" \
  -mix-change 'move 0.5 GET /api/v1/issues/{key}/results -> GET /api/v2/issues/{key}/checks' \
  -github-fake "http://127.0.0.1:$fake_port" \
  -allow-foreign -url "http://127.0.0.1:$dispatch_port" -listener "http://127.0.0.1:$listener_port" \
  -nats "nats://127.0.0.1:$nats_port" -nats-mon "http://127.0.0.1:$nats_mon" -pprof "http://127.0.0.1:$pprof_port" \
  -metrics "http://127.0.0.1:$dispatch_port" -pg-file "$run/pg-url" -token-file "$run/token" \
  -listener-token-file "$run/listener-token" -step-parts pg_statements -out "$step" >"$run/run.log" 2>&1
echo "results-load $label: loadgen run exited $? (see $run/run.log)"
kill -TERM "$statements"
sleep 12
kill -TERM "$scrape"
wait "$statements" "$scrape" 2>/dev/null
"$loadgen" judge-input -step "$step" -mix "$step/mix-2026-11-30.json" || die "loadgen judge-input failed"
"$loadgen" judge -step "$step" >"$run/judge.log" 2>&1
echo "results-load $label: loadgen judge exited $?"
jq -r '.measures[] | select(.id | test("^(results|github)\\.")) | [.id, (.value // "-"), .state, (.gated | tostring), (.reason // "")] | @tsv' "$step/report.json"
curl -fsS "http://127.0.0.1:$fake_port/_githubfake/counts" >"$run/fake-counts.json"
jq -c '.requests' "$run/fake-counts.json"
