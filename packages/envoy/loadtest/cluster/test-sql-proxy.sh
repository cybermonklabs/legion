# shellcheck shell=bash
# shellcheck disable=SC2154

sql_proxy_image=registry.example.com/cloud-sql-proxy:2.26.2-alpine@sha256:$(printf '5%.0s' {1..64})
readonly sql_proxy_image sql_proxy_args=(--sql-proxy-image "$sql_proxy_image" --sql-proxy-service-account example-proxy
  --sql-proxy-admin-address 192.0.2.8 --runner-compute-class example-class)

sql_proxy_pod() {
  doc_of "$1" "$2" "$3" | PATH=$real_path python3 -c 'import sys,yaml,json; print(json.dumps(yaml.safe_load(sys.stdin)["spec"]["template"]["spec"]))'
}

# The pod POD carries the sidecar of CPU CPUs and 4Gi on the instance CONNECTION, in production's form, behind nothing but
# the check of a server's embedder host.
sql_proxy_sidecar() {
  local what=$1 pod=$2 cpu=$3 connection=$4
  jq -e --arg i "$sql_proxy_image" --arg cpu "$cpu" --arg c "$connection" '
    .serviceAccountName == "example-proxy" and .automountServiceAccountToken == false and (has("priorityClassName") | not)
    and any(.hostAliases[]; . == {ip: "192.0.2.8", hostnames: ["sqladmin.googleapis.com"]})
    and ([.initContainers[].name] - ["embedder-host", "loadgen"] == ["cloud-sql-proxy"]) and (.initContainers[-1]
      | .name == "cloud-sql-proxy" and .image == $i and .restartPolicy == "Always"
      and (.args | sort) == (["--private-ip", "--structured-logs", "--address=127.0.0.1", "--port=5432", $c, "--health-check", "--http-address=0.0.0.0", "--http-port=9801"] | sort)
      and .startupProbe.httpGet == {path: "/startup", port: 9801}
      and .securityContext == {runAsNonRoot: true, allowPrivilegeEscalation: false, capabilities: {drop: ["ALL"]}}
      and .resources.requests == {cpu: $cpu, memory: "4Gi", "ephemeral-storage": "256Mi"} and .resources.limits == .resources.requests)' <<<"$pod" >/dev/null ||
    fail "$what does not carry production's Auth Proxy of $cpu CPUs on $connection: $(jq -c '{serviceAccountName, automountServiceAccountToken, hostAliases, initContainers}' <<<"$pod")"
}

sql_proxy_direct() {
  local what=$1 pod=$2
  jq -e --arg h "$scratch_addr" '([.initContainers[]?.name] - ["embedder-host", "loadgen"] == []) and (has("serviceAccountName") | not) and (tostring | contains("sslmode=disable") | not)
    and any(.containers[0].env[]; . == {name: "DSN_HOST", value: $h})' <<<"$pod" >/dev/null ||
    fail "$what does not connect directly: $(jq -c '{serviceAccountName, initContainers, env: [.containers[0].env[] | select(.name | startswith("DSN_"))]}' <<<"$pod")"
}

part_sql_proxy_refusals() {

local bad flags cmd
local -a rest
shape_setup
local -a shape_flags=("${pass_off[@]}" "${shape_base[@]}" --neighbour-profile "$nprofile")
calibrate_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-sql-proxy-refusals
for cmd in shape calibrate; do
  rest=("${shape_flags[@]}")
  [ "$cmd" = shape ] || rest=("${cal_core[@]}" --tier db-custom-32-212992 --no-trial)
  for bad in "--sql-proxy-image $sql_proxy_image --runner-compute-class c|come together, and --sql-proxy-service-account and --sql-proxy-admin-address are not given" \
    "--sql-proxy-service-account example-proxy --sql-proxy-admin-address 192.0.2.8|come together, and --sql-proxy-image is not given" \
    "--sql-proxy-cpu 4|--sql-proxy-cpu belongs to --sql-proxy-image" "--driver-sql-proxy-memory 4Gi|--driver-sql-proxy-memory belongs to --sql-proxy-image" \
    "${sql_proxy_args[*]/$sql_proxy_image/${sql_proxy_image/:2.26.2-alpine/}}|is not registry/repository:<version>@sha256:<digest>" \
    "${sql_proxy_args[*]/$sql_proxy_image/${sql_proxy_image%@*}}|is not registry/repository:<version>@sha256:<digest>" \
    "${sql_proxy_args[*]/192.0.2.8/sqladmin.googleapis.com}|--sql-proxy-admin-address 'sqladmin.googleapis.com' is not an IP address" \
    "${sql_proxy_args[*]/example-proxy/Example_Proxy}|--sql-proxy-service-account 'Example_Proxy' is not a ServiceAccount name" \
    "${sql_proxy_args[*]} --sql-proxy-cpu 500m|--sql-proxy-cpu '500m' is not a whole number of CPUs from 1 to 99" \
    "${sql_proxy_args[*]} --driver-sql-proxy-memory 4G|--driver-sql-proxy-memory '4G' is not a whole number of Gi" \
    "${sql_proxy_args[*]:0:6}|--runner-compute-class"; do
    read -r -a flags <<<"${bad%%|*}"
    run_cluster "$cmd" "${no_server_args[@]}" --dispatch-commit "$commit_ok" "${rest[@]}" "${flags[@]}"
    { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "$cmd took '${bad%%|*}': $(cat "$tmp/out")"
  done
  write_lock lt-20261201t000000-beef "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  run_cluster "$cmd" "${no_server_args[@]}" --dispatch-commit "$commit_ok" "${rest[@]}" "${sql_proxy_args[@]}" --sql-proxy-cpu 4 --sql-proxy-memory 8Gi --driver-sql-proxy-cpu 20 --driver-sql-proxy-memory 6Gi
  { ((RC != 0)) && grep -qF 'holds the lock of run lt-20261201t000000-beef' "$tmp/out"; } || fail "$cmd did not take a whole Auth Proxy with its sizes: $(cat "$tmp/out")"
  rm -f -- "$fake/lock.json"
done
no_create || fail "a refused run created something"
[ ! -s "$fake/scratch-sql-calls" ] || fail "a refused run ran the tool: $(cat "$fake/scratch-sql-calls")"
pass "shape and calibrate refuse, before anything is made, an Auth Proxy whose image, ServiceAccount or admin address is missing or malformed, an image that names no version or no digest, sizes with no proxy or that are no sizes, and the default compute class for the driving pod, which holds no proxy beside it"
}

part_sql_proxy_shape() {

local run_dir connection jobs role proxied
shape_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-sql-proxy-shape
connection=example-project:us-west1:$inst
FAKE_MIGRATE=carries FAKE_DRIVING_SAMPLED="dispatch-sql-proxy runner-sql-proxy" run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" --neighbour-profile "$nprofile" "${sql_proxy_args[@]}" --sql-proxy-cpu 4
((RC == 0)) || fail "shape through the Auth Proxy exited $RC: $(cat "$tmp/out")"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -name 'lt-*' -type d)

jobs=$(sql_proxy_pod Deployment dispatch "$fake/applied.yaml")
sql_proxy_sidecar "the replay's Dispatch" "$jobs" 4 "$connection"
embedder_waits "shape through the Auth Proxy" dispatch
jq -e --arg i "$inst" '[.containers[0].env[] | select(.name | startswith("DSN_")) | "\(.name)=\(.value // .valueFrom.secretKeyRef.name)"] | sort
    == ["DSN_HOST=127.0.0.1", "DSN_PASSWORD=\($i)-login", "DSN_PORT=5432", "DSN_USER=\($i)-login"]' <<<"$jobs" >/dev/null &&
  jq -e '.containers[0].args[0] | contains("sslmode=disable") and (contains("sslmode=require") | not)' <<<"$jobs" >/dev/null ||
  fail "Dispatch's DATABASE_URL is not the clone's login at the proxy: $(jq -c '.containers[0] | {args, env: [.env[] | select(.name | startswith("DSN_"))]}' <<<"$jobs")"
jobs=$(sql_proxy_pod Job runner "$fake/created.yaml")
sql_proxy_sidecar "the driving pod" "$jobs" 16 "$connection"
jq -e --arg h "$scratch_addr" 'any(.containers[0].env[]; . == {name: "DSN_HOST", value: $h}) and any(.containers[0].env[]; . == {name: "DSN_SSLMODE", value: "require"})' <<<"$jobs" >/dev/null ||
  fail "the driving pod's own login is not the direct one: $(jq -c '.containers[0].env' <<<"$jobs")"
sql_proxy_direct "the migrate step" "$(sql_proxy_pod Job migrate-dispatch "$fake/jobs.yaml")"

grep -qE '^neighbour-shape pg-url 600 700 postgres://[^@]+@127\.0\.0\.1:5432/dispatch\?sslmode=disable$' "$fake/runner-credentials" ||
  fail "the neighbour load does not go through the proxy: $(grep '^neighbour-shape pg-url' "$fake/runner-credentials" | sed 's|//[^@]*@|//LOGIN@|')"
grep -qE "^pg-shape pg-url 600 700 postgres://[^@]+@$scratch_addr:5432/dispatch\\?sslmode=require\$" "$fake/runner-credentials" ||
  fail "pg-statements does not connect directly: $(grep '^pg-shape pg-url' "$fake/runner-credentials" | sed 's|//[^@]*@|//LOGIN@|')"
[ "$(grep -cE -- '-check-target .* -proxy-address 127\.0\.0\.1:5432( sh)?$' "$fake/guard-runs")" = "$(grep -- '-check-target' "$fake/guard-runs" | grep -vc -- ' -max-worker-processes 8 sh$')" ] &&
  ! grep -q 'DSN_HOST=' "$fake/guard-runs" ||
  fail "the target guard does not hold the proxy to the direct address: $(cat "$fake/guard-runs")"
in_order "guard=$(kline '-proxy-address 127.0.0.1:5432')" "serves=$(kline 'scale deployment dispatch --replicas 1')" "neighbour=$(kline 'neighbour-drive -dsn-file')"
! grep -qE 'DSN_HOST=127|-proxy-address' "$fake/graph-runs" || fail "the graph wait goes through the proxy: $(cat "$fake/graph-runs")"
[[ $(kline 'loadgen server-network') ]] && ! awk '/# server-network$/ { on = 1 } on && /127\.0\.0\.1/ { found = 1 } on && /loadgen server-network/ { exit } END { exit !found }' "$fake/kubectl.log" ||
  fail "server-network goes through the proxy"
proxied='proxy postgres://LOGIN@127.0.0.1:5432/postgres?sslmode=disable'
[ "$(cat "$fake/round-trips" 2>/dev/null)" = "$proxied
$proxied" ] || fail "the round trip was not read twice through the proxy, as Dispatch's connections go: $(cat "$fake/round-trips" 2>/dev/null)"
in_order "graphs=$(kline '-out /work/steps/shape/graphs-warm.json')" "before=$(kline 'loadgen server-round-trip')" \
  "replay=$(kline 'run -source mix -allow-foreign -name shape ')" "neighbour=$(kline 'neighbour-drive -dsn-file')" "judged=$(kline '/work/loadgen judge-input ')" \
  "measured=$(awk '/job-files -step/ && /run-measured.json/ { print NR; exit }' "$fake/kubectl.log")" \
  "before-shipped=$(awk '/job-files -step/ && /round-trip-before.json/ { print NR; exit }' "$fake/kubectl.log")" "after=$(kline 'loadgen server-round-trip' last)" \
  "after-shipped=$(awk '/job-files -step/ && /round-trip-after.json/ { print NR; exit }' "$fake/kubectl.log")" "down=$(kline 'delete jobs -l dispatch-loadtest/run=' last)"
jq -e -s 'length == 2 and all(.[]; .route == "proxy" and .median_ms == 0.4123)' "$fake/runner/work/steps/shape/round-trip-before.json" "$fake/runner/work/steps/shape/round-trip-after.json" >/dev/null ||
  fail "the runner does not hold both readings of the round trip"
grep -qE -- 'judge-input .* -sql-proxy( |$)' "$fake/judge-input-runs" || fail "judge-input is not told that the run connects through the proxy: $(cat "$fake/judge-input-runs")"

jq -e --arg i "$sql_proxy_image" --arg c "$connection" '.sql_proxy == {image: $i, connection_name: $c, servers: {cpu: 4, memory: "4Gi"}, driver: {cpu: 16, memory: "4Gi"}}' \
  "$fake/runner/work/steps/shape/shape.json" >/dev/null ||
  fail "shape.json does not record the proxy: $(jq -c .sql_proxy "$fake/runner/work/steps/shape/shape.json")"
jq -e --slurpfile s "$fake/runner/work/steps/shape/shape.json" '.sql_proxy == $s[0].sql_proxy' "$fake/runner/work/steps/shape/run-measured.json" >/dev/null ||
  fail "run-measured.json, which the campaign judges the run by before its shape.json is written, does not record the proxy: $(cat "$fake/runner/work/steps/shape/run-measured.json")"
for role in dispatch runner; do
  grep -qE "exec ${role}[^ ]* -c cloud-sql-proxy -- sh -c while" "$fake/kubectl.log" || fail "the sampler does not read the $role pod's proxy: $(grep -c -- '-- sh -c while' "$fake/kubectl.log") samplers"
  jq -e -s --arg r "$role-sql-proxy" 'any(.[]; .role == $r and .container == "cloud-sql-proxy")' "$run_dir/cgroup.jsonl" >/dev/null ||
    fail "cgroup.jsonl holds no role $role-sql-proxy: $(jq -r .role "$run_dir/cgroup.jsonl" | sort | uniq -c)"
done
pass "a shape run given the Auth Proxy puts it beside each replay Dispatch and beside the driver, on the connection name of the clone it made and at each one's size, sends Dispatch and the neighbour load through it, keeps the guard, the migrate step, pg-statements, the graph wait and server-network direct, holds the driver's proxy to the direct address before Dispatch serves, reads the round trip through the driver's proxy before the neighbour load and the replay start and again once the run is over, ships each reading and tells the judge's input of the proxy, samples both proxies and records them in shape.json and, with the measured step, in run-measured.json"
}

part_sql_proxy_other_instance() {

shape_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-sql-proxy-other
FAKE_GUARD=other-instance run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" --neighbour-profile "$nprofile" "${sql_proxy_args[@]}"
((RC == 1)) && grep -qF 'started 2026-12-22T09:00:00.123456Z and the Auth Proxy at 127.0.0.1:5432 reaches one started 2026-12-22T08:00:00.654321Z' "$tmp/out" ||
  fail "a shape whose proxy reaches another instance exited $RC, or does not name both: $(cat "$tmp/out")"
! grep -qE '^(replay-mix|neighbour|pg)-' "$fake/runner-starts" 2>/dev/null && [ -z "$(kline 'scale deployment dispatch --replicas 1')" ] ||
  fail "a shape whose proxy reaches another instance sent it load"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "clone set delete" ] && [ ! -f "$fake/lock.json" ] ||
  fail "a shape whose proxy reaches another instance did not run down and delete its clone: $(scratch_verbs)"
pass "a driver's proxy that reaches another instance than the direct address stops the shape before Dispatch serves or a load is sent, naming both, and the run runs down and deletes its clone"
}

part_sql_proxy_calibrate() {

local up_args=("${no_server_args[@]}")
local connection cal_json
calibrate_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-sql-proxy-calibrate
connection=example-project:us-west1:$inst
run_cluster calibrate "${up_args[@]}" --dispatch-commit "$commit_ok" "${cal_core[@]}" --tier db-custom-32-212992 --no-trial "${sql_proxy_args[@]}" \
  --driver-sql-proxy-cpu 20
((RC == 0)) || fail "calibrate through the Auth Proxy exited $RC: $(cat "$tmp/out")"
sql_proxy_sidecar "calibrate's driving pod" "$(sql_proxy_pod Job runner "$fake/created.yaml")" 20 "$connection"
grep -A9 -- '^calibrate-whole ' "$fake/runner-starts" | grep -qxF 'DSN_HOST=127.0.0.1 DSN_PORT=5432 DSN_SSLMODE=disable' ||
  fail "calibrate's load does not go through the proxy: $(grep -A9 -- '^calibrate-whole ' "$fake/runner-starts")"
! grep -q 'DSN_HOST=' "$fake/neighbour-runs" || fail "the neighbour seed goes through the proxy: $(cat "$fake/neighbour-runs")"
grep -qF -- '-check-target -restore-create -target cloudsql' "$fake/guard-runs" && grep -qF -- '-proxy-address 127.0.0.1:5432' "$fake/guard-runs" ||
  fail "calibrate's target guard does not hold the proxy to the direct address: $(cat "$fake/guard-runs")"
grep -A9 -- '^calibrate-whole ' "$fake/runner-starts" | grep -qE -- 'neighbour-drive .* -sql-proxy( |$)' ||
  fail "calibrate does not record that the neighbour load uses the proxy"
test -f "$fake/runner/work/steps/calibrate/neighbour-cgroup.jsonl" ||
  fail "calibrate did not copy the proxy samples beside neighbour.json"
grep -qE '^calibrate [^ ]+ .*neighbour-cgroup.jsonl' "$fake/job-files-runs" ||
  fail "calibrate did not ship the proxy samples with the reading"
cal_json=$fake/runner/work/steps/calibrate/calibrate.json
jq -e --arg i "$sql_proxy_image" --arg c "$connection" '.sql_proxy == {image: $i, connection_name: $c, servers: {cpu: 12, memory: "4Gi"}, driver: {cpu: 20, memory: "4Gi"}}' "$cal_json" >/dev/null ||
  fail "calibrate.json does not record the proxy: $(jq -c .sql_proxy "$cal_json")"
unset FAKE_FAST_SLEEP
pass "calibrate given the Auth Proxy drives its hour through the proxy beside the driver, on the connection name of the instance it made, seeds the neighbour databases directly, holds the proxy to the direct address in its target guard and records both sizes in calibrate.json"
}
