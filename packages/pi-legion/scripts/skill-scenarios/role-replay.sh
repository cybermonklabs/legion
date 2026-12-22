#!/usr/bin/env bash
# Variables and functions belong to the calling rig.sh.
# shellcheck disable=SC2034,SC2154

role_replay_case() {
  local -a ids=()
  IFS=, read -ra ids <<<"${SKILL_SCENARIOS_ROLE_REPLAY_CASE:-${SKILL_SCENARIOS_ROLE_REPLAY_CASES:-}}"
  bun "$here/role-replay.ts" cases "${ids[@]}"
}

role_replay_arm() {
  bun "$here/role-replay.ts" arm "$1"
}

role_replay_cell() {
  local arm
  arm=$(role_replay_arm "$1") || return
  bun "$here/role-replay.ts" cell "$work" "$2" "$arm" "$1" "$3"
}

role_replay_services() {
  if [ -z "${SKILL_SCENARIOS_NATS_URL:-}" ] || given_services; then
    services_up 1
    return
  fi
  local endpoint endpoint_host nats_port nats_at
  endpoint=$(nats_endpoint "$SKILL_SCENARIOS_NATS_URL") ||
    fail "give role-replay a scratch JetStream server on loopback"
  endpoint_host=${endpoint% *}
  nats_port=${endpoint##* }
  nats_at=$endpoint
  nats_url=$SKILL_SCENARIOS_NATS_URL
  until_true 60 "scratch NATS to send its INFO line" nats_ready "$endpoint_host" "$nats_port"
  evidence=$S
  listener_up
  {
    echo "ENVOY_URL=http://127.0.0.1:$envoy_port"
    echo "ENVOY_NATS_URL=$nats_url"
    echo "ENVOY_TOKEN_FILE=$S/envoy-token"
  } | owner_only "$services_env"
}

batch_role_replay() {
  local count=$1 cases=$2 label arm id n a status i
  local parallel=${SKILL_SCENARIOS_PARALLEL:-1}
  local -a ids labels=("${@:3}") arms=() running=()
  local -A next=()
  [[ $parallel =~ ^[123]$ ]] || fail "role-replay takes one to three concurrent runs"
  mapfile -t ids <<<"$cases"
  for label in "${labels[@]}"; do
    load_label "$label"
    [ -d "$co/node_modules" ] || fail "$co needs bun install --frozen-lockfile before its Dispatch parser can run"
    arm=$(role_replay_arm "$label") || return
    arms+=("$arm")
    for id in "${ids[@]}"; do
      run_name role-replay "$id-$arm" "$label" 1 >/dev/null
      next[$id/$label]=$(next_run "role-replay-$id-$arm" "$label")
    done
  done
  lock_services
  batch_scenario='role-replay'
  on_exit stop_batch
  role_replay_services
  start=$(date +%s)
  (
    for ((i = 1; i <= count; i++)); do
      for id in "${ids[@]}"; do
        for a in "${!labels[@]}"; do
          label=${labels[a]}
          arm=${arms[a]}
          n=${next[$id/$label]}
          next[$id/$label]=$((n + 1))
          (
            status=0
            SKILL_SCENARIOS_ROLE_REPLAY_ARM=$arm SKILL_SCENARIOS_ROLE_REPLAY_CASE=$id \
              bash "$here/rig.sh" run role-replay "$label" "$n" "$i" "$start" || status=$?
            if [ "$status" != 0 ]; then
              scored_rig_error "role-replay-$id-$arm-$label-$n" "$label" "$id-$arm" "replay launch returned $status" role-replay
              bun "$here/role-replay.ts" failed "$maps/runs/role-replay-$id-$arm-$label-$n" "role-replay-$id-$arm-$label-$n"
              [ "${SKILL_SCENARIOS_SMOKE:-}" != 1 ] || exit "$status"
            fi
          ) &
          running+=("$!")
          if [ "${#running[@]}" -ge "$parallel" ]; then
            wait "${running[0]}" || exit $?
            running=("${running[@]:1}")
          fi
        done
      done
    done
    for a in "${running[@]}"; do wait "$a" || exit $?; done
  ) &
  runs_pid=$!
  wait "$runs_pid"
}

role_replay_env() {
  echo "PATH=$R/bin:$PATH"
  echo "LEGION_GH_PATH=$R/bin/gh"
  echo "GH_REPO=$2"
  # The Envoy plugin can prepend its own Dispatch entry to the inherited PATH.
  # shellcheck disable=SC2016
  printf 'PI_SHELL_PREFIX=export PATH=%q:"$PATH"; hash -r &&\n' "$R/bin"
  echo "DISPATCH_URL=http://127.0.0.1:$1"
  echo "DISPATCH_TOKEN_FILE=$work/services/dispatch-token"
  echo "SKILL_SCENARIO_CHECKOUT=$co"
}

run_role_replay() {
  local name=$1 id=${2%%-*} key tree role project port phase repo timeout_seconds bun_real started_ms group
  # A replay measures one turn even when the model leaves the phase unfinished.
  local rpc_reports_activity=0
  timeout_seconds=${SKILL_SCENARIOS_TURN_TIMEOUT:-${SKILL_SCENARIOS_TIMEOUT:-1500}}
  base_env "$R/bin" "$R/tmp"
  bun "$here/role-replay.ts" prepare "$co" "$R" "$id" || fail "could not prepare replay case $id"
  read -r key project tree role < <(jq -r '[.key,.project,.tree,.role] | @tsv' "$R/replay-pane.json")
  local replay_lock replay_lock_fd
  mkdir -p "$work/role-replay-locks"
  # Two arms using the same Envoy claim must not replace each other's role holder.
  if [ "$role" = controller ]; then replay_lock=$project-controller; else replay_lock=$key-$role; fi
  exec {replay_lock_fd}>"$work/role-replay-locks/$replay_lock"
  flock "$replay_lock_fd"
  repo=$(jq -r '.fixtureIssue.repository // empty | if type == "object" then .full_name // empty else . end' "$R/daemon-world.json")
  repo=${repo:-$worker_repo}
  phase=$(jq -r '.phase // empty' "$R/daemon-world.json")
  group=${SKILL_SCENARIOS_ROLE_REPLAY_GROUP:-$(jq -er --arg id "$id" '.[] | select(.id == $id) | .group' "$here/worlds/role-replay/cases.json")}
  standins
  pod_standins credentials
  bun_real=$(bun -e 'console.log(process.execPath)')
  {
    printf '#!/usr/bin/env bash\nexec %q --no-install --no-env-file %q "$@"\n' "$bun_real" "$here/role-replay-dispatch.ts"
  } >"$R/bin/dispatch"
  {
    printf '#!/usr/bin/env bash\nexec %q --no-install --no-env-file %q production %q "$@"\n' "$bun_real" "$here/role-replay.ts" "$R"
  } >"$R/bin/curl"
  chmod +x "$R/bin/dispatch" "$R/bin/curl"
  : >"$R/dispatch-calls.jsonl"
  : >"$R/daemon-actions.jsonl"
  cat "$services_env" >>"$R/pane.env"
  if [ "$role" = controller ]; then
    owner_daemon "$project" controller --label "$co" --replay "$R/daemon-world.json"
    mkdir -p "$R/texts" "$R/state"
    : >"$R/instructions.md"
    LAUNCH_NATS_URL=$(service_value ENVOY_NATS_URL) jq -n \
      --arg project "$project" --arg daemon "http://127.0.0.1:$port" --arg state "$R/state" \
      --arg workspace "$R/cwd" --arg envoy "$(service_value ENVOY_URL)" \
      --arg token "$(service_value ENVOY_TOKEN_FILE)" --arg boot "$R/secrets/boot" \
      --arg gh "$R/bin/gh" --arg path "$R/bin:$PATH" --arg repo "$repo" \
      --arg instructions "$R/instructions.md" '{project: $project, stateDir: $state, workspace: $workspace,
      daemonUrl: $daemon, envoyUrl: $envoy, envoyTokenFile: $token, natsUrls: [$ENV.LAUNCH_NATS_URL],
      bootTokenFile: $boot, ghToken: "rig-gh-token", ghPath: $gh, path: $path,
      claim: {role: "controller"}, repository: $repo, defaultBranch: "main", instructionsFile: $instructions}' |
      owner_only "$R/texts/launch-request.json"
    (cd "$co/packages/daemon" && umask 077 &&
      RIG_TEXTS_REQUEST=$R/texts/launch-request.json RIG_TEXTS_ANSWER=$R/texts/launch-answer.json \
        go test ./internal/daemon -run '^TestRigLaunch$' -count=1 >"$R/texts/label-texts.log" 2>&1) ||
      fail "the controller's pane could not launch; see $R/texts/label-texts.log"
    launch_env "$R/texts/launch-answer.json" >>"$R/pane.env"
  else
    local -a phase_arg=()
    [ -z "$phase" ] || phase_arg=("$phase")
    owner_daemon "${project,,}" "$key" "$role" "$repo" main "${phase_arg[@]}" \
      --tree "$tree" --label "$co" --replay "$R/daemon-world.json"
    bun "$here/worker-pane.ts" "$R" "$R/pane.env" "$port" "$profile" "${project,,}" "$key" "$role" "$co" "$R" "$R/bin/gh"
    cat "$R/worker.env" >>"$R/pane.env"
  fi
  role_replay_env "$port" "$repo" >>"$R/pane.env"
  if [ "${SKILL_SCENARIOS_SMOKE:-}" = 1 ]; then
    SKILL_SCENARIO_RUN=$R SKILL_SCENARIO_CHECKOUT=$co "$R/bin/dispatch" read --issue "$key" >"$R/dispatch-smoke.txt"
  fi
  route_scored_model "$name" "${SKILL_SCENARIOS_TIMEOUT:-1500}"
  started_ms=$(date +%s%3N)
  launch_rpc "$timeout_seconds" "$R/prompt.txt" --
  capture_controller_envoy "$started_ms" "$R/envoy-sent.jsonl"
  bun "$here/role-replay.ts" collect "$R" "$name" "$group" || fail "could not collect $name"
}
