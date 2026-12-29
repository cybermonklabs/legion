# shellcheck shell=bash
# shellcheck disable=SC2154

readonly fleet_flags=(--dispatch-replicas 3 --dispatch-cpu 9 --dispatch-memory 24Gi) fleet_pod_names=(dispatch-a1 dispatch-a2 dispatch-a3)

fleet_pods() {
  local f
  after_hour_ready_pods
  for f in pods.json pods.role.dispatch.json; do
    jq '.items |= [.[] | if .metadata.labels["dispatch-loadtest/role"] == "dispatch" then
        range(1; 4) as $i | .metadata.name = "dispatch-a\($i)" | .metadata.uid = "00000000-0000-4000-8000-00000000000\($i)" | .status.podIP = "10.0.0.\($i)"
      else . end]' "$fake/$f" >"$fake/$f.new" && mv -- "$fake/$f.new" "$fake/$f"
  done
}

part_fleet_up() {

local api bad flags one three
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-fleet-up
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${fleet_flags[@]}"
((RC == 0)) || fail "up of three servers exited $RC: $(cat "$tmp/out")"
jq -e '.layout == "all" and .deployments == [{name: "dispatch", roles: ["all"], replicas: 3, cpu: "9", memory: "24Gi", pools: {}}]' \
  "$LOADTEST_CLUSTER_ROOT"/lt-*/state.json >/dev/null || fail "state.json does not keep the three servers: $(jq -c '{layout, deployments}' "$LOADTEST_CLUSTER_ROOT"/lt-*/state.json)"
api=$(doc_of Deployment dispatch)
for want in '              cpu: "9"' '              memory: 24Gi'; do
  [ "$(grep -cxF -- "$want" <<<"$api")" = 2 ] || fail "the Deployment dispatch does not ask for and limit each server at '$want': $api"
done
! grep -q 'DISPATCH_ROLES' <<<"$api" || fail "three servers of every role are given a DISPATCH_ROLES"
sql_proxy_pod Deployment dispatch "$fake/applied.yaml" | jq -e --arg run "$(jq -r .data.run "$fake/lock.json")" '
  {matchLabels: {"dispatch-loadtest/run": $run, "dispatch-loadtest/deployment": "dispatch"}} as $own
  | .affinity == {podAntiAffinity: {requiredDuringSchedulingIgnoredDuringExecution: [{topologyKey: "kubernetes.io/hostname", labelSelector: $own}]}}
    and .topologySpreadConstraints == [{topologyKey: "topology.kubernetes.io/zone", maxSkew: 1, minDomains: 2, whenUnsatisfiable: "DoNotSchedule", labelSelector: $own}]' >/dev/null ||
  fail "the three servers are not each on a node of its own and spread over zones as production's are: $(sql_proxy_pod Deployment dispatch "$fake/applied.yaml" | jq -c '{affinity, topologySpreadConstraints}')"
selects "$(doc_of Service dispatch)" "$api" || fail "Service dispatch does not select the three servers"
grep -q -- 'scale deployment dispatch --replicas 3' "$fake/kubectl.log" || fail "up did not start three servers: $(grep 'scale deployment' "$fake/kubectl.log")"
run_cluster replay-prepare --namespace "$ns" --manifest "$seeded"
{ ((RC != 0)) && grep -qF 'has 3 Dispatch servers, and replay-prepare starts one' "$tmp/out"; } || fail "replay-prepare took a copy of three servers: $(cat "$tmp/out")"
run_cluster step --namespace "$ns" smoke 1
{ ((RC != 0)) && grep -qF "step smoke: run $(jq -r .data.run "$fake/lock.json") has 3 Dispatch servers, and a step's cgroup.json takes the samples" "$tmp/out"; } ||
  fail "step ran on three servers, whose CPU its cgroup.json does not add up: $(cat "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after up of three servers exited $RC: $(cat "$tmp/out")"

for bad in "--dispatch-replicas 0|--dispatch-replicas '0' is not a whole number from 1 to 99" "--dispatch-cpu 0|--dispatch-cpu '0' is not whole cores" \
  "--layout split --dispatch-replicas 3|--dispatch-replicas is only for --layout all" "--layout split --dispatch-cpu 9|--dispatch-cpu is only for --layout all"; do
  reset_fake
  read -r -a flags <<<"${bad%%|*}"
  run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "up took ${bad%%|*}: $(cat "$tmp/out")"
  no_create || fail "up created something before refusing ${bad%%|*}"
done

flags=(shape --print-requests --namespace "$ns" --warmup 30m --duration 2m --rate-multiple 10 "${sql_proxy_args[@]}" --sql-proxy-cpu 3 --dispatch-cpu 9 --dispatch-memory 24Gi)
one=$(bash "$cluster" "${flags[@]}" 2>"$tmp/out") || fail "shape --print-requests of one server failed: $(cat "$tmp/out")"
three=$(bash "$cluster" "${flags[@]}" --dispatch-replicas 3 2>"$tmp/out") || fail "shape --print-requests of three servers failed: $(cat "$tmp/out")"
jq -ne --argjson a "$one" --argjson b "$three" '($b["requests.cpu"] - $a["requests.cpu"] - 24.1 | fabs) < 0.001 and $b.pods - $a.pods == 2
  and ($b["requests.memory"] - $a["requests.memory"]) / 1073741824 == 2 * (24 + 4 + 0.0625)' >/dev/null ||
  fail "two more servers of 9 CPUs and 24Gi, each with a proxy of 3 CPUs and 4Gi, are not in what the run asks of the quota: one $one, three $three"
pass "up --dispatch-replicas 3 --dispatch-cpu 9 --dispatch-memory 24Gi renders and starts three servers of every role behind Service dispatch, each on a node of its own and spread over zones as production's are, keeps them in state.json and gives none a role; replay-prepare and step refuse them; --layout split and a malformed count or size are refused before anything is made; shape --print-requests counts each server and its proxy"
}

part_fleet_roles() {

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-fleet-roles
FAKE_NO_ROLES=1 run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --layout split --api-replicas 3 --worker-replicas 2
{ ((RC != 0)) && grep -qF 'lists no DISPATCH_ROLES in its envoy-dispatch settings' "$tmp/out"; } || fail "up split a build that has no roles (exit $RC): $(cat "$tmp/out")"
{ [ -z "$(doc_of Deployment dispatch)$(doc_of Deployment dispatch-worker)" ] && ! grep -qE 'scale deployment dispatch(-worker)? --replicas [1-9]' "$fake/kubectl.log"; } ||
  fail "up rendered or started a server of a build that has no roles"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the refused split exited $RC: $(cat "$tmp/out")"
pass "up --layout split stops before a server is rendered on a build whose envoy-dispatch settings list no DISPATCH_ROLES, whose servers would each run every role"
}

part_fleet_samples() {

# shellcheck disable=SC2030,SC2031 # cluster.sh's run state stays in this part's subshell
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  NS=$ns
  LOADTEST_CLUSTER_ROOT=$tmp/root-fleet-samples
  # shellcheck disable=SC2034 # set_run, which cluster.sh defines, reads it
  CLUSTER_ROOT=$LOADTEST_CLUSTER_ROOT
  set_run lt-20261028t120000-abcd
  mkdir -p "$RUN_DIR/tmp"
  write_pods 0
  fleet_pods
  out=$RUN_DIR/cgroup.jsonl loops=()
  for role in dispatch dispatch-sql-proxy; do
    FAKE_SAMPLE=1 sample_dispatch_loop "$role" "$out" &
    loops+=("$!")
  done
  # shellcheck disable=SC2329 # wait_for calls it by name
  sampled() { [ "$(jq -r 'select(.error == "") | "\(.role) \(.pod)"' "$out" 2>/dev/null | sort -u | wc -l)" -ge 6 ]; }
  wait_for "a good sample of each of the three servers and of the proxy beside each in $out" sampled
  kill "${loops[@]}" 2>/dev/null || true
  [ "$(jq -r 'select(.error == "") | "\(.role) \(.pod) \(.container)"' "$out" | sort -u)" = "$(printf '%s\n' \
    'dispatch dispatch-a1 envoy-dispatch' 'dispatch dispatch-a2 envoy-dispatch' 'dispatch dispatch-a3 envoy-dispatch' \
    'dispatch-sql-proxy dispatch-a1 cloud-sql-proxy' 'dispatch-sql-proxy dispatch-a2 cloud-sql-proxy' 'dispatch-sql-proxy dispatch-a3 cloud-sql-proxy')" ] ||
    fail "the sampler does not read each server and the proxy beside it: $(jq -c 'select(.error == "")' "$out" | sort -u)"
)
pass "the sampler streams each of three servers and the Auth Proxy beside each"
}

part_fleet_shape() {

local run_dir pod started up stopped again last
shape_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-fleet-shape
fleet_pods
run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" --drop-neighbours "${fleet_flags[@]}" --after-hour-bound 20m
((RC == 0)) || fail "shape on three servers exited $RC: $(cat "$tmp/out")"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -name 'lt-*' -type d)
up=$(kline 'scale deployment dispatch --replicas 3')
stopped=$(kline_after "$up" 'scale deployment dispatch --replicas 0')
started=$(kline '/work/loadgen after-hour ')
again=$(kline_after "$started" 'scale deployment dispatch --replicas 3')
last=$(kline_after "$again" 'scale deployment dispatch --replicas 0')
in_order "up=$up" "replay=$(kline 'run -source mix -allow-foreign -name shape ')" "stopped=$stopped" "judged=$(kline '/work/loadgen judge-input ')" \
  "after-hour=$started" "again=$again" "last=$last" "down=$(kline 'delete jobs -l dispatch-loadtest/run=' last)"
! grep -qE 'scale deployment dispatch --replicas [124-9]' "$fake/kubectl.log" || fail "a step started another count of servers: $(grep 'scale deployment dispatch ' "$fake/kubectl.log")"
for pod in "${fleet_pod_names[@]}"; do
  [[ $(kline "/work/steps/shape/final-metrics-$pod.log") ]] || fail "$pod's log did not reach the runner's step directory"
  [ -e "$run_dir/steps/shape/after-$pod.log" ] || fail "the log of $pod, which item 2 started, was not followed"
done
jq -e '[.[].pod] == ["dispatch-a1", "dispatch-a2", "dispatch-a3"] and [.[].address] == ["10.0.0.1:8766", "10.0.0.2:8766", "10.0.0.3:8766"]' "$run_dir/steps/shape/pods.json" >/dev/null ||
  fail "pods.json, by which the scrapes name their pods, does not hold the three: $(cat "$run_dir/steps/shape/pods.json")"
jq -e '.layout == "all" and [.deployments[] | {name, replicas, cpu, memory}] == [{name: "dispatch", replicas: 3, cpu: "9", memory: "24Gi"}]
  and [.pods[].pod] == ["dispatch-a1", "dispatch-a2", "dispatch-a3"]' "$run_dir/steps/shape/layout.json" >/dev/null ||
  fail "layout.json does not give the three servers: $(cat "$run_dir/steps/shape/layout.json")"
jq -e 'all(.[]; [.pods[].pod] == ["dispatch-a1", "dispatch-a2", "dispatch-a3"]) and [.[].name] == ["hour", "drain", "after_hour"]' "$fake/kept-periods.json" >/dev/null ||
  fail "item 4's periods do not hold the three servers: $(cat "$fake/kept-periods.json" 2>/dev/null)"
pass "a shape run on three servers starts the three, stops them all after the measured step and starts and stops the three again for item 2; it follows each one's log in both and names the three in pods.json, layout.json and item 4's periods"
}

readonly serving_mark='/work/loadgen copy-fills -mark-serving'

image_migrated_setup() {
  replay_mix_setup "$1"
  jq '.copy_image_migrated = true' "$run_dir/state.json" >"$run_dir/state.new" && mv -- "$run_dir/state.new" "$run_dir/state.json"
}

part_fleet_marked() {

local sha_a=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa sha_b=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
local dep_a=dispatch-aaaaaaaaaaaa dep_b=dispatch-bbbbbbbbbbbb started named problems=""
export FAKE_MIGRATE_IMAGE
FAKE_MIGRATE_IMAGE=$(image_digest_of "$sha_a")
image_migrated_setup "$tmp/root-fleet-marked"
run_cluster replay-mix --namespace "$ns" fm --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --fleet "$sha_a:1,$sha_b:2"
((RC == 0)) || fail "replay-mix --fleet on an image-migrated copy exited $RC: $(cat "$tmp/out")"
started=$(awk -v b="$(rline 'scale deployment dispatch --replicas 0')" -v m="$serving_mark" 'NR <= b { next } /run -source mix/ { exit } index($0, m) { print "mark" }
  match($0, /scale deployment dispatch-[0-9a-f]+ --replicas [0-9]+/) { print substr($0, RSTART + 17, RLENGTH - 17) }' "$fake/kubectl.log")
[ "$started" = "$(printf '%s\n' mark "$dep_a --replicas 1" mark "$dep_b --replicas 2")" ] ||
  problems+="--fleet did not mark the copy and start a build, for each of its two builds in order, but: ${started//$'\n'/, }"$'\n'
named=$(sed -n 's/^.*--fleet: build \(dispatch-[0-9a-f]*\) is the image .* at \([0-9]*\) replica(s)$/\1 \2/p' "$tmp/out")
[ "$named" = "$dep_a 1"$'\n'"$dep_b 2" ] || problems+="--fleet did not name its two builds in order, but: ${named//$'\n'/, }"$'\n'
[ -z "$problems" ] || fail "${problems%$'\n'}"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix --fleet on an image-migrated copy exited $RC: $(cat "$tmp/out")"
pass "on an image-migrated copy, whose mark before a server starts is a kubectl exec -i that reads its input to the end, replay-mix --fleet marks, starts and names each of its two builds in order"
}

part_rollout_marked() {

local arms
image_migrated_setup "$tmp/root-rollout-marked"
run_cluster replay-mix --namespace "$ns" rk --mix "$replay_mix_file" "${embed_args[@]}" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m \
  --rollout-at 30s --to-commit dddddddddddddddddddddddddddddddddddddddd --kill-at 60s --kill dispatch-pod
((RC == 0)) || fail "replay-mix --rollout-at and --kill-at on an image-migrated copy exited $RC: $(cat "$tmp/out")"
[ -n "$(kline_after "$(rline 'run -source mix')" "$serving_mark")" ] || fail "--rollout-at rolled an image-migrated copy's servers with no mark"
arms=$(grep -oE -- '--rollout-at rolled|--kill-at deleted the dispatch-pod pod [^ ]+' "$tmp/out") || true
[ "$arms" = $'--rollout-at rolled\n--kill-at deleted the dispatch-pod pod dispatch-5d9c' ] ||
  fail "--kill-at did not fire after --rollout-at's roll marked the copy; the arms that fired: ${arms//$'\n'/, }"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix --rollout-at on an image-migrated copy exited $RC: $(cat "$tmp/out")"
pass "on an image-migrated copy, whose mark before a server starts is a kubectl exec -i that reads its input to the end, replay-mix --rollout-at leaves the --kill-at after it to fire"
}

dump_events() {
  awk -v b="$1" -v m="$serving_mark" 'NR <= b { next } /run -source mix/ { exit } index($0, m) { print "mark" }
    /copy -check-visibility / { print "visibility" (/ -image-migrated / ? "(image)" : "(plain)") }
    match($0, /scale deployment dispatch(-[0-9a-f]+)? --replicas [0-9]+/) { print substr($0, RSTART + 17, RLENGTH - 17) }' "$fake/kubectl.log" | paste -sd, -
}

part_fleet_dump_marked() {

local sha_a=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa sha_b=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb own first second record
export FAKE_MIGRATE=carries
replay_mix_setup "$tmp/root-fleet-dump-marked"
jq '.restore.dump_prefix = "dumps/x" | .image_migrations = {dispatch: {host: (.cloudsql.host // "incluster"), port: (.cloudsql.port // "5432"),
  image: .images.dispatch, job: {name: "migrate-dispatch", completed_at: "2026-12-29T00:00:00Z"}}}' "$run_dir/state.json" >"$run_dir/state.new" && mv -- "$run_dir/state.new" "$run_dir/state.json"
own=$(jq -r .images.dispatch "$run_dir/state.json")
run_cluster replay-mix --namespace "$ns" d1 --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --fleet "$sha_a:1,$sha_b:2"
((RC == 0)) || fail "replay-mix --fleet on a restored dump's copy exited $RC: $(cat "$tmp/out")"
first=$(dump_events "$base")
record=$(jq -r '.image_migrations.dispatch.image' "$run_dir/state.json")
base=$(wc -l <"$fake/kubectl.log")
run_cluster replay-mix --namespace "$ns" d2 --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --fleet "$sha_b:2,$sha_a:1"
((RC == 0)) || fail "a second replay-mix --fleet on a restored dump's copy exited $RC: $(cat "$tmp/out")"
second=$(dump_events "$base")
: >"$tmp/out"
[[ $first == *"--replicas 0,mark,dispatch-aaaaaaaaaaaa --replicas 1,mark,dispatch-bbbbbbbbbbbb --replicas 2" && $record = "$own" ]] ||
  fail "a build starts with no check. first: $first; second: $second; the record names $([ "$record" = "$own" ] && echo "the run's own image" || echo "$record, not the run's $own")"
pass "each build is checked"
}
