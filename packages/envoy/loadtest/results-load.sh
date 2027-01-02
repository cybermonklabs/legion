#!/usr/bin/env bash
set -uo pipefail
results_load_help() {
  cat <<'EOF'
results-load.sh: the results check on one machine, against one Dispatch binary, with the copy's
rules read from a hand-written copy.json.

  results-load.sh --pg ADMIN_URL --bin DIR --dispatch BINARY --label NAME --out DIR
                  [--multiple M] [--duration D] [--rate-multiple R] [--latency sample|0]
                  [--pg-rtt D] [--rows DIR [--drop-facts]]
  results-load.sh -h | --help

ADMIN_URL is a Postgres URL with createdb rights (the stack's, `stack.sh start`); DIR holds
loadgen, nats-server, fixturebuckets, envoy-listener and dev-oidc-issuer (the stack's bin,
`stack.sh setup`). NAME, lower case, names the database and the run's build.

loadgen copy writes to a scratch copy alone, so this run reads a hand-written copy.json at
multiple M, which names the multiple, the one project's clone issues and the time of the copy's
sessions, all that the replay and loadgen pr-heads read of it:
  {"schema": 1, "multiple": 1, "project_spans": [{"project": "E2E", "issues": 10}],
   "census": {"live_sessions": {"copy": {"from": "...", "to": "...", "count": 1}}}}
The replay acts as each session that wrote an event in that time and as each person with an inbox,
so a session first writes a comment on E2E-1, and one person gets an inbox row.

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
fake's delay. --pg-rtt (default 0) puts loadgen proxy between Dispatch and Postgres, which adds D to
each database round trip.

With --rows, results_rows.sql makes the issues from DIR's issues.csv and checks.csv, M of them for
each line, and the reads go to the issues with a reads_results, by that weight. Dispatch writes one
Verification document of each form (a number of checks, of after-merge checks and of checks that
name CI), and SQL copies it. Dispatch then runs on nine CPUs. A database that this label, DIR and M
already made is used again. --drop-facts first deletes the CI rows of each hundredth issue, and the
next run with that label makes the rows again. A run that made its rows first reads one issue of
each form on both routes, and says how many answers were complete. Each run then prints, after the
judge's lines, the rows, the reads and their shares, the CPUs, the database's size and the share of
blocks from outside shared_buffers, the requests to GitHub by the reads and by the fake's count of
every caller, the heads whose CI is not whole, the facts no read could learn, the five statements
that took the most time, and each sampled plan that reads issues, events, artifacts,
artifact_versions, document_blocks or document_block_texts whole. The plans need a superuser's
ADMIN_URL and a server with logging_collector=on and jsonlog in log_destination. It exits 1 where a
part of the run failed or an answer to those first reads was not complete, and 2, after one line
"missed: ..." for each cause, where a route's p95 is over 300 ms, its p99 over 1 s or more than 1 in
1,000 of its answers 5xx, where a read sent a GitHub request, lacked a fact or met a CI head that is
not whole, or where the machine does not show that Dispatch has at most nine CPUs and PostgreSQL at
most 32.

From the repository root:
  LOADTEST_ROOT=<root> packages/envoy/loadtest/stack.sh setup
  LOADTEST_ROOT=<root> packages/envoy/loadtest/stack.sh start
  packages/envoy/loadtest/results-load.sh \
    --pg "postgres://postgres@127.0.0.1:$(jq .ports.postgres <root>/stack.json)/postgres?sslmode=disable" \
    --bin <root>/bin --dispatch <the Dispatch binary of the commit> --label head --out <dir>

On the cluster copy, cluster.sh's --github-fake and --github-fake-image run
the same parts beside a run at ten times, with loadgen run's
-mix-change 'move 0.5 GET /api/v1/issues/{key}/results -> GET /api/v2/issues/{key}/checks'
(cluster.sh --help).
EOF
}
here=$(cd "$(dirname "$0")" && pwd)
pg_admin="" bin="" dispatch="" label="" out="" multiple=1 duration=10m rate=2 latency=sample
pg_rtt=0 rows="" drop_facts=false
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
    --pg-rtt) pg_rtt=$2; shift 2 ;;
    --rows) rows=$2; shift 2 ;;
    --drop-facts) drop_facts=true; shift ;;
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
if [ -n "$rows" ]; then
  [ -r "$rows/issues.csv" ] && [ -r "$rows/checks.csv" ] || die "--rows '$rows' holds no issues.csv and checks.csv"
  for file in issues checks; do
    header=$(head -n1 "$rows/$file.csv")
    [[ ${header%$'\r'} =~ ^[a-z_]+(,[a-z_]+)*$ ]] || die "$rows/$file.csv does not start with a line of column names"
  done
elif [ "$drop_facts" = true ]; then
  die "--drop-facts needs --rows"
fi
for tool in loadgen nats-server fixturebuckets envoy-listener dev-oidc-issuer; do [ -x "$bin/$tool" ] || die "$bin/$tool is not an executable"; done
for tool in psql jq curl openssl ss taskset; do command -v "$tool" >/dev/null || die "$tool is not on PATH"; done
# Dispatch's migrations give the role a statement_timeout of 30 seconds in the database, which long statements over the rows pass.
psql() { PGOPTIONS='-c statement_timeout=0' command psql "$@"; }
loadgen=$bin/loadgen
mkdir -p "$out"
dir=$(cd "$out" && pwd)
rm -rf -- "${dir:?}/run" "$dir/step"
mkdir -p "$dir/run/home" "$dir/run/web" "$dir/run/nats" "$dir/step"
run=$dir/run step=$dir/step

read -r ephemeral_low _ </proc/sys/net/ipv4/ip_local_port_range
[ "$ephemeral_low" -gt 3024 ] || die "the ephemeral port range starts at $ephemeral_low, leaving no ports below it"
in_use() { for p in "$@"; do ss -Htln "sport = :$p" | grep -q . && return 0; done; return 1; }
while :; do
  base=$((1024 + RANDOM % (ephemeral_low - 1024 - 9)))
  in_use $base $((base + 1)) $((base + 2)) $((base + 3)) $((base + 4)) $((base + 5)) $((base + 6)) $((base + 7)) || break
done
dispatch_port=$base pprof_port=$((base + 2)) nats_port=$((base + 3)) nats_mon=$((base + 4))
fake_port=$((base + 5)) listener_port=$((base + 6)) proxy_port=$((base + 7))

db=results_load_$label
pg_url=$(jq -rn --arg u "$pg_admin" --arg d "$db" '$u | sub("/[^/?]*(?<q>\\?.*)?$"; "/" + $d + (.q // ""))')
made="" reused=false
if [ -n "$rows" ]; then
  made="$multiple $(cat "$rows/issues.csv" "$rows/checks.csv" "$here/results_rows.sql" | sha256sum | cut -d' ' -f1)"
  [ "$(psql "$pg_url" -qAtc 'select made from load_rows.held' 2>/dev/null)" != "$made" ] || reused=true
fi
[ "$reused" = true ] || psql "$pg_admin" -qAtc "drop database if exists $db" -c "create database $db" || die "could not make database $db"
umask 077
printf '%s\n' "$pg_url" >"$run/pg-url"
dispatch_pg_url=$pg_url
[ "$pg_rtt" = 0 ] || dispatch_pg_url=$(jq -rn --arg u "$pg_url" --arg p "$proxy_port" '$u | sub("(?<user>//([^/@]*@)?)[^/]*"; .user + "127.0.0.1:" + $p)')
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
if [ "$pg_rtt" != 0 ]; then
  pg_target=$(jq -rn --arg u "$pg_url" '$u | capture("//([^/@]*@)?(?<host>[^/]*)").host | if test(":[0-9]+$") then . else . + ":5432" end')
  "$loadgen" proxy -listen "127.0.0.1:$proxy_port" -target "$pg_target" -rtt "$pg_rtt" >"$run/proxy.log" 2>&1 &
  pids+=($!)
fi
app_client_id="Iv1.$(openssl rand -hex 8)"
dispatch_cpus=""
[ -z "$rows" ] || dispatch_cpus=$(taskset -cp $$ | sed 's/.*: //' | tr , '\n' |
  awk -F- '{ for (cpu = $1; cpu <= ($2 == "" ? $1 : $2); cpu++) print cpu }' | tail -n 9 | paste -sd,)
start_dispatch() {
  ${dispatch_cpus:+taskset -c "$dispatch_cpus"} env -i PATH="$PATH" HOME="$run/home" XDG_CONFIG_HOME="$run/home" XDG_DATA_HOME="$run/home" \
  DATABASE_URL="$dispatch_pg_url" DISPATCH_AGENT_TOKEN="$(cat "$run/token")" \
  DISPATCH_IDENTITY=header:X-Dispatch-User DISPATCH_IDENTITY_HEADER_TRUSTED=1 \
  DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_PORT="$dispatch_port" DISPATCH_SERVER_URL="http://127.0.0.1:$dispatch_port" \
  DISPATCH_WEB_DIST="$run/web" DISPATCH_PPROF_PORT="$pprof_port" \
  NATS_URLS="nats://127.0.0.1:$nats_port" ENVOY_URL="http://127.0.0.1:$listener_port" \
  ENVOY_TOKEN="$(cat "$run/listener-token")" ENVOY_ACCOUNT_TOKEN_FILE="$run/dispatch-listener-token" \
  DISPATCH_APP_CLIENT_ID="$app_client_id" DISPATCH_APP_PEM_B64="$pem_b64" \
  DISPATCH_GITHUB_API_BASE="http://127.0.0.1:$fake_port" \
  "$dispatch" >>"$run/dispatch.log" 2>&1 &
  dispatch_pid=$!
  pids+=($!)
  for _ in $(seq 1 ${rows:+1}240); do
    curl -fsS "http://127.0.0.1:$dispatch_port/healthz" >/dev/null 2>&1 && return
    kill -0 "$dispatch_pid" 2>/dev/null || break
    sleep 1
  done
  tail -n 20 "$run/dispatch.log" >&2
  die "Dispatch never served (see $run/dispatch.log)"
}
[ "$reused" = true ] || start_dispatch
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
psql "$pg_url" -v ON_ERROR_STOP=1 -qAt -c "set client_min_messages = warning" -f "$here/commit-trigger.sql" || die "could not install commit-trigger.sql in $db"

call() { curl -fsS -X "$1" "http://127.0.0.1:$dispatch_port$2" -H 'X-Dispatch-User: alice' -H 'Content-Type: application/json' -d "$3"; }
serve_heads() {
  kill "$fake_pid" && wait "$fake_pid" 2>/dev/null || true
  "$loadgen" github-fake -listen "127.0.0.1:$fake_port" -latency "$latency" -repos acme/widgets -pg-file "$run/pg-url" >>"$run/fake.log" 2>&1 &
  fake_pid=$!
  pids+=($!)
  for _ in $(seq 1 ${rows:+3}30); do
    curl -fsS -o /dev/null "http://127.0.0.1:$fake_port/_githubfake/counts" 2>/dev/null && break
    sleep 1
  done
  curl -fsS -o /dev/null "http://127.0.0.1:$fake_port/_githubfake/counts" || die "the GitHub fake did not serve again on the database's heads (see $run/fake.log)"
}
rows_sql() { psql "$pg_url" -qAt -v step="$1" -v multiple="$multiple" -f "$here/results_rows.sql"; }
write_form() {
  local key edits
  key=$(call POST /api/v1/issues "$(jq -nc --arg t "Form $1" '{project: "E2E", title: $t, force: true}')" | jq -r .key) &&
    call POST "/api/v1/issues/$key/artifacts" "@$run/forms/$1.json" >/dev/null || return 1
  for edits in 0 1 2; do
    call POST "/api/v1/issues/$key/artifacts/verification.md/edits" \
      "$(jq -nc --argjson n "$edits" '{ops: [{op: "replace", find: "had \($n) edits", with: "had \($n + 1) edits"}]}')" >/dev/null || return 1
  done
}
make_rows() {
  local file form body started=$SECONDS owed
  psql "$pg_url" -v ON_ERROR_STOP=1 -qAtc "create schema load_rows" || return 1
  for file in issues checks; do
    psql "$pg_url" -v ON_ERROR_STOP=1 -qAtc "create table load_rows.$file ($(head -n1 "$rows/$file.csv" | sed 's/,/ numeric, /g') numeric)" \
      -c "\\copy load_rows.$file from pstdin csv header" <"$rows/$file.csv" || return 1
  done
  rows_sql forms || return 1
  mkdir "$run/forms"
  while read -r form body; do printf '%s' "$body" >"$run/forms/$form.json"; done < <(psql "$pg_url" -qAt -F ' ' \
    -c "select form, json_build_object('name', 'verification.md', 'content', markdown) from load_rows.form_documents")
  export -f call write_form
  export dispatch_port run
  ls "$run/forms" | sed 's/\.json$//' | xargs -P 8 -I '{}' bash -c 'write_form {} || { echo "form {} was not written" >&2; exit 255; }' || return 1
  for _ in $(seq 1 300); do
    owed=$(psql "$pg_url" -qAtc "select count(*) from document_block_versions where version is null or windows_owed_at is not null or store_owed_at is not null") || return 1
    [ "$owed" != 0 ] || break
    sleep 1
  done
  [ "$owed" = 0 ] || { echo "$owed form documents still have no block index" >&2; return 1; }
  kill "$dispatch_pid" && wait "$dispatch_pid" 2>/dev/null
  psql "$pg_url" -v ON_ERROR_STOP=1 -qAtc "update load_rows.forms f set issue_key = i.key, artifact_id = a.id
    from issues i join artifacts a on a.issue_key = i.key and a.role = 'verification' where i.title = 'Form ' || f.form" || return 1
  echo "results-load $label: Dispatch wrote $(ls "$run/forms" | wc -l) forms in $((SECONDS - started)) s"
  started=$SECONDS
  rows_sql rows || return 1
  psql "$pg_url" -v ON_ERROR_STOP=1 -qAtc "create table load_rows.held as select '$made'::text as made" || return 1
  echo "results-load $label: SQL made the rows in $((SECONDS - started)) s; the database holds $(psql "$pg_url" -qAtc "select pg_size_pretty(pg_database_size(current_database()))")"
}
read_forms() {
  local key checks results route page pages answer whole=0
  partial=0
  while read -r key checks results; do
    for route in "v1/issues/$key/results" "v2/issues/$key/checks"; do
      pages=("")
      [ "${route%%/*}" = v1 ] || mapfile -t pages < <(seq -f '?limit=200&offset=%g' 0 200 "$checks")
      answer=$(for page in "${pages[@]}"; do curl -fsS "http://127.0.0.1:$dispatch_port/api/$route$page" -H 'X-Dispatch-User: alice'; done |
        jq -rs '[.[] | (.checks // .items)[]] | "\(length) \([.[].results[] | select(.role != "ci")] | length)"')
      if [ "$answer" = "$checks $results" ]; then whole=$((whole + 1)); continue; fi
      partial=$((partial + 1))
      [ "$partial" -gt 5 ] || echo "results-load $label: $route answered '$answer', not $checks checks and $results results"
    done
  done < <(psql "$pg_url" -qAt -F ' ' -c "select m.key, f.checks, coalesce(p.results, 0)
    from (select distinct on (form) form, key, issue_number from load_rows.made order by form, results desc, number) m join load_rows.forms f using (form)
    left join (select issue_number, sum(results) as results from load_rows.placed where place is not null group by issue_number) p using (issue_number)
    order by m.form")
  echo "results-load $label: $whole reads of an issue of each form gave every check and result, $partial did not; $(grep -c 'could not learn a fact' "$run/dispatch.log") lines of a fact that a read could not learn"
}
if [ "$reused" = false ]; then
  call POST /api/v1/projects '{"key":"E2E","name":"Results load"}' >/dev/null || die "could not make project E2E"
fi
if [ -n "$rows" ]; then
  [ "$reused" = true ] || make_rows || die "could not make the rows"
  if [ "$drop_facts" = true ]; then
    psql "$pg_url" -v ON_ERROR_STOP=1 -qAtc "drop table load_rows.held" && rows_sql drop-facts || die "could not drop the facts of each hundredth issue"
  fi
  psql "$pg_url" -v ON_ERROR_STOP=1 -qAtc "alter database $db set session_preload_libraries = 'auto_explain'" \
    -c "alter database $db set auto_explain.log_min_duration = 0" -c "alter database $db set auto_explain.sample_rate = 0.01" \
    -c "alter database $db set auto_explain.log_format = 'json'" || die "could not set auto_explain on $db"
  serve_heads
  start_dispatch
  if [ "$reused" = true ]; then partial=0; else read_forms; fi
else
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
fi

printf 'Authorization: Bearer %s' "$(cat "$run/token")" |
  curl -sS --fail-with-body -X POST "http://127.0.0.1:$dispatch_port/api/v1/issues/E2E-1/comments" -H @- -H 'Content-Type: application/json' \
    -d '{"body": "The load run starts.", "actor": {"kind": "session", "id": "00000000-0000-4000-8000-000000000001"}}' >"$run/comment.json" ||
  die "a session could not write a comment: $(cat "$run/comment.json")"
psql "$pg_url" -v ON_ERROR_STOP=1 -qAtc "insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through)
  values ('alice', '00000000-0000-4000-8000-000000000002', 'comment', 'E2E', 'E2E-1', now()) on conflict do nothing" || die "could not give alice an inbox"
callers=$(psql "$pg_url" -qAtc "select json_build_object('from', min(created_at), 'to', max(created_at) + interval '1 second', 'count', count(distinct actor->>'id'))
  from events where actor->>'kind' = 'session'")
jq -n --argjson m "$([ -n "$rows" ] && echo 1 || echo "$multiple")" --argjson n "$([ -n "$rows" ] && psql "$pg_url" -qAtc "select max(number) from issues" || echo 10)" \
  --argjson callers "$callers" \
  '{schema: 1, multiple: $m, project_spans: [{project: "E2E", issues: $n}], census: {live_sessions: {copy: $callers}}}' >"$run/copy.json"
echo '[{"hole": "key", "top": [{"key": "E2E-1", "weight": 0.05}], "distinct": 10, "rest_weight": 0.95}]' >"$run/keys.json"
[ -z "$rows" ] || psql "$pg_url" -qAtc "select json_build_array(json_build_object('hole', 'key', 'distinct', count(*), 'rest_weight', 0,
    'top', json_agg(json_build_object('key', key, 'weight', reads / total) order by number)))
  from load_rows.made, (select sum(reads)::float8 as total from load_rows.made) t where reads > 0" >"$run/keys.json"
jq --arg caller "$([ -n "$rows" ] && echo shared-token || echo user)" --slurpfile keys "$run/keys.json" '.routes = [.routes[0] | .route = "/api/v1/issues/{key}/results" | .family = "other" | .requests_per_day = 432000
      | .requests_per_hour = ([range(24)] | map(18000)) | .statuses = {"2xx": 432000} | .not_modified_share = 0 | .conditional = false
      | .caller_kinds = {($caller): 432000} | .peers.caller_kinds = {($caller): {"requests": 432000, "callers": 7}}
      | .keys = $keys[0] | .modeled = []]
    | .sockets = [] | .hours = ([range(24)] | map(18000)) | .totals.request_lines = 432000
    | .sessions.day = {"mean": 2, "peak": 2, "answers_polls_per_second": 0}
    | .sessions.hours = ([range(24)] | map({"mean": 2, "peak": 2, "answers_polls_per_second": 0}))' \
  "$here/testdata/mix/mix-fixture.json" >"$step/mix-2026-11-30.json" || die "could not write the mix"

if [ -z "$rows" ]; then
  "$loadgen" pr-heads -pg-file "$run/pg-url" -copy "$run/copy.json" -out "$run/seeded-heads.json" || die "loadgen pr-heads failed"
  serve_heads
fi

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
run_code=$?
echo "results-load $label: loadgen run exited $run_code (see $run/run.log)"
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
[ "$run_code" = 0 ] || die "loadgen run failed"
[ -n "$rows" ] || exit 0
echo "results-load $label: a database round trip has $pg_rtt added to it"
rows_sql counts
count_cpus() { tr , '\n' <<<"$1" | awk -F- 'NF { n += ($2 == "" ? $1 : $2) - $1 + 1 } END { print n + 0 }'; }
allowed=$(taskset -cp "$dispatch_pid" | sed 's/.*: //')
IFS='|' read -r quota cpuset memory kernel < <(psql "$pg_url" -qAtc "select translate(concat_ws('|', coalesce(pg_read_file('/sys/fs/cgroup/cpu.max', true), 'none'),
  coalesce(pg_read_file('/sys/fs/cgroup/cpuset.cpus.effective', true), 'none'), coalesce(pg_read_file('/sys/fs/cgroup/memory.max', true), 'none'),
  coalesce(pg_read_file('/proc/version', true), 'none')), E'\\n', '')")
pg_cpus=$([[ $quota =~ ^([0-9]+)\ ([0-9]+)$ ]] && awk -v q="${BASH_REMATCH[1]}" -v p="${BASH_REMATCH[2]}" 'BEGIN { print q / p }')
[[ ! $cpuset =~ ^[0-9] ]] || pg_cpus=$(printf '%s\n' $pg_cpus "$(count_cpus "$cpuset")" | sort -g | head -n 1)
machine="machine: Dispatch may use $(count_cpus "$allowed") CPUs ($allowed); PostgreSQL may use ${pg_cpus:-an unknown number of} CPUs (its cgroup's cpu.max: $quota; its CPU set: $cpuset)"
[[ "$kernel $(cat /proc/version)" != *gVisor* ]] || machine+=$'\nmissed: this kernel is gVisor, which holds no process to its CPUs and shows no limit of a container'
[ "$(count_cpus "$allowed")" -le 9 ] || machine+=$'\nmissed: Dispatch may use more than 9 CPUs'
awk -v n="${pg_cpus:-33}" 'BEGIN { exit n > 32 }' || machine+=$'\nmissed: PostgreSQL has no CPU limit of 32 or less that its cgroup shows'
grep -E '"dispatch: request"|could not learn a fact' "$run/dispatch.log" >"$run/reads.log"
psql "$pg_url" -v ON_ERROR_STOP=1 -qAtc "drop table if exists load_rows.log" -c "create table load_rows.log (line text)" \
  -c "\\copy load_rows.log from pstdin with (format csv, delimiter E'\\x01', quote E'\\x02')" <"$run/reads.log" || die "could not read the request log into $db"
report=$(psql "$pg_url" -qAt -v step=report -v multiple="$multiple" -v window_start="$(jq -r .window_start "$step/meta.json")" \
  -v window_end="$(jq -r .window_end "$step/meta.json")" -f "$here/results_rows.sql") || die "could not report the reads"
report="$machine"$'\n'"$report"
printf '%s\n' "$report"
[[ ! $memory =~ ^[0-9]+$ ]] || memory="$((memory >> 20)) MiB"
database=$(psql "$pg_url" -qAtc "select format('database: %s MiB; PostgreSQL has shared_buffers of %s and a memory limit of ', pg_database_size(current_database()) >> 20, current_setting('shared_buffers'))")"${memory:-unknown} (its cgroup's memory.max)"
jq -r --arg database "$database" 'def outside(read; hit): "\(read * 1000 / ([read + hit, 1] | max) | round / 10)% of \(read + hit) blocks from outside shared_buffers (the page cache or the disk)";
  def blocks(f): (map({key: (.queryid | tostring), value: f}) | from_entries);
  (.statements_start | [blocks(.shared_blks_read), blocks(.shared_blks_hit)]) as [$read, $hit]
  | "\($database); the window'"'"'s statements took \(outside([.statements_end[] | .shared_blks_read - ($read[.queryid | tostring] // 0)] | add // 0; [.statements_end[] | .shared_blks_hit - ($hit[.queryid | tostring] // 0)] | add // 0))",
  (.statements[:5][] | "statements: \(.total_exec_time_increase | round) ms in \(.calls_increase) calls, \(.total_exec_time_increase * 1000 / ([.calls_increase, 1] | max) | round / 1000) ms each, \(.rows_increase) rows, \(outside(.shared_blks_read_increase; .shared_blks_hit_increase)): \(.query | gsub("\\s+"; " ") | .[:400])"),
  "whole CI reads asked for since the database was made: \([.statements_end[] | select(.query | contains("set ci_read_whole_sha = v.sha")) | .calls] | add // 0) statements"' "$step/pg-statements.json"
jq -r 'def sums: .requests | map_values(add // 0);
  if .from and .to then (.from | sums) as $from | (.to | sums | to_entries | map(.value -= ($from[.key] // 0)) | map(select(.value > 0))) as $added
    | "github fake: \($added | map(.value) | add // 0) requests of any caller in the window", ($added[] | "github fake: \(.value) \(.key)")
  else "github fake: no count of the window: \(.error)" end' "$step/github-fake.json"
[ "$partial" = 0 ] || die "$partial reads of an issue of each form were not complete"
! grep -q '^missed: ' <<<"$report" || exit 2
