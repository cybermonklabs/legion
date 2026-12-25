# shellcheck shell=bash
# shellcheck disable=SC2154 # cluster.test.sh, which sources this file, sets tmp, ns, fake, bin, cluster, commit_ok, embed_args, up_args, replay_mix_file, replay_fast_sleep, cloudsql_args, copy_args, dsn_sentinel_env, legion_sample, pod_dsn_env, runner_pod and file_store_why, and its pod_up and replay_mix_setup set run and run_dir

results_history_fimg=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'f%.0s' {1..64})
results_history_main=$(printf 'c%.0s' {1..40})
results_history_listener_image=ghcr.io/cybermonklabs/legion/envoy@sha256:$(printf '%064d' 1)

results_history_flags() {
  results_history_args=(--mix "$replay_mix_file" "${embed_args[@]}" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 2m)
  results_history_rates=$tmp/results-history-webhook-rates.json
  jq -n '{from: "2026-11-30T04:00:00Z", to: "2026-12-01T04:00:00Z", source: "the relay'"'"'s access lines of POST /webhook/github", lines: 24,
    deliveries: [{event: "check_run", action: "completed", count: 24, hours: [range(24) | 1]}]}' >"$results_history_rates"
}

results_history_up() {
  pod_up "$1" --github-fake 0 --github-fake-image "$results_history_fimg" --merge-window-no-record "the test's merge window worker has no record of the day"
  export FAKE_FAST_SLEEP="$replay_fast_sleep 90"
  results_history_flags
  base=$(wc -l <"$fake/kubectl.log")
}

results_history_bare() {
  reset_fake
  export LOADTEST_CLUSTER_ROOT=$1
  results_history_flags
}

# The run's state and the fake's objects as one real up leaves them, without up's builds, applies
# and waits, so a part that only drives the results history pays for neither: the part
# results-history-up-state runs the real up beside this and holds the two to each other. It runs in
# a bash of its own, since it takes cluster.sh's own pins, defaults and stand-in readings, and the
# names this test holds readonly are cluster.sh's locals.
results_history_state_script() {
  cat >"$tmp/results-history-state.sh" <<'RHSTATE'
# shellcheck shell=bash
# KIND: fake (a copy with the GitHub fake), no-fake (none) or cloudsql (a database outside the pod).
results_history_state_write() {
  local kind=$1 dispatch_image listener_image tier stored_order named_days cloudsql=null database=incluster
  local chat_answers broker_answer merge_window_answer identity_answer legion_answer file_store_answer
  local -A OPT=([namespace]="$ns" [chat-no-record]="the test's answerer has no record of the day"
    [gateway-no-record]="the test's model gateway has no record of the day"
    [broker-no-record]="the test's broker has no record of the day"
    [identity-no-record]="the test's sign-in has no record of the day"
    [file-store-no-record]="$file_store_why" [legion-sample]="$legion_sample"
    [merge-window-no-record]="the test's merge window worker has no record of the day")
  NS=$ns
  HOLDER_POD=$(hostname)
  PRODUCTION_REPO=example/deploy
  layout_opts "$DISPATCH_MEMORY_DEFAULT"
  (umask 077 && mkdir -p -- "$RUN_DIR/logs" "$RUN_DIR/tmp" "$RUN_DIR/steps") || return 1
  # The run's three binaries, as up's builds leave them (the test's own go, on PATH, writes each).
  go build -o "$LOADGEN" ./loadtest || return 1
  mkdir -p -- "$RUN_DIR/tmp/dispatch-source/cmd/dispatch" || return 1
  : >"$RUN_DIR/tmp/dispatch-source/cmd/dispatch/storedorder.go" || return 1
  (cd -- "$RUN_DIR/tmp/dispatch-source" && CGO_ENABLED=0 GOWORK=off go build -buildvcs=false -o "$STORED_ORDER_BIN" ./cmd/dispatch) || return 1
  go build -o "$FIXTUREBUCKETS" ./internal/testnats/cmd/fixturebuckets || return 1
  loadgen_mints "$LOADGEN"
  kube_lock_take
  if [ "$kind" = cloudsql ]; then
    database=cloudsql
    cloudsql=$(jq -nc --arg h "$cloudsql_host" --arg i "$cloudsql_instance" --arg l "$cloudsql_secret" \
      --arg a "$cloudsql_prod_addr" --arg x "$cloudsql_prefix" \
      '{host: $h, port: "5432", instance: $i, login_secret: $l, prod_address: $a, instance_prefix: $x}')
  fi
  dispatch_image=$(image_for_commit "$commit_ok") || return 1
  listener_image=$(resolve_image "$results_history_listener_image") || return 1
  tier=$(pg_tier "$PG_CPU_DEFAULT" "${PG_MEMORY_DEFAULT%Gi}") &&
    tier=$(jq -c --arg v "$PG_VOLUME_DEFAULT" --arg c "$PG_COMPUTE_CLASS_DEFAULT" \
      '. + {volume: $v, compute_class: $c, claim_multiple: null}' <<<"$tier") || return 1
  stored_order=$(jq -nc --arg c "$commit_ok" --arg s "$(sha256_of "$STORED_ORDER_BIN")" \
    '{dispatch_commit: $c, built_from: $c, overlay_source: null, overlay_files: [], registration: null, renderer_matches: true, sha256: $s}') || return 1
  chat_answers=$(stand_in_describe up "$LOADGEN" chat '.chat, .model_gateway' chat-sample=-sample chat-no-record=-no-record \
    gateway-sample=-gateway-sample gateway-no-record=-gateway-no-record) || return 1
  broker_answer=$(stand_in_describe up "$LOADGEN" broker . broker-sample=-sample broker-no-record=-no-record) || return 1
  identity_answer=$(stand_in_describe up "$LOADGEN" identity . identity-sample=-sample identity-no-record=-no-record) || return 1
  file_store_answer=$(stand_in_describe up "$LOADGEN" file-store . file-store-sample=-sample file-store-no-record=-no-record \
    file-store-latency=-latency) || return 1
  legion_answer=$(stand_in_describe up "$LOADGEN" legion .legion legion-sample=-sample) || return 1
  merge_window_answer=null
  [ "$kind" = no-fake ] ||
    merge_window_answer=$(stand_in_describe up "$LOADGEN" merge-window . merge-window-sample=-sample merge-window-no-record=-no-record) || return 1
  named_days=$(jq -nc --arg d "$(named_day "$legion_sample" file)" '{"legion-sample": $d}') || return 1
  (umask 077 && jq -n --arg ns "$NS" --arg run "$RUN" --arg sc premium-rwo --arg commit "$commit_ok" --arg major 18 \
    --arg issuer "http://oidc-issuer.$NS.svc:8080" --argjson stored_order "$stored_order" \
    --arg repo "$PRODUCTION_REPO" --arg created "$(utc_now)" --arg holder "$HOLDER_POD" --arg pidns "$(pid_ns)" \
    --arg dispatch_memory "$DISPATCH_MEMORY_DEFAULT" --arg database "$database" --argjson cloudsql "$cloudsql" \
    --arg layout "$LAYOUT" --argjson deployments "$LAYOUT_DEPLOYMENTS" \
    --argjson grace "$GRACE_SECONDS_DEFAULT" --argjson prestop "$PRESTOP_SECONDS_DEFAULT" \
    --arg dispatch "$dispatch_image" --arg listener "$listener_image" --arg listener_ref "$results_history_listener_image" \
    --arg pg "$(resolve_image "$PG_IMAGE")" --arg socat "$(resolve_image "$SOCAT_IMAGE")" --arg runner "$(resolve_image "$RUNNER_IMAGE")" \
    --argjson nats "$(nats_manifest_images)" --argjson tier "$tier" \
    --rawfile pgpw <(random_hex 24) --rawfile dt <(random_hex 32) --rawfile lt <(random_hex 32) \
    --argjson chat_answers "$chat_answers" --argjson stub_merge_window "$merge_window_answer" --rawfile ct <(random_hex 32) \
    --argjson identity_answer "$identity_answer" --rawfile sic <(random_hex 32) \
    --argjson broker_answer "$broker_answer" --rawfile bt <(random_hex 32) \
    --rawfile sk <(random_hex 32) --rawfile pvk <(head -c 32 /dev/urandom | base64 -w0 | tr '+/' '-_' | tr -d '=') \
    '{namespace: $ns, run: $run, storage_class: $sc, dispatch_commit: $commit, oidc_issuer: $issuer,
      pg_major: $major, production_repo: $repo, in_cluster: false, created: $created, holder_pod: $holder, pid_ns: $pidns,
      session: null, database: $database, cloudsql: $cloudsql,
      images: ({dispatch: $dispatch, listener: $listener, postgres: $pg, socat: $socat, runner: $runner} + $nats),
      image_sources: {listener: $listener_ref}, postgres: $tier, dispatch_memory: $dispatch_memory, stored_order: $stored_order,
      browsertype: null, layout: $layout, deployments: $deployments, grace_seconds: $grace, prestop_seconds: $prestop,
      migrate_job: true, migrate_step: null, seed_image: null, bus_allow_batched: false,
      stub_chat: $chat_answers.chat, stub_model_gateway: $chat_answers.model_gateway, stub_broker: $broker_answer,
      stub_merge_window: $stub_merge_window, stub_identity: $identity_answer,
      secrets: {pg_password: $pgpw, dispatch_token: $dt, listener_token: $lt, signing_key: $sk, push_vapid_key: $pvk,
        stub_chat_token: $ct, stub_broker_token: $bt, sign_in_client_secret: $sic}}' >"$STATE") || return 1
  chmod 600 "$STATE"
  # shellcheck disable=SC2016 # $c and $d are jq's variables
  state_set '.hub_claim_gi = $c | .named_days = $d' --argjson c "$HUB_CLAIM_GI" --argjson d "$named_days"
  if [ "$kind" != no-fake ]; then
    # shellcheck disable=SC2016 # $l, $i, $c, $cc, $k, $ck and $w are jq's variables
    state_set '.github_fake = {latency: $l, image: $i, client_id: $c, cancel_client_id: $cc, repos: null}
        | .secrets.github_app_pem_b64 = $k | .secrets.cancel_app_pem_b64 = $ck | .secrets.github_webhook_secret = $w' \
      --arg l 0 --arg i "$results_history_fimg" --arg c "Iv1.$(random_hex 8)" --arg cc "Iv1.$(random_hex 8)" \
      --rawfile k <(openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 2>/dev/null | base64 -w0) \
      --rawfile ck <(openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 2>/dev/null | base64 -w0) \
      --rawfile w <(random_hex 32)
  fi
  # shellcheck disable=SC2016 # $a and $t are jq's variables
  state_set '.stub_legion = $a.legion | .stub_legion_projects = $a.projects
      | ($t | split("\n") | map(select(. != ""))) as $tk | .secrets.stub_legion_tokens = ([$a.projects | to_entries[] | {(.value.project): $tk[.key]}] | add)' \
    --argjson a "$legion_answer" --rawfile t <(for _ in $(jq -r '.projects[].project' <<<"$legion_answer"); do random_hex 32; echo; done)
  install -m 600 -- "$legion_sample" "$RUN_DIR/tmp/legion-sample.json" || return 1
  # shellcheck disable=SC2016 # $a, $e, $u and $k are jq's variables
  state_set '.stub_file_store = $a | .secrets.file_store_account = {type: "service_account", project_id: "dispatch-copy",
      private_key_id: "copy", private_key: $k, client_email: $e, client_id: "1", token_uri: ("https://oauth2." + $u + "/token"), universe_domain: $u}' \
    --argjson a "$file_store_answer" --arg e "$STUB_FILE_STORE_ACCOUNT" --arg u "$NS.svc.cluster.local" \
    --rawfile k <(openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 2>/dev/null)
  # The migrate probe, which up runs for the image under test, decides both: this image carries no
  # migrate step and writes its final metrics lines, as the probe answers for it in these parts.
  # shellcheck disable=SC2016 # $s and $f are jq's variables
  state_set '.migrate_step = $s | .final_metrics_log = $f' --argjson s false --argjson f true
  mint_identity
  sign_in_issuer_place
  resolve_runner_pod
  put_loadgen
  put_executable "$STORED_ORDER_BIN" /work/envoy-dispatch
  # The copy's bring-up writes the run's left-out issue before its Dispatch starts, which a copy
  # brought up with --results-history does; the parts that drive the replay's phases start here.
  # A copy with no GitHub fake refuses that flag, so its state holds no such record.
  [ "$kind" = no-fake ] || {
    OPT[results-history]=1
    results_history_write_issue copy
  }
}

source "$LOADTEST_CLUSTER_SH"
set_run "$2"
results_history_state_write "$1"
RHSTATE
}

results_history_state() {
  local root=$1 kind=${2:-fake}
  reset_fake
  export LOADTEST_CLUSTER_ROOT=$root
  export FAKE_FAST_SLEEP="$replay_fast_sleep 90"
  export "${pod_dsn_env[@]}"
  results_history_flags
  results_history_state_script
  run=lt-$(date -u +%Y%m%dt%H%M%S)-$(od -An -N2 -tx1 /dev/urandom | tr -d ' ')
  run_dir=$root/$run
  env LOADTEST_CLUSTER_SH="$cluster" ns="$ns" commit_ok="$commit_ok" legion_sample="$legion_sample" file_store_why="$file_store_why" \
    results_history_fimg="$results_history_fimg" results_history_listener_image="$results_history_listener_image" \
    cloudsql_host="$cloudsql_host" cloudsql_instance="$cloudsql_instance" cloudsql_secret="$cloudsql_secret" \
    cloudsql_prod_addr="$cloudsql_prod_addr" cloudsql_prefix="$cloudsql_prefix" \
    bash "$tmp/results-history-state.sh" "$kind" "$run" >"$tmp/state-helper.log" 2>&1 ||
    fail "the state helper could not write run $run's state in $root (kind $kind): $(tail -n 5 "$tmp/state-helper.log")"
  base=$(wc -l <"$fake/kubectl.log")
}

# state.json with the values that differ run by run replaced by their shapes, so two runs' states
# compare: the run id, its times, the pod and PID namespace that made it, and each secret.
results_history_state_shape() {
  jq -S '
    def shape: if type != "string" then type
      elif test("^[0-9a-f]+$") then "hex:\(length)"
      elif length > 256 then "key"
      else "text:\(length)" end;
    .run = "RUN" | .created = "TIME" | .holder_pod = "POD" | .pid_ns = "PID_NS"
    | .secrets |= with_entries(.value |= (if type == "object" then (to_entries | map({(.key): (.value | shape)}) | add) else shape end))
    | if has("github_fake") then .github_fake.client_id = "ID" | .github_fake.cancel_client_id = "ID" else . end' "$1"
}

# The results history's phases of replay_mix_run, driven on a run the helper's state describes:
# cluster.sh's own functions, in the order replay_mix_run calls them, with no up and no replay.
results_history_driver() {
  cat >"$tmp/results-history-phases.sh" <<EOF
# shellcheck shell=bash
source "$cluster"

results_history_phase_history() {
  local name=\$1 dir=\$2
  results_history_listener "\$name" "\$dir"
  results_history_written "\$name"
  results_history_prewindow "\$name" "\$dir"
  results_history_window_start "\$name" "\${OPT[duration]}"
  [ -z "\$RESULTS_FILL_AT" ] || results_fill_window_start "\$name"
  results_history_window_wait "\$name" 60
  results_fill_window_end "\$name" "\$dir"
  results_history_head "\$name"
  results_history_listener_restore ship
}

results_history_phase_main() {
  local name=\$1
  results_history_main "\$name"
  results_history_listener_restore ship
}

results_history_phases_run() {
  local mode=\$1 name dir
  shift
  CMD=replay-mix
  parse "namespace run duration results-fill results-history-main-commit results-history-main-image" "results-history" "\$@"
  positional 1 "NAME"
  name=\${POS[0]}
  results_history_check_opts replay-mix
  use_run
  # cmd_replay_mix's own EXIT trap, read from cluster.sh, so the driver cannot keep a trap the
  # command has dropped; the part results-history-written-copy drives the real one.
  eval "\$(awk '/^cmd_replay_mix\(\) \{/ { on = 1 } on && /^  trap / { print; exit }' "$cluster")"
  exit_on_signal
  results_history_run_check
  dir=\$RUN_DIR/steps/\$name
  mkdir -p -- "\$dir"
  runner_exec mkdir -p "/work/steps/\$name" || die "mkdir /work/steps/\$name in the runner failed"
  put_loadgen
  "results_history_phase_\$mode" "\$name" "\$dir"
  replay_judge "\$name" "/work/steps/\$name/${replay_mix_file##*/}"
}

results_history_phases_run "\$@"
EOF
}

results_history_phases() {
  results_history_driver
  set +e
  bash "$tmp/results-history-phases.sh" "$@" >"$tmp/out" 2>&1
  RC=$?
  set -e
}

# The results history's calls of FUNC's body in FILE, in order, one a line.
results_history_calls() {
  awk -v f="$2" '$0 == f "() {" { on = 1; next } on && $0 == "}" { exit } on' "$1" |
    grep -oE '\b(results_history|results_fill)_[a-z_]+' | grep -vE '_(FILE|PREFIX)$'
}

results_history_start() { awk -v b="$base" -v j="secrets='/work/secrets/$1." 'NR > b && index($0, j) && index($0, "sh -c name=") { print NR; exit }' "$fake/kubectl.log"; }

results_history_after() { awk -v a="$1" -v p="$2" 'NR > a && index($0, p) { print NR; exit }' "$fake/kubectl.log"; }

results_history_fill_line() { awk -v b="$base" 'NR > b && index($0, " -c envoy-dispatch -- sh -c f=$1; shift; ") { print NR; exit }' "$fake/kubectl.log"; }

results_history_last_line() { grep . "$1" 2>/dev/null | tail -n 1; }

results_history_names() {
  local word
  for word in "${@:2}"; do
    grep -qF -- "$word" "$1" || return 1
  done
}

results_history_step_files() { find "$run_dir/steps/$1" -maxdepth 1 -name 'results-history-*' -printf '%f\n' 2>/dev/null | sort | tr '\n' ' '; }

results_history_order() {
  awk -v f=replay_mix_run '$0 == f "() {" { on = 1; next } on && $0 == "}" { exit } on { print NR, $0 }' "$cluster" |
    grep -oE '^[0-9]+ .*\b('"$1"')\b' | awk '{ print $1 }' | head -n1
}

part_results_history_up_state() {

local real=$tmp/up-state-real.json helper=$tmp/up-state-helper.json
local real_run real_dir want got missing
results_history_up "$tmp/root-results-history-up-state"
real_run=$run real_dir=$run_dir
results_history_state_shape "$run_dir/state.json" >"$real"
[ -s "$fake/runner/work/loadgen" ] && [ -s "$fake/runner/work/envoy-dispatch" ] ||
  fail "up put no loadgen or envoy-dispatch into the runner: $(find "$fake/runner/work" -maxdepth 1 -printf '%f ' 2>/dev/null)"
want=$(sha256sum <"$fake/runner/work/loadgen"; sha256sum <"$fake/runner/work/envoy-dispatch"; jq -S -r '.data | del(.run, .started, .heartbeat) | to_entries[] | "\(.key)=\(.value)"' "$fake/lock.json")

results_history_state "$tmp/root-results-history-up-state-helper"
results_history_state_shape "$run_dir/state.json" >"$helper"
got=$(sha256sum <"$fake/runner/work/loadgen"; sha256sum <"$fake/runner/work/envoy-dispatch"; jq -S -r '.data | del(.run, .started, .heartbeat) | to_entries[] | "\(.key)=\(.value)"' "$fake/lock.json")
diff -u "$real" "$helper" >"$tmp/up-state.diff" ||
  fail "the helper's state.json is not up's (run $real_run against run $run), with the run's own id, times, pod, PID namespace and secrets shaped: $(head -n 40 "$tmp/up-state.diff")"
[ "$got" = "$want" ] ||
  fail "the helper's runner binaries and lock are not up's:"$'\n'"up: $want"$'\n'"helper: $got"
missing=""
for want in "$real_dir/loadgen" "$real_dir/envoy-dispatch" "$real_dir/fixturebuckets" "$real_dir/state.json"; do
  [ -e "$run_dir/${want##*/}" ] || missing+=" ${want##*/}"
done
[ -z "$missing" ] || fail "up's run directory holds$missing, and the helper's does not"
[ "$(stat -c %a "$run_dir/state.json")" = "$(stat -c %a "$real_dir/state.json")" ] ||
  fail "the helper's state.json is mode $(stat -c %a "$run_dir/state.json"), not up's $(stat -c %a "$real_dir/state.json")"
pass "the state helper writes run state.json, the lock and the runner's loadgen and envoy-dispatch as the real up of a copy with the GitHub fake leaves them, so the parts that drive the results history alone need no up (its other two kinds are held to a real up of their own in results-history-up-state-kinds)"
}

part_results_history_up_state_kinds() {

pod_up "$tmp/root-results-history-up-state-nofake-real"
results_history_state_shape "$run_dir/state.json" >"$tmp/up-state-nofake-real.json"
results_history_state "$tmp/root-results-history-up-state-nofake" no-fake
results_history_state_shape "$run_dir/state.json" >"$tmp/up-state-nofake.json"
diff -u "$tmp/up-state-nofake-real.json" "$tmp/up-state-nofake.json" >"$tmp/up-state-nofake.diff" ||
  fail "the helper's no-fake state is not that of a real up with no --github-fake: $(head -n 40 "$tmp/up-state-nofake.diff")"

export "${dsn_sentinel_env[@]}"
pod_up "$tmp/root-results-history-up-state-cloudsql-real" --github-fake 0 --github-fake-image "$results_history_fimg" \
  --merge-window-no-record "the test's merge window worker has no record of the day" "${cloudsql_args[@]}"
results_history_state_shape "$run_dir/state.json" >"$tmp/up-state-cloudsql-real.json"
results_history_state "$tmp/root-results-history-up-state-cloudsql" cloudsql
results_history_state_shape "$run_dir/state.json" >"$tmp/up-state-cloudsql.json"
diff -u "$tmp/up-state-cloudsql-real.json" "$tmp/up-state-cloudsql.json" >"$tmp/up-state-cloudsql.diff" ||
  fail "the helper's cloudsql state is not that of a real up --database cloudsql: $(head -n 40 "$tmp/up-state-cloudsql.diff")"
pass "the state helper's other two kinds are each what a real up brought up that way leaves: a copy with no GitHub fake, and one whose database is outside the Postgres pod"
}

part_results_history_run() {

local hook token listener_token bodies written plan feed fill results before window window_wait head_at judge
local at prev steps want job got log shipped
results_history_state "$tmp/root-results-history-run"
hook=$(jq -r .secrets.github_webhook_secret "$run_dir/state.json")
token=$(jq -r .secrets.dispatch_token "$run_dir/state.json") listener_token=$(jq -r .secrets.listener_token "$run_dir/state.json")
results_history_phases history --namespace "$ns" --duration 2m --results-history rh1
((RC == 0)) || fail "the results history's phases exited $RC: $(tail -n 5 "$tmp/out")"

want=$(results_history_calls "$cluster" replay_mix_run | grep -vE '^results_history_(main|run_check)$')
got=$(results_history_calls "$tmp/results-history-phases.sh" results_history_phase_history | grep -v '^results_fill_window_start$')
[ "$got" = "$want" ] ||
  fail "the phases the part drives are not replay_mix_run's, in its order:"$'\n'"replay-mix: $(tr '\n' ' ' <<<"$want")"$'\n'"part: $(tr '\n' ' ' <<<"$got")"
results_history_calls "$tmp/results-history-phases.sh" results_history_phases_run | grep -qx results_history_run_check ||
  fail "the part drives the phases without replay_mix_run's own check of the run's flags against the copy (results_history_run_check)"
[ -n "$(results_history_calls "$cluster" replay_mix_arms_fire | grep '^results_fill_window_start$')" ] ||
  fail "replay_mix_arms_fire no longer fires the fill, which the part drives in its place: $(results_history_calls "$cluster" replay_mix_arms_fire | tr '\n' ' ')"
{ [ "$(results_history_order ci_lane_setup)" -lt "$(results_history_order results_history_listener)" ] &&
  [ "$(results_history_order results_history_listener)" -lt "$(results_history_order replay_pr_subscribers_start)" ] &&
  [ "$(results_history_order results_history_written)" -lt "$(results_history_order results_history_prewindow)" ] &&
  [ "$(results_history_calls "$cluster" copy_run | grep -c '^results_history_write_issue$')" = 1 ]; } ||
  fail "replay_mix_run does not set the listener's bodies beside the CI lane's setup before the pull request subscribers and take the written issue's record before the fill, or copy_run no longer writes that issue (cluster.sh lines: ci lane $(results_history_order ci_lane_setup), listener $(results_history_order results_history_listener), subscribers $(results_history_order replay_pr_subscribers_start), written $(results_history_order results_history_written), pre-window $(results_history_order results_history_prewindow))"

bodies=$(rline 'set env deployment/listener ENVOY_GITHUB_BODIES=on')
written=$(rline 'cp /work/copy/results-history-written.json /work/steps/rh1/results-history-written.json')
plan=$(rline ' sh results-history-plan-rh1 /work/loadgen results-history-plan ')
feed=$(results_history_start results-history-feed-rh1) fill=$(results_history_fill_line)
results=$(results_history_start results-history-results-rh1) before=$(results_history_start results-history-capture-before-rh1)
window=$(results_history_start results-history-window-rh1) window_wait=$(rline 'cat /work/logs/results-history-window-rh1.rc')
head_at=$(results_history_start results-history-capture-head-rh1)
judge=$(rline 'loadgen judge-input')
steps=(
  "the listener's GitHub bodies|$bodies" "the listener's roll to them|$(results_history_after "${bodies:-$base}" 'rollout status deployment/listener')"
  "the written left-out issue the copy wrote, taken into the step|$written" "the plan|$plan" "the feed of CI, events and documents|$feed" "the fill's start|$fill"
  "the results written before the window|$results" "the before capture|$before" "the window's driver|$window"
  "the wait for the window's driver|$window_wait" "the head capture|$head_at"
  "the listener's restore|$(rline 'set env deployment/listener ENVOY_GITHUB_BODIES-')" "judge-input|$judge"
)
prev=0
for at in "${steps[@]}"; do
  { [ -n "${at#*|}" ] && ((${at#*|} > prev)); } || fail "the results history's ${at%%|*} is not after what comes before it (kubectl.log lines: ${steps[*]})"
  prev=${at#*|}
done
[ ! -e "$fake/listener-bodies" ] ||
  fail "the listener's Deployment still carries ENVOY_GITHUB_BODIES=$(cat "$fake/listener-bodies") after the run's phases"
jq -e '.setting == "ENVOY_GITHUB_BODIES" and .before == null and .set == "on" and .restored == "ENVOY_GITHUB_BODIES-"
  and (.set_at | test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:]{8}Z$")) and (.restored_at | test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:]{8}Z$"))
  and (has("restore_failed") | not)' "$run_dir/steps/rh1/results-history-listener.json" >/dev/null ||
  fail "results-history-listener.json does not record the setting before, the value set and the restore: $(cat "$run_dir/steps/rh1/results-history-listener.json" 2>/dev/null)"

for want in \
  "results-history-written /work/loadgen results-history-written -pg-file /work/secrets/results-history-written.*/pg-url -heads /work/copy/seeded-heads.json -out /work/copy/results-history-written.json" \
  "results-history-plan-rh1 /work/loadgen results-history-plan -heads /work/copy/seeded-heads.json -written /work/steps/rh1/results-history-written.json -out /work/steps/rh1/results-history-plan.json" \
  "results-history-feed-rh1 /work/loadgen results-history-feed -plan /work/steps/rh1/results-history-plan.json -fake http://github-fake.$ns.svc:9022 -listener http://listener.$ns.svc:9020/webhook/github -secret-file /work/secrets/results-history-feed-rh1.*/github-webhook-secret -url http://dispatch.$ns.svc:8766 -token-file /work/secrets/results-history-feed-rh1.*/dispatch-token -out /work/steps/rh1/results-history-feed.json" \
  "results-history-results-rh1 /work/loadgen results-history-feed -plan /work/steps/rh1/results-history-plan.json -fake http://github-fake.$ns.svc:9022 -listener http://listener.$ns.svc:9020/webhook/github -secret-file /work/secrets/results-history-results-rh1.*/github-webhook-secret -url http://dispatch.$ns.svc:8766 -token-file /work/secrets/results-history-results-rh1.*/dispatch-token -results -out /work/steps/rh1/results-history-feed.json" \
  "results-history-window-rh1 /work/loadgen results-history-window -plan /work/steps/rh1/results-history-plan.json -fake http://github-fake.$ns.svc:9022 -listener http://listener.$ns.svc:9020/webhook/github -secret-file /work/secrets/results-history-window-rh1.*/github-webhook-secret -url http://dispatch.$ns.svc:8766 -token-file /work/secrets/results-history-window-rh1.*/dispatch-token -pg-file /work/secrets/results-history-window-rh1.*/pg-url -warmup 30s -duration 2m -out /work/steps/rh1/results-history-window.json"; do
  job=${want%% *}
  got=$(grep "^$job " "$fake/runner-starts") || fail "the results history started no $job"
  # shellcheck disable=SC2053 # want is a glob: each * stands for a job's secrets directory
  [[ $got == $want ]] || fail "$job is not '$want': $got"
done
for want in before head; do
  got=$(grep "^results-history-capture-$want-rh1 " "$fake/runner-starts") || fail "the results history took no $want capture"
  # shellcheck disable=SC2053 # the right side is a glob: each * stands for the job's secrets directory
  [[ $got == "results-history-capture-$want-rh1 /work/loadgen results-history-capture -plan /work/steps/rh1/results-history-plan.json -url http://dispatch.$ns.svc:8766 -token-file /work/secrets/results-history-capture-$want-rh1."*"/dispatch-token -pg-file /work/secrets/results-history-capture-$want-rh1."*"/pg-url -label $want -fake http://github-fake.$ns.svc:9022 -concurrency "*" -out /work/steps/rh1/results-history-answers-$want.json" ]] ||
    fail "the $want capture is not loadgen results-history-capture -label $want on the copy's DSN with the fake's request log: $got"
  { [[ $got =~ \ -concurrency\ ([0-9]+)\  ]] && ((BASH_REMATCH[1] > 1)); } ||
    fail "the $want capture of every fed and filled issue reads them more than one at a time once its serial reads are done: $got"
done
for job in results-history-feed-rh1 results-history-results-rh1 results-history-window-rh1; do
  for want in "github-webhook-secret 600 700 $hook" "dispatch-token 600 700 $token" "listener-token 600 700 $listener_token" \
    "pg-url 600 700 postgres://%64%69%73%70%61%74%63%68:"; do
    grep -qF -- "$job $want" "$fake/runner-credentials" ||
      fail "$job read no '${want%% *}' of mode 600 in a directory of mode 700 holding the run's: $(grep "^$job " "$fake/runner-credentials")"
  done
done
! grep -qF -- "$hook" "$fake/kubectl.log" "$fake/kubectl-calls.log" "$fake/runner-starts" "$tmp/out" 2>/dev/null ||
  fail "the listener's webhook secret is on a recorded command line or in the output"

log=$run_dir/steps/rh1/results-history-fill.log
[ -s "$log" ] || fail "the step keeps no log of the fill"
jq -e --arg l "$(results_history_last_line "$log")" '.command == "/usr/local/bin/envoy-dispatch results-fill" and .placement == "before-window" and .exit == 0
  and (.started | test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:]{8}Z$")) and (.ended | test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:]{8}Z$"))
  and .last_line == $l and (has("absent") | not) and (has("why") | not)' "$run_dir/steps/rh1/results-history-fill.json" >/dev/null ||
  fail "results-history-fill.json does not record the fill before the window, its exit 0 and its log's last line: $(cat "$run_dir/steps/rh1/results-history-fill.json" 2>/dev/null)"

shipped=$(grep -c '^results-history-' "$fake/job-files-shipped" 2>/dev/null) || shipped=0
((shipped > 0)) || fail "job-files shipped no file of the results history: $(tr '\n' ' ' <"$fake/job-files-shipped" 2>/dev/null)"
missing=""
while IFS= read -r got; do
  grep -qxF -- "$got" "$fake/judge-input-files" || missing+=" $got"
done < <(grep '^results-history-' "$fake/job-files-shipped")
[ -z "$missing" ] ||
  fail "job-files ships$missing, which never reached the runner's step directory: $(tr '\n' ' ' <"$fake/judge-input-files")"
# The other direction, from the step's own evidence rather than a copy of what cluster.sh ships:
# every results-history file the run staged for the judge must be shipped, but the plan and the
# jobs' logs: loadgen judge-input carries the plan's own digest in judge-input.json, and the logs
# are the runner's, not the judge's input.
for got in $(grep '^results-history-' "$fake/judge-input-files"); do
  case $got in
    results-history-plan.json | *.log) continue ;;
  esac
  grep -qxF -- "$got" "$fake/job-files-shipped" || missing+=" $got"
done
[ -z "$missing" ] ||
  fail "job-files ships no$missing, which the step wrote: $(tr '\n' ' ' <"$fake/job-files-shipped")"
pass "on the helper's state the results history runs replay_mix_run's own phases in its order: the listener's bodies set and recorded, the copy's written left-out issue taken into the step before the fill, the plan of the seeded heads and that record, the feed, the fill, the results before the window, the before capture, the window's driver and its wait, the head capture, the listener's restore and the judge's input; its jobs read the copy's tokens, DSN and webhook secret by file, and every results-history file job-files ships is one that reached the runner's step directory, the listener's and the written issue's records among them"
}

part_results_history_written_copy() {

local pr written up_at before got reuse_file=$tmp/results-history-reuse-copy.json stop_at
results_history_state "$tmp/root-results-history-written-copy"
rm -f -- "$fake/runner/work/copy/results-history-written.json"
rm -f -- "$fake/runner-starts"
base=$(wc -l <"$fake/kubectl.log")
run_cluster copy --namespace "$ns" "${copy_args[@]}" --results-history
((RC == 0)) || fail "copy --results-history exited $RC: $(tail -n 5 "$tmp/out")"
pr=$(rline 'pr-heads') written=$(results_history_start results-history-written)
up_at=$(results_history_after "${written:-$base}" 'scale deployment dispatch --replicas 1')
before=$(awk -v b="$base" -v w="${written:-0}" 'NR > b && NR < w && index($0, "scale deployment dispatch --replicas 1") { print NR; exit }' "$fake/kubectl.log")
{ [ -n "$pr" ] && [ -n "$written" ] && [ -n "$up_at" ] && ((pr < written && written < up_at)) && [ -z "$before" ]; } ||
  fail "copy --results-history did not write the left-out issue after loadgen pr-heads and before the copy's Dispatch first started (kubectl.log lines: pr-heads ${pr:-none}, written ${written:-none}, Dispatch's start ${up_at:-none}, a start before the write ${before:-none})"
got=$(grep '^results-history-written ' "$fake/runner-starts") || fail "copy --results-history started no loadgen results-history-written"
# shellcheck disable=SC2053 # the right side is a glob: the * stands for the job's secrets directory
[[ $got == "results-history-written /work/loadgen results-history-written -pg-file /work/secrets/results-history-written."*"/pg-url -heads /work/copy/seeded-heads.json -out /work/copy/results-history-written.json" ]] ||
  fail "the writer is not loadgen results-history-written on the copy's DSN and heads, into the copy's own record: $got"
[ -s "$fake/runner/work/copy/results-history-written.json" ] ||
  fail "the writer's record did not reach the runner's copy directory: $(find "$fake/runner/work/copy" -maxdepth 1 -printf '%f ' 2>/dev/null)"
grep -qF -- "results-history-written pg-url 600 700 postgres://%64%69%73%70%61%74%63%68:" "$fake/runner-credentials" ||
  fail "the writer read no DSN of mode 600 in a directory of mode 700: $(grep '^results-history-written ' "$fake/runner-credentials")"

run_cluster copy --namespace "$ns" "${copy_args[@]}"
((RC == 0)) || fail "copy without --results-history exited $RC: $(tail -n 5 "$tmp/out")"
[ "$(grep -c '^results-history-written ' "$fake/runner-starts")" = 1 ] ||
  fail "copy without --results-history wrote a left-out issue: $(grep '^results-history-written ' "$fake/runner-starts")"

jq -n '{schema: 1, copy_id: "copy-20261201T040000Z-m10", finished_at: "2026-12-01T05:00:00Z"}' >"$reuse_file"
rm -f -- "$fake/runner-starts" "$fake/runner/work/copy/results-history-written.json"
base=$(wc -l <"$fake/kubectl.log")
run_cluster start --namespace "$ns" --reuse-copy "$reuse_file" --results-history
((RC == 0)) || fail "start --reuse-copy --results-history exited $RC: $(tail -n 5 "$tmp/out")"
written=$(results_history_start results-history-written)
stop_at=$(awk -v b="$base" -v w="${written:-0}" 'NR > b && NR < w && index($0, "scale deployment dispatch --replicas 0") { print NR; exit }' "$fake/kubectl.log")
up_at=$(results_history_after "${written:-$base}" 'scale deployment dispatch --replicas 1')
before=$(awk -v s="${stop_at:-0}" -v w="${written:-0}" 'NR > s && NR < w && index($0, "scale deployment dispatch --replicas 1") { print NR; exit }' "$fake/kubectl.log")
{ [ -n "$written" ] && [ -n "$stop_at" ] && [ -n "$up_at" ] && ((stop_at < written && written < up_at)) && [ -z "$before" ] &&
  [ -s "$fake/runner/work/copy/results-history-written.json" ]; } ||
  fail "start --reuse-copy --results-history did not scale the reused copy's Dispatch to 0, write the left-out issue and only then start it (kubectl.log lines: stop ${stop_at:-none}, written ${written:-none}, start ${up_at:-none}, a start between ${before:-none})"

results_history_state "$tmp/root-results-history-written-nofake" no-fake
base=$(wc -l <"$fake/kubectl.log")
run_cluster copy --namespace "$ns" "${copy_args[@]}" --results-history
{ ((RC != 0)) && results_history_names "$tmp/out" --results-history --github-fake &&
  [ -z "$(awk -v b="$base" 'NR > b && / (create|apply) /' "$fake/kubectl.log")" ] &&
  ! grep -q '^results-history-written ' "$fake/runner-starts" 2>/dev/null; } ||
  fail "copy --results-history on a copy with no GitHub fake was taken, made something or started the writer, or its refusal does not name the flag and --github-fake: exit $RC: $(tail -n 3 "$tmp/out")"
run_cluster start --namespace "$ns" --reuse-copy "$reuse_file" --results-history
{ ((RC != 0)) && results_history_names "$tmp/out" --results-history --github-fake; } ||
  fail "start --reuse-copy --results-history on a copy with no GitHub fake was taken, or its refusal does not name the flag and --github-fake: exit $RC: $(tail -n 3 "$tmp/out")"

results_history_state "$tmp/root-results-history-written-missing"
rm -f -- "$fake/runner/work/copy/results-history-written.json"
run_cluster replay-mix --namespace "$ns" nowritten "${results_history_args[@]}" --results-history
{ ((RC != 0)) && results_history_names "$tmp/out" 'copy --results-history' results-history-written.json &&
  ! grep -qE '^results-history-(plan|feed)-nowritten ' "$fake/runner-starts"; } ||
  fail "a copy holding no written left-out issue did not stop replay-mix before its first job, or the refusal does not name the flag that writes it: exit $RC: $(tail -n 3 "$tmp/out")"
{ [ -n "$(rline 'set env deployment/listener ENVOY_GITHUB_BODIES=on')" ] && [ ! -e "$fake/listener-bodies" ] &&
  jq -e '.restored == "ENVOY_GITHUB_BODIES-"' "$run_dir/steps/nowritten/results-history-listener.json" >/dev/null; } ||
  fail "replay-mix's own exit trap did not put the listener's setting back when a step stopped the run: $(cat "$run_dir/steps/nowritten/results-history-listener.json" 2>/dev/null)"
pass "copy --results-history writes the run's left-out issue after loadgen pr-heads and before the copy's Dispatch first starts, and start --reuse-copy --results-history scales a reused copy's Dispatch to 0 for it and only then starts it, each into the copy's own record with the DSN read by file; a copy without the flag writes none; a copy with no GitHub fake refuses the flag before it makes anything, in either command; and replay-mix --results-history on a copy that holds no such record stops before its first job, naming the flag, its own exit trap putting the listener's setting back"
}

part_results_history_main_capture() {

local main_image head_image probes main_probe head_probe up_at main_at stop_at
results_history_state "$tmp/root-results-history-main-capture"
head_image=$(jq -r .images.dispatch "$run_dir/state.json")
main_image=ghcr.io/cybermonklabs/legion/envoy@sha256:$(image_digest_of "$results_history_main")
results_history_phases main --namespace "$ns" --duration 2m --results-history \
  --results-history-main-commit "$results_history_main" rh4
((RC == 0)) || fail "the main capture's phases exited $RC: $(tail -n 5 "$tmp/out")"
probes=$(jobs_created migrate-probe "$base")
main_probe=$(awk 'NR == 1 { print $1 }' <<<"$probes") head_probe=$(awk 'NR == 2 { print $1 }' <<<"$probes")
up_at=$(results_history_after "${main_probe:-0}" 'scale deployment dispatch --replicas 1')
main_at=$(results_history_start results-history-capture-main-rh4)
stop_at=$(results_history_after "${main_at:-0}" 'scale deployment dispatch --replicas 0')
{ [ -n "$main_probe" ] && [ -n "$up_at" ] && [ -n "$main_at" ] && [ -n "$stop_at" ] && [ -n "$head_probe" ] &&
  ((main_probe < up_at && up_at < main_at && main_at < stop_at && stop_at < head_probe)); } ||
  fail "the main capture did not probe main's image, start it, read the history's issues, stop it and probe the head's image again (kubectl.log lines: probe ${main_probe:-none}, start ${up_at:-none}, capture ${main_at:-none}, stop ${stop_at:-none}, head's probe ${head_probe:-none})"
[ "$(awk '{ print $2 }' <<<"$probes" | tr '\n' ' ')" = "$main_image $head_image " ] ||
  fail "the main capture's probes are not of main's image and then the head's ($main_image, $head_image): $probes"
jq -e --arg c "$commit_ok" --arg i "$head_image" '.dispatch_commit == $c and .images.dispatch == $i' "$run_dir/state.json" >/dev/null ||
  fail "after the main capture the run's state does not name the head's build again: $(jq -c '{dispatch_commit, images}' "$run_dir/state.json")"
grep -qF "image: $main_image" "$fake/applied.yaml" || fail "main's build was not rendered for the main capture"
grep -q '^results-history-capture-main-rh4 .*-label main ' "$fake/runner-starts" ||
  fail "the main capture is no loadgen results-history-capture -label main: $(grep '^results-history-capture-main-rh4 ' "$fake/runner-starts")"
pass "--results-history-main-commit renders main's build with its own probe, starts it, takes the main capture of the history's issues against the same store and fake, stops it and renders the head's build back"
}

part_results_history_fill_absent() {

local got
results_history_state "$tmp/root-results-history-fill-absent"
FAKE_RESULTS_FILL=absent results_history_phases history --namespace "$ns" --duration 2m --results-history rh2
((RC == 0)) || fail "a build with no results-fill stopped the results history: exit $RC: $(tail -n 5 "$tmp/out")"
got=$(jq -r 'select(.placement == "before-window" and .absent == true and .exit == 2) | .why // empty' "$run_dir/steps/rh2/results-history-fill.json" 2>/dev/null)
{ [ -n "$got" ] && [[ $got == *results-fill* ]] && grep -qxF -- "$got" "$run_dir/steps/rh2/results-history-fill.log"; } ||
  fail "results-history-fill.json does not record the fill absent, exit 2, with the line of its log that names results-fill: $(cat "$run_dir/steps/rh2/results-history-fill.json" 2>/dev/null)"
{ [ -n "$(results_history_start results-history-results-rh2)" ] && [ -n "$(results_history_start results-history-capture-before-rh2)" ]; } ||
  fail "the run did not go on to the results before the window and the before capture past a build with no results-fill"
pass "a build without results-fill is recorded absent, exit 2, with its log's line, and the results history goes on to the results before the window and the before capture"
}

part_results_history_fill_fails() {

local log
results_history_state "$tmp/root-results-history-fill-fails"
FAKE_RESULTS_FILL=fail results_history_phases history --namespace "$ns" --duration 2m --results-history rh3
((RC != 0)) || fail "a fill that failed did not stop the results history: exit $RC"
log=$run_dir/steps/rh3/results-history-fill.log
jq -e --arg l "$(results_history_last_line "$log")" '.exit == 1 and $l != "" and .last_line == $l and (has("absent") | not)' "$run_dir/steps/rh3/results-history-fill.json" >/dev/null ||
  fail "the failed fill's record does not hold exit 1 and its log's last line: $(cat "$run_dir/steps/rh3/results-history-fill.json" 2>/dev/null)"
! grep -qE '^(results-history-results|results-history-capture-before|results-history-window)-rh3 ' "$fake/runner-starts" ||
  fail "the run went on past a fill that failed: $(grep -E '^results-history-' "$fake/runner-starts")"
[ ! -e "$fake/listener-bodies" ] ||
  fail "the listener still carries ENVOY_GITHUB_BODIES=$(cat "$fake/listener-bodies") after a step that stopped the run"
jq -e '.restored == "ENVOY_GITHUB_BODIES-" and (has("restore_failed") | not)' "$run_dir/steps/rh3/results-history-listener.json" >/dev/null ||
  fail "the listener's record does not hold its restore after a step that stopped the run: $(cat "$run_dir/steps/rh3/results-history-listener.json" 2>/dev/null)"
pass "a fill before the window that fails stops the results history before the results, the before capture and the window, its record holding exit 1 and its log's last line, and the run puts the listener's setting back on its way out"
}

part_results_history_fill_off() {

results_history_state "$tmp/root-results-history-fill-off"
results_history_phases history --namespace "$ns" --duration 2m --results-history --results-fill off off
((RC == 0)) || fail "--results-fill off exited $RC: $(tail -n 5 "$tmp/out")"
[ ! -s "$fake/results-fill-runs" ] || fail "--results-fill off ran the fill: $(cat "$fake/results-fill-runs")"
jq -e '. == {command: "/usr/local/bin/envoy-dispatch results-fill", placement: "off"}' "$run_dir/steps/off/results-history-fill.json" >/dev/null ||
  fail "results-history-fill.json does not record the fill off and nothing else: $(cat "$run_dir/steps/off/results-history-fill.json" 2>/dev/null)"
{ [ -n "$(results_history_start results-history-results-off)" ] && [ -n "$(results_history_start results-history-capture-before-off)" ] &&
  [ -n "$(results_history_start results-history-window-off)" ]; } || fail "--results-fill off left out a phase of the results history other than the fill"
pass "--results-fill off runs no fill, records only its command and placement, and runs every other phase of the results history"
}

part_results_history_fill_at_minute() {

local window fill got
results_history_state "$tmp/root-results-history-fill-at-minute"
results_history_phases history --namespace "$ns" --duration 2m --results-history --results-fill at-minute:1 minute
((RC == 0)) || fail "--results-fill at-minute:1 exited $RC: $(tail -n 5 "$tmp/out")"
window=$(results_history_start results-history-window-minute) fill=$(results_history_fill_line)
got=$(awk '$2 == "/home/envoy/results-fill-minute" { n = $1 } END { print n }' "$fake/results-fill-polls" 2>/dev/null)
{ [ -n "$window" ] && [ -n "$fill" ] && [ -n "$got" ] && ((window < fill && fill < got)); } ||
  fail "the fill at minute 1 did not start after the window's driver and end before the window's end handling (kubectl.log lines: driver ${window:-none}, fill ${fill:-none}, last poll ${got:-none})"
jq -e '.placement == "at-minute:1" and .exit == 0 and (.started | test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:]{8}Z$"))
  and (.ended | test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:]{8}Z$"))' "$run_dir/steps/minute/results-history-fill.json" >/dev/null ||
  fail "results-history-fill.json does not record the fill at minute 1 with the moment the run stamped its start and the moment the Dispatch pod's own status reported it ended: $(cat "$run_dir/steps/minute/results-history-fill.json" 2>/dev/null)"
cmp -s "$run_dir/steps/minute/results-history-fill.json" "$fake/runner/work/steps/minute/results-history-fill.json" ||
  fail "the window's fill record did not reach the runner's step directory before judge-input"
pass "--results-fill at-minute:1 starts the fill after the window's driver and waits for it before the window's end handling, its record holding when it started and ended, in the runner's step directory"
}

part_results_history_fill_alone() {

results_history_state "$tmp/root-results-history-fill-alone"
results_history_phases history --namespace "$ns" --duration 2m --results-fill before-window alone
((RC == 0)) || fail "--results-fill before-window alone exited $RC: $(tail -n 5 "$tmp/out")"
{ [ -n "$(results_history_fill_line)" ] && jq -e '.placement == "before-window" and .exit == 0' "$run_dir/steps/alone/results-history-fill.json" >/dev/null; } ||
  fail "--results-fill alone did not run and record the fill: $(cat "$run_dir/steps/alone/results-history-fill.json" 2>/dev/null)"
[ "$(results_history_step_files alone)" = "results-history-fill.json results-history-fill.log " ] ||
  fail "--results-fill alone wrote another file of the results history than the fill's record and log: $(results_history_step_files alone)"
! grep -qE '^results-history-[a-z-]+-alone ' "$fake/runner-starts" || fail "--results-fill alone ran a job of the results history: $(grep -E '^results-history-' "$fake/runner-starts")"
[ ! -e "$fake/listener-bodies" ] || fail "--results-fill alone set ENVOY_GITHUB_BODIES on the listener"
[ ! -e "$run_dir/steps/alone/results-history-listener.json" ] || fail "--results-fill alone recorded the listener's setting"
pass "--results-fill before-window alone fills and writes only the fill's record and log, runs no other job of the results history and sets nothing on the listener"
}

part_results_history_neither() {

results_history_state "$tmp/root-results-history-neither"
results_history_phases history --namespace "$ns" --duration 2m plain
((RC == 0)) || fail "the phases with neither flag exited $RC: $(tail -n 5 "$tmp/out")"
{ [ ! -s "$fake/results-fill-runs" ] && [ -z "$(results_history_step_files plain)" ] && ! grep -qE '^results-history-[a-z-]+-plain ' "$fake/runner-starts" &&
  [ ! -e "$fake/listener-bodies" ]; } ||
  fail "a run with neither --results-history nor --results-fill ran, recorded or set something of them: $(results_history_step_files plain)"
pass "a run with neither --results-history nor --results-fill runs, records and sets none of them"
}

part_results_history_listener_refusals() {

local line
results_history_state "$tmp/root-results-history-listener-refusals"
FAKE_SET_ENV_FAIL=ENVOY_GITHUB_BODIES=on results_history_phases history --namespace "$ns" --duration 2m --results-history setfail
((RC != 0)) || fail "a listener that refused ENVOY_GITHUB_BODIES=on did not stop the run: exit $RC"
results_history_names "$tmp/out" ENVOY_GITHUB_BODIES=on 'deployment listener' ||
  fail "the refusal of the listener's setting does not name the setting and the Deployment: $(tail -n 3 "$tmp/out")"
! grep -qE '^results-history-[a-z-]+-setfail ' "$fake/runner-starts" ||
  fail "the run started a job of the results history after the listener's setting failed: $(grep -E '^results-history-' "$fake/runner-starts")"

results_history_state "$tmp/root-results-history-listener-restore-fails"
FAKE_SET_ENV_FAIL=ENVOY_GITHUB_BODIES- results_history_phases history --namespace "$ns" --duration 2m --results-history restorefail
((RC == 0)) || fail "a restore that failed stopped the run: exit $RC: $(tail -n 5 "$tmp/out")"
line=$(jq -r '.restore_failed // empty' "$run_dir/steps/restorefail/results-history-listener.json")
{ [ -n "$line" ] && [[ $line == *"ENVOY_GITHUB_BODIES-"* ]] &&
  grep -qF "kubectl -n $ns set env deployment/listener ENVOY_GITHUB_BODIES-" "$tmp/out"; } ||
  fail "a restore that failed is not recorded with the command that puts the setting back: $(cat "$run_dir/steps/restorefail/results-history-listener.json" 2>/dev/null)"
pass "a listener that refuses ENVOY_GITHUB_BODIES=on stops the run before any job of the results history, and a restore that fails is recorded with the command that puts the setting back, leaving the run's own exit status"
}

part_results_history_flag_refusals() {

local bad flags words main_image
results_history_bare "$tmp/root-results-history-flag-refusals"
main_image=ghcr.io/cybermonklabs/legion/envoy@sha256:$(image_digest_of "$results_history_main")
for bad in "--results-history --merges-per-day 100|--results-history|--merges-per-day" \
  "--results-history-main-commit $results_history_main|--results-history-main-commit|--results-history" \
  "--results-history --results-history-main-image $main_image|--results-history-main-image|--results-history-main-commit" \
  "--results-history --results-history-main-commit cafe|--results-history-main-commit 'cafe'" \
  "--results-history --results-history-main-commit $results_history_main --results-history-main-image $main_image|--results-history-main-image|LOADTEST_CLUSTER_IN_CLUSTER" \
  "--results-fill sometimes|--results-fill 'sometimes'" \
  "--results-fill at-minute:2|--results-fill 'at-minute:2'|--duration 2m" \
  "--results-history --results-fill at-minute:x|--results-fill 'at-minute:x'"; do
  read -r -a flags <<<"${bad%%|*}"
  IFS='|' read -r -a words <<<"${bad#*|}"
  run_cluster replay-mix --namespace "$ns" bad "${results_history_args[@]}" "${flags[@]}"
  { ((RC != 0)) && results_history_names "$tmp/out" "${words[@]}"; } ||
    fail "replay-mix took ${bad%%|*}, or its refusal does not name ${words[*]}: exit $RC: $(tail -n 3 "$tmp/out")"
done
LOADTEST_CLUSTER_IN_CLUSTER=1 run_cluster replay-mix --namespace "$ns" bad "${results_history_args[@]}" --results-history --results-history-main-commit "$results_history_main"
{ ((RC != 0)) && results_history_names "$tmp/out" --results-history-main-image "$results_history_main"; } ||
  fail "in-cluster replay-mix took a main commit with no image, or its refusal does not name the image flag and the commit: exit $RC: $(tail -n 3 "$tmp/out")"
[ ! -s "$fake/kubectl-count" ] || fail "a refused replay-mix called kubectl: $(cat "$fake/kubectl.log")"
pass "replay-mix refuses, before any kubectl call, naming the flag and value it refuses: --results-history beside --merges-per-day, its main flags without it or each other, a main commit that is no sha, a main image outside in-cluster mode and none in it, and --results-fill other than before-window, off or a whole minute of the window"
}

part_results_history_no_fake() {

local bad flags words
results_history_state "$tmp/root-results-history-no-fake" no-fake
for bad in "--results-history|--results-history|--github-fake" "--results-fill off --results-history|--results-history|--github-fake" \
  "--results-fill before-window|--results-fill before-window|--github-fake"; do
  read -r -a flags <<<"${bad%%|*}"
  IFS='|' read -r -a words <<<"${bad#*|}"
  run_cluster replay-mix --namespace "$ns" nofake "${results_history_args[@]}" "${flags[@]}"
  { ((RC != 0)) && results_history_names "$tmp/out" "${words[@]}" && [ ! -d "$run_dir/steps/nofake" ] && ! grep -q -- '-nofake ' "$fake/runner-starts" 2>/dev/null; } ||
    fail "replay-mix on a copy with no GitHub fake took ${bad%%|*}, made its step or started a job, or its refusal does not name ${words[*]}: exit $RC: $(tail -n 3 "$tmp/out")"
done
pass "on a copy with no GitHub fake, replay-mix refuses --results-history and a --results-fill other than off before it makes its step or starts a job, naming the flag and --github-fake"
}

part_results_history_outside_pod() {

results_history_state "$tmp/root-results-history-outside-pod" cloudsql
export "${dsn_sentinel_env[@]}"
run_cluster replay-mix --namespace "$ns" outside "${results_history_args[@]}" --results-history
{ ((RC != 0)) && results_history_names "$tmp/out" "--results-fill before-window" "--results-fill off" && [ ! -d "$run_dir/steps/outside" ] &&
  ! grep -q -- '-outside ' "$fake/runner-starts" 2>/dev/null; } ||
  fail "replay-mix on a database outside the pod took the fill before the window, or its refusal does not name the placement and off: exit $RC: $(tail -n 3 "$tmp/out")"
pass "on a database outside the copy's Postgres pod, replay-mix --results-history refuses the fill before the window before it makes its step or starts a job, naming the placement and off"
}

part_results_history_tenfold_outside() {

results_history_bare "$tmp/root-results-history-tenfold-outside"
export "${dsn_sentinel_env[@]}"
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${copy_args[@]}" "${results_history_args[@]}" \
  --github-fake 0 --github-fake-image "$results_history_fimg" --merge-window-no-record "the test's merge window worker has no record of the day" \
  --webhook-no-record "the test's day holds no delivery" --results-history
{ ((RC != 0)) && results_history_names "$tmp/out" "--results-fill before-window" "--database cloudsql" && no_create && [ ! -s "$fake/kubectl-count" ]; } ||
  fail "tenfold --database cloudsql took --results-history's fill, called kubectl before refusing it, or its refusal does not name the placement and the database: exit $RC: $(tail -n 3 "$tmp/out")"
pass "tenfold --database cloudsql --results-history refuses the fill before the window before any kubectl call, naming the placement and the database"
}

part_results_history_run_job() {

local bad flags words main_image wrong job
results_history_bare "$tmp/root-results-history-run-job"
main_image=ghcr.io/cybermonklabs/legion/envoy@sha256:$(image_digest_of "$results_history_main")
wrong=ghcr.io/cybermonklabs/legion/envoy@sha256:$(image_digest_of "$commit_ok")
job=(run-job --name results-history-job --namespace "$ns" --image "$results_history_fimg" --active-deadline-seconds 3600 -- tenfold --namespace "$ns" --dispatch-commit "$commit_ok" --results-history)
run_cluster "${job[@]}" --results-history-main-commit "$results_history_main" --results-history-main-image "$main_image" --results-fill at-minute:5
((RC == 0)) || fail "run-job with the main capture's flags exited $RC: $(tail -n 3 "$tmp/out")"
jq -e --arg c "$results_history_main" --arg i "$main_image" '.items[] | select(.kind == "Job") | .spec.template.spec.containers[0].args
  | index(["--results-history"]) != null and index(["--results-history-main-commit", $c]) != null
    and index(["--results-history-main-image", $i]) != null and index(["--results-fill", "at-minute:5"]) != null' "$tmp/out" >/dev/null ||
  fail "run-job did not pass the results history's flags through to the Job: $(cat "$tmp/out")"
for bad in "--results-history-main-commit $results_history_main|--results-history-main-image|$results_history_main" \
  "--results-history-main-image $main_image|--results-history-main-image|--results-history-main-commit" \
  "--results-history-main-commit $results_history_main --results-history-main-image $wrong|'$wrong'|$main_image" \
  "--results-history-main-commit $results_history_main --results-history-main-image $main_image --results-history-main-image $main_image|--results-history-main-image"; do
  read -r -a flags <<<"${bad%%|*}"
  IFS='|' read -r -a words <<<"${bad#*|}"
  run_cluster "${job[@]}" "${flags[@]}"
  { ((RC != 0)) && results_history_names "$tmp/out" "${words[@]}" && ! grep -q '"kind"' "$tmp/out"; } ||
    fail "run-job printed a Job for ${bad%%|*}, or its refusal does not name ${words[*]}: exit $RC: $(tail -n 3 "$tmp/out")"
done
pass "run-job passes the results history's flags to the Job and refuses, printing no manifest and naming the flag and value, a main commit with no image, an image with no commit, another commit's image and a flag given twice"
}
