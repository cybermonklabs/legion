#!/usr/bin/env bash









set -Eeuo pipefail
# shellcheck source-path=SCRIPTDIR source=lib/subreaper.sh
. "$(dirname "$0")/lib/subreaper.sh"

usage() {
  printf '%s\n' 'usage: single-node-acceptance.sh --scenario two-merges|counter-control|architect-a2|architect-a2-e3|architect-a2-e4|engine-events|merger-submits|engine-delivery --source CHECKOUT [--kit DIR] [--expect EXPECTATION]' \
    '  two-merges:      --expect refused (register_plan refuses the plan) or two-merges' \
    '  counter-control: the counter'\''s own controls; takes no --expect' \
    '  architect-a2: one A2 issue, one protected merge and a verified close' \
    '  architect-a2-e3: two A2 deliveries, exact checkouts, and a real failing gate and fix' \
    '  engine-events:  prove the daemon broker read and the NATS engine grant; takes no --expect' \
    '  merger-submits: prove protected train delivery, or --expect held to withhold the bot check' \
    '  engine-delivery: prove independent readiness, delivery and close on the protected train'
  printf '%s\n' '  architect-a2-e4: prove keyed attempts, cancellation, waits, sub-owners and handover; takes no --expect'
  printf '%s\n' '  E7 fixture rows: use engine-cases.sh CASE --help'
}
scenario='' source_root='' kit='' expect=''
while [ "$#" -gt 0 ]; do
  case "$1" in
    --help) usage; exit 0 ;;
    --scenario | --source | --kit | --expect)
      [ "$#" -ge 2 ] || { usage >&2; exit 2; }
      case "$1" in
        --scenario) scenario=$2 ;;
        --source) source_root=$2 ;;
        --kit) kit=$2 ;;
        --expect) expect=$2 ;;
      esac
      shift 2 ;;
    *) usage >&2; exit 2 ;;
  esac
done
case "$scenario:$expect" in
  two-merges:refused | two-merges:two-merges | counter-control: | architect-a2: | architect-a2-e3: | architect-a2-e4: | engine-events: | merger-submits: | merger-submits:held | engine-delivery:) ;;
  v-start-once:retired-routes | v-start-once:legacy-status-control | v-tree-stop:local-tree | v-engine-admission-grant:one-slot | v-engine-admission-grant:grant-boundary | v-engine-admission-grant:status-only | v-engine-admission-grant:stop-at-receipt | v-engine-admission-grant:boot-repair | v-engine-issue-slots:committed-rank | v-engine-issue-slots:wait-retains-slot | v-engine-legacy-replacements:blocker-gap | v-engine-legacy-replacements:rank-gap | v-engine-capacity-notice:overdue-deadline | v-unplanned-takeover:adopted-admission) ;;
  *) usage >&2; exit 2 ;;
esac
[ -d "$source_root/packages/daemon" ] || { echo "--source must name a Legion checkout" >&2; exit 2; }
source_root=$(cd "$source_root" && pwd -P)

engine_grants=no
case $scenario in
  engine-events) engine_grants=yes ;;
  v-*) [ "$expect" = legacy-status-control ] || engine_grants=yes ;;
esac
root=$(cd "$(dirname "$0")/../.." && pwd)
check=setup
fail() { printf 'FAIL %s: %s\n' "$check" "$*" >&2; exit 1; }
if [[ $scenario == merger-submits || $scenario == engine-delivery ]]; then
  # shellcheck source-path=SCRIPTDIR source=lib/rig-train.sh
  . "$root/scripts/e2e/lib/rig-train.sh"
  train_require_inputs
fi
work=$(mktemp -d "${TMPDIR:-/tmp}/legion-sna.$$.XXXXXXXX")
evidence=${SINGLE_NODE_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-sna-evidence.XXXXXXXX")}
mkdir -p "$evidence/logs" "$evidence/transcripts" "$evidence/runs"
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
export LEGION_E2E_RUN=$work
ok=



run_word=$(head -c 4 /dev/urandom | od -An -tx1 | tr -d ' \n')
project=
ptoken=
profile="legion-sna-$$-$(date +%s)"
state="$work/state"
omp_home="$work/omp-home"
profile_agent="$omp_home/.omp/profiles/$profile/agent"
repo=${SINGLE_NODE_REPOSITORY:-sjawhar/legion-smoke}
pg_container="legion-sna-pg-$run_word-$$"
compose_project="legion-sna-$run_word-$$"
listener_container="legion-sna-listener-$run_word-$$"
rig_admission_cap=1
rig_dispatch_daemon_url=''
e7_gap_fault=''
envoy_compose_file=
envoy_compose_started=
envoy_compose_answered=
rig_postgres_id=
rig_postgres_creating=
teardown_done=
teardown_status=0
pg_url=
daemon_pid=
dispatch_pid=
daemon_keeper_pid=
relay_pid=
runner_active=
runner_active_dir=
port_daemon=
port_listener=
port_dispatch=
port_pg=
port_nats=


nats_host=
listener_host=
dispatch_base=

dispatch_actor=
rig_path=$PATH
issue=
run_dir=
run_dirs=()
timeout_hook=

begin() { check=$1; printf '== %s\n' "$check"; }
note() { printf '   %s\n' "$*"; }
pass() { printf 'ok %s\n' "$check"; }
# shellcheck source-path=SCRIPTDIR source=lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/rig-services.sh
. "$root/scripts/e2e/lib/rig-services.sh"
# shellcheck source-path=SCRIPTDIR source=lib/dispatch-identity.sh
. "$root/scripts/e2e/lib/dispatch-identity.sh"
# shellcheck source-path=SCRIPTDIR source=lib/dispatch-broker.sh
. "$root/scripts/e2e/lib/dispatch-broker.sh"
# shellcheck source-path=SCRIPTDIR source=lib/omp-home.sh
. "$root/scripts/e2e/lib/omp-home.sh"
# shellcheck source-path=SCRIPTDIR source=lib/workflow.sh
. "$root/scripts/e2e/lib/workflow.sh"
# shellcheck source-path=SCRIPTDIR source=lib/architect-a2.sh
. "$root/scripts/e2e/lib/architect-a2.sh"
# shellcheck source-path=SCRIPTDIR source=lib/architect-a2-e3.sh
. "$root/scripts/e2e/lib/architect-a2-e3.sh"
# shellcheck source-path=SCRIPTDIR source=engine-cases/architect-a2-e4.sh
. "$root/scripts/e2e/engine-cases/architect-a2-e4.sh"
# shellcheck source-path=SCRIPTDIR source=lib/merger-train-case.sh
. "$root/scripts/e2e/lib/merger-train-case.sh"
if [ "$scenario" = engine-delivery ]; then
  . "$root/scripts/e2e/lib/engine-delivery-case.sh"
fi
# shellcheck source-path=SCRIPTDIR source=lib/leftovers.sh
. "$root/scripts/e2e/lib/leftovers.sh"
# shellcheck source-path=SCRIPTDIR source=lib/model-endpoint.sh
. "$root/scripts/e2e/lib/model-endpoint.sh"
# shellcheck source-path=SCRIPTDIR source=../../packages/envoy/scripts/lib/nats-host.sh
. "$root/packages/envoy/scripts/lib/nats-host.sh"
unset DISPATCH_TOKEN






session_unsets=()
while IFS= read -r name; do session_unsets+=(-u "$name"); done < <(session_environment_names)
for name in $(compgen -e); do
  case $name in NATS_*) session_unsets+=(-u "$name") ;; esac
done
if [[ $scenario == merger-submits || $scenario == engine-delivery ]]; then
  session_unsets+=(-u GOOGLE_APPLICATION_CREDENTIALS)
fi







stop_agents() {
  local -a panes=()
  local pane listed survived=''
  stop_pid "$relay_pid"
  relay_pid=
  stop_pid "$daemon_pid"
  daemon_pid=
  [ -n "$ptoken" ] || return 0
  if ! listed=$(TMUX_TMPDIR="$work/tmux" tmux -L "legion-$ptoken" list-panes -a -F '#{pane_pid}' 2>&1); then
    if TMUX_TMPDIR="$work/tmux" tmux -L "legion-$ptoken" has-session >/dev/null 2>&1; then
      printf "the run's tmux server answers, but its panes could not be listed: %s\n" "$listed" >&2
      return 1
    fi
    listed=
  fi

  mapfile -t panes < <(grep -E '^[0-9]+$' <<<"$listed" | awk '$1 > 1' || true)
  for pane in "${panes[@]}"; do kill -TERM -- "-$pane" 2>/dev/null || true; done
  for _ in $(seq 20); do
    for pane in "${panes[@]}"; do kill -0 -- "-$pane" 2>/dev/null && break; pane=; done
    [ -n "${pane:-}" ] || break
    sleep 0.5
  done
  for pane in "${panes[@]}"; do kill -KILL -- "-$pane" 2>/dev/null || true; done
  TMUX_TMPDIR="$work/tmux" tmux -L "legion-$ptoken" kill-server >/dev/null 2>&1 || true


  for _ in $(seq 10); do
    survived=''
    for pane in "${panes[@]}"; do
      ps -o stat= -g "$pane" 2>/dev/null | awk '$1 !~ /^Z/ { alive = 1 } END { exit !alive }' && survived+=" $pane"
    done
    [ -n "$survived" ] || break
    sleep 0.5
  done
  [ -z "$survived" ] || printf 'pane process group(s)%s survived KILL\n' "$survived" >&2
  [ -z "$survived" ]
}




remove_run_github() {
  local dir failed=0
  for dir in "${run_dirs[@]}"; do
    if [ ! -f "$dir/cleanup.json" ] && ! runner_in "$dir" cleanup --abort >>"$evidence/logs/cleanup.log" 2>&1; then
      printf 'the runner could not clean up %s (logs/cleanup.log)\n' "$dir" >&2
      failed=1
    fi
  done
  github_read_back || failed=1
  return "$failed"
}





stop_runner() {
  [ -n "$runner_active" ] || return 0
  kill -TERM "$runner_active" 2>/dev/null || true
  for _ in $(seq 20); do
    kill -0 "$runner_active" 2>/dev/null || break
    sleep 0.5
  done
  kill -KILL "$runner_active" 2>/dev/null || true
  wait "$runner_active" 2>/dev/null || true
  if kill -0 "$runner_active" 2>/dev/null; then
    printf 'the runner %s survived KILL, so its lock in %s is not taken\n' "$runner_active" "$runner_active_dir" >&2
    return 1
  fi
  [ ! -d "$runner_active_dir/.lock" ] || rmdir "$runner_active_dir/.lock"
  runner_active=
}






github_read_back() {
  local dir record key listed owned number state failed=0
  for dir in "${run_dirs[@]}"; do
    record=$dir/cleanup.json
    [ -f "$record" ] || record=$dir/manifest.json
    if ! key=$(jq -er .issue "$record" 2>/dev/null); then
      printf '%s holds no cleanup record or manifest naming its issue\n' "$dir" >&2
      failed=1
      continue
    fi
    if ! listed=$(timeout 60 gh api "repos/$repo/git/matching-refs/heads/legion/$key" --jq '.[].ref'); then
      printf 'could not list the branches of %s on %s\n' "$key" "$repo" >&2
      failed=1
      continue
    fi
    owned=$(grep -E "^refs/heads/legion/$key(\.|\$)" <<<"$listed" || true)
    if [ -n "$owned" ]; then
      printf "%s still holds %s's branches: %s\n" "$repo" "$key" "${owned//$'\n'/ }" >&2
      failed=1
    fi
    for number in $(jq -r '.pulls[]' "$record"); do
      if ! state=$(timeout 60 gh api "repos/$repo/pulls/$number" --jq .state); then
        printf 'could not read #%s of %s\n' "$number" "$repo" >&2
        failed=1
      elif [ "$state" != closed ]; then
        printf '#%s of %s is %s, not closed\n' "$number" "$repo" "$state" >&2
        failed=1
      fi
    done
  done
  return "$failed"
}




remove_container() {
  local ref=$1 attempt out
  for attempt in 1 2 3 4 5 6; do
    docker rm -f -v "$ref" >/dev/null 2>&1 || true
    if out=$(docker container inspect "$ref" 2>&1 >/dev/null); then
      :
    elif [[ ${out,,} == *"no such container"* ]]; then
      return 0
    else
      printf 'docker could not say whether %s is gone: %s\n' "$ref" "$out" >&2
    fi
    [ "$attempt" = 6 ] || sleep 10
  done
  printf 'docker still holds %s\n' "$ref" >&2
  return 1
}






remove_postgres() {
  if [ -n "$rig_postgres_id" ]; then
    remove_container "$rig_postgres_id"
    return $?
  fi
  [ -n "$rig_postgres_creating" ] || return 0
  remove_container "$pg_container" || true
  printf 'docker answered no id for the create of %s, so whether docker holds or makes it after this teardown is unknown: check docker ps -a --filter name=%s\n' \
    "$pg_container" "$pg_container" >&2
  return 1
}




remove_envoy() {
  local containers volumes images
  [ -n "$envoy_compose_started" ] || return 0
  docker logs "$listener_container" >"$evidence/logs/listener.log" 2>&1 || true
  ENVOY_IMAGE_TAG=unused ENVOY_MACHINE_ID=unused envoy_compose down -v --rmi local --remove-orphans --timeout 30 \
    >>"$evidence/logs/envoy-compose.log" 2>&1 ||
    printf 'docker compose down of %s failed (logs/envoy-compose.log)\n' "$compose_project" >&2
  if ! containers=$(docker ps -aq --filter "label=com.docker.compose.project=$compose_project") ||
    ! volumes=$(docker volume ls -q --filter "label=com.docker.compose.project=$compose_project") ||
    ! images=$(docker image ls -q --filter "reference=$compose_project-*"); then
    printf 'docker could not list what compose project %s holds\n' "$compose_project" >&2
    return 1
  fi
  [ -z "$containers$volumes$images" ] || {
    printf 'docker still holds compose project %s: %s\n' "$compose_project" \
      "${containers//$'\n'/ } ${volumes//$'\n'/ } ${images//$'\n'/ }" >&2
    return 1
  }
  [ -n "$envoy_compose_answered" ] || {
    printf 'docker compose up of %s never answered, so whether docker makes its containers after this teardown is unknown: check docker ps -a --filter label=com.docker.compose.project=%s\n' \
      "$compose_project" "$compose_project" >&2
    return 1
  }
}





teardown() {
  local failed=0 attempt swept
  [ -z "$teardown_done" ] || return "$teardown_status"
  teardown_done=1
  rm -f "$work/agent-model-key" "$work/agent-key-header" "$work/store-dsn"
  rm -rf "$work/model-gateway-key"
  stop_agents || { failed=1; echo "teardown: the run's agents were not all stopped (above)" >&2; }
  stop_runner || { failed=1; echo "teardown: the runner the driver waited on was not stopped (above)" >&2; }
  remove_run_github || { failed=1; echo "teardown: the run's GitHub objects were not all removed (above)" >&2; }
  if [[ $scenario == engine-delivery ]]; then
    engine_delivery_remove_refs || { failed=1; echo "teardown: a delivery fixture ref or pull request was not removed" >&2; }
  fi
  stop_pid "$dispatch_pid"
  if [[ $scenario == merger-submits || $scenario == engine-delivery ]]; then
    stop_pid "${merge_window_pid:-}"
    if [ "${#run_dirs[@]}" -gt 0 ]; then
      train_remove_stage_refs || { failed=1; echo "teardown: merge train refs were not all removed (logs/train-cleanup.log)" >&2; }
    fi
  fi
  stop_pid "$dispatch_identity_issuer_pid"
  stop_pid "$dispatch_broker_pid"
  stop_pid "${e3_webhooks_pid:-}"
  stop_pid "${e3_merge_window_pid:-}"
  stop_pid "${dispatch_github_pid:-}"
  stop_pid "$daemon_keeper_pid"





  for attempt in 1 2 3; do
    swept=0
    stop_marked_processes "$work" && break
    swept=$?
    echo "the run's sweep of its own processes failed (stop_marked_processes exited $swept, attempt $attempt of 3)" >&2
    [ "$attempt" = 3 ] || sleep 10
  done
  [ "$swept" = 0 ] || { failed=1; echo "teardown: the run's processes were not all stopped (above)" >&2; }

  github_read_back || { failed=1; echo "teardown: GitHub holds the run's objects after the sweep (above)" >&2; }
  remove_envoy || { failed=1; echo "teardown: compose project $compose_project was not all removed (above)" >&2; }
  remove_postgres || { failed=1; echo "teardown: the Postgres container was not removed (above)" >&2; }
  [ ! -d "$profile_agent/sessions" ] || cp -a "$profile_agent/sessions/." "$evidence/transcripts/" 2>/dev/null
  rm -rf "$work/model-gateway-cache"
  release_nats_host
  teardown_status=$failed
  return "$failed"
}

cleanup() {
  local status=$? removed=0
  set +e
  trap 'printf "cleanup warning: line %s exited %s\n" "$LINENO" "$?" >&2' ERR
  teardown || removed=$?
  if [ -n "${ok:-}" ] && [ "$removed" = 0 ]; then rm -rf "$work"; else printf "the run's scratch workspace is %s\n" "$work" >&2; fi
  printf "the run's evidence is %s\n" "$evidence" >&2
  if [ "$removed" != 0 ]; then
    echo "single-node acceptance: FAIL (teardown: what the run made was not all removed, above)" >&2
    exit "$((status == 0 || status == 3 ? 1 : status))"
  fi
  return 0
}
trap cleanup EXIT
trap 'printf "FAIL %s: line %s exited %s: %s\n" "$check" "$LINENO" "$?" "$BASH_COMMAND" >&2' ERR
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM


free_port() { python3 -c 'import socket, sys; s = socket.socket(); s.bind((sys.argv[1], 0)); print(s.getsockname()[1])' "$nats_host"; }

envoy_compose() {
  docker compose -p "$compose_project" -f "$envoy_compose_file" -f "$work/envoy.compose.yml" "$@"
}





build_envoy_image() {
  local commit label
  commit=$(git -C "$source_root" rev-parse HEAD) || fail "--source is no git checkout"
  [ -z "$(git -C "$source_root" status --porcelain)" ] ||
    fail "--source holds changes no commit holds, so an Envoy image of it would carry them under $commit"
  envoy_image=legion-sna-envoy:$commit
  if ! docker image inspect "$envoy_image" >/dev/null 2>&1; then
    note "building $envoy_image from --source's packages/envoy/docker/Dockerfile (logs/envoy-image.log)"
    docker build -f "$source_root/packages/envoy/docker/Dockerfile" --build-arg "LEGION_COMMIT=$commit" \
      -t "$envoy_image" "$source_root" >"$evidence/logs/envoy-image.log" 2>&1 ||
      fail "the Envoy image of $commit did not build; see logs/envoy-image.log"
  fi
  label=$(docker image inspect -f '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$envoy_image") ||
    fail "docker could not read $envoy_image's labels"
  [ "$label" = "$commit" ] || fail "$envoy_image is labelled with revision '$label', not $commit"
  note "the listener image $envoy_image, labelled with --source's commit"
}










start_envoy() {
  local monitor config_arg='' config_mount=''
  envoy_compose_file=$source_root/packages/envoy/deploy/compose/single-node.compose.yml
  [ -f "$envoy_compose_file" ] || fail "--source holds no packages/envoy/deploy/compose/single-node.compose.yml"
  build_envoy_image
  port_nats=$(free_port)
  monitor=$(free_port)
  port_listener=$(free_port)
  [ "$port_nats" != "$monitor" ] && [ "$port_nats" != "$port_listener" ] && [ "$monitor" != "$port_listener" ] ||
    fail "the kernel gave the same free port twice ($port_nats, $monitor, $port_listener); run again"
  if [ "$engine_grants" = yes ]; then
    (cd "$source_root/packages/envoy" && go build -o "$work/single-node-engine" "$root/scripts/e2e/lib/single-node-engine.go")
    "$work/single-node-engine" render "$work" >"$work/engine-nats.json"
    config_arg=', --config=/etc/nats/engine-nats.json'
    printf -v config_mount '    volumes:\n      - "%s:/etc/nats/engine-nats.json:ro"' "$work/engine-nats.json"
  fi
  cat >"$work/envoy.compose.yml" <<EOF
services:
  nats:
    container_name: legion-sna-nats-$run_word-$$
    cpus: 1
    mem_limit: 512m
    command: [--name=envoy-nats, "--addr=$nats_host", "--port=$port_nats", "--http_port=$monitor", --jetstream, --store_dir=/data$config_arg]
$config_mount
    healthcheck:
      test: [CMD, wget, -q, -O, /dev/null, "http://$nats_host:$monitor/healthz?js-enabled-only=true"]
  buckets:
    container_name: legion-sna-buckets-$run_word-$$
    command: [buckets, create, "--nats=nats://$nats_host:$port_nats", --bucket=envoy_interests, --bucket=envoy_roles, --bucket=envoy_sessions, --bucket=envoy_known_sessions, --bucket=envoy_ci_state]
  listener:
    container_name: $listener_container
    image: $envoy_image
    pull_policy: never
    cpus: 2
    mem_limit: 1g
    healthcheck:
      test: [CMD, curl, -f, "http://$nats_host:$port_listener/healthz"]
    environment:
      ENVOY_LISTEN_HOST: "$nats_host"
      NATS_URLS: "nats://$nats_host:$port_nats"
      ENVOY_WEBHOOKS: github
      ENVOY_GITHUB_WEBHOOK_SECRET: \${ENVOY_GITHUB_WEBHOOK_SECRET:-}
      ENVOY_VERDICT_APP_ID: "$review_app_id"
EOF
  envoy_compose_started=1
  local up=0
  ENVOY_IMAGE_TAG=unused ENVOY_MACHINE_ID="legion-sna-$$" NATS_PORT="$port_nats" NATS_MONITOR_PORT="$monitor" \
    ENVOY_LISTENER_PORT="$port_listener" ENVOY_API_TOKEN="$(cat "$work/envoy-token")" \
    ENVOY_GITHUB_WEBHOOK_SECRET="$(cat "$work/webhook-secret")" \
    env "${dispatch_identity_listener_env[@]}" docker compose -p "$compose_project" -f "$envoy_compose_file" \
    -f "$work/envoy.compose.yml" up -d --wait --wait-timeout "$rig_service_wait" >>"$evidence/logs/envoy-compose.log" 2>&1 ||
    up=$?
  envoy_compose_answered=1
  [ "$up" = 0 ] || fail "the compose project $compose_project did not come up; see logs/envoy-compose.log"
  until_true 60 "the Envoy listener to answer /v1/sessions" listener_answers
  if [ "$engine_grants" = no ]; then
    local mounts
    [ ! -e "$work/single-node-engine" ] || fail "$scenario built the engine grant helper"
    mounts=$(docker container inspect --format '{{json .Mounts}}' "legion-sna-nats-$run_word-$$") ||
      fail "could not read the running NATS container's mounts"
    jq -e 'type == "array" and length > 0 and all(.[]; .Destination != "/etc/nats/engine-nats.json")' \
      <<<"$mounts" >/dev/null || fail "$scenario must start NATS without the engine grant configuration"
  fi
}

listener_answers() { curl -fsS -H "@$work/envoy-auth-header" "http://$listener_host:$port_listener/v1/sessions" >/dev/null; }




role_app_entry() {
  printf '  %s:\n    app_id: "%s"\n    token_command: %s\n' "$1" "$2" \
    "$(printf '%s%s' "$dispatch_broker_client_preamble" "$(app_token_command "$3")" | jq -Rs .)"
}



write_role_apps() {
  {
    printf 'github_apps:\n'
    role_app_entry implement "$implement_app_id" "$implement_app_secret"
    if [ "$one_app" = yes ]; then
      printf '  one_app_for_both_roles: true\n'
    else
      role_app_entry review "$review_app_id" "$review_app_secret"
    fi
  } >"$work/github-apps.yaml"
}

write_legion_config() {
  local out=${1:-"$work/legion.yaml"} runtime_token_file=${2:-}
  if [[ -z $runtime_token_file && ( ${scenario:-} == architect-a2 || ${scenario:-} == architect-a2-e3 || ${scenario:-} == architect-a2-e4 || ${scenario:-} == merger-submits || ${scenario:-} == engine-delivery ) ]]; then
    runtime_token_file=$work/architect-a2-runtime-credential
  fi
  # Resolve toolchain defaults before the daemon and its panes switch to their scratch HOME.
  local -a pane_env=("RUSTUP_HOME=${RUSTUP_HOME:-$HOME/.rustup}" "CARGO_HOME=${CARGO_HOME:-$HOME/.cargo}")
  [ -z "$model_base_url" ] || pane_env+=("ANTHROPIC_BASE_URL=$model_base_url")
  {
    if [ "$scenario" = architect-a2-e4 ]; then
      scratch_legion_config "$runtime_token_file" 3
    else
      scratch_legion_config "$runtime_token_file"
    fi
    cat "$work/github-apps.yaml"
    if [ "${scenario:-}" = architect-a2-e3 ]; then
      printf 'omp_launch_prefix: [%s, "launch"]\n' "$(jq -cn --arg path "$work/e3-observe" '$path')"
    fi
    scratch_pane_env "${pane_env[@]}"
  } >"$out"
}

start_daemon() {
  [ -n "$daemon_keeper_pid" ] || keep_port daemon_keeper port_daemon
  write_legion_config
  local -a daemon_seed=()
  if [ "$engine_grants" = yes ]; then
    daemon_seed=("NATS_DAEMON_NKEY_SEED_FILE=$work/nats-daemon.seed")
  fi
  case $expect in
    status-only|stop-at-receipt|boot-repair|overdue-deadline|wait-retains-slot) daemon_seed+=("LEGION_ENGINEFAULT_E7_DIR=$work/enginefault") ;;
    blocker-gap|rank-gap)
      local kind=issue.eligibility_changed
      [ "$expect" != rank-gap ] || kind=rank.committed
      daemon_seed+=("LEGION_ENGINEFAULT_DROP_EVENTS=${e7_gap_fault:+$kind:1}")
      daemon_seed+=("LEGION_ENGINEFAULT_POINT=${e7_gap_fault#recover}")
      ;;
  esac
  start_kept daemon daemon_keeper LEGION_LISTEN_FD -- \
    env \
    -u GH_PUBLIC_REPO_PAT "${app_key_unsets[@]}" "${session_unsets[@]}" -u ANTHROPIC_API_KEY \
    HOME="$omp_home" OMP_PROFILE="$profile" PATH="$(legion_path "$state" "$realbin:$rig_path")" \
    "${daemon_seed[@]}" "${dispatch_broker_daemon_env[@]}" "$kit/legion" start --config "$work/legion.yaml"
  await_start daemon "$daemon_pid" 180 "the Go daemon to answer /healthz" \
    curl -fsS --max-time 5 "http://127.0.0.1:$port_daemon/healthz"
  local seed_file status=0
  seed_file=$(env_of "$daemon_pid" NATS_DAEMON_NKEY_SEED_FILE) || status=$?
  case "$engine_grants:$status" in
    yes:0)
      [ "$seed_file" = "$work/nats-daemon.seed" ] || fail "$scenario daemon did not get its own NATS seed file"
      ;;
    no:1) ;;
    *:2) fail "could not read the running daemon's NATS seed setting" ;;
    *) fail "$scenario daemon started with the wrong NATS seed setting" ;;
  esac
}





fresh_project_key() {
  local key=''
  while [ "${#key}" -lt 8 ]; do
    key+=$(head -c 96 /dev/urandom | LC_ALL=C tr -dc 'A-Z0-9') || fail "could not sample a project key from /dev/urandom"
  done
  printf 'SN%s\n' "${key:0:8}"
}










runner_in() {
  local dir=$1 command=$2 finished status=0
  shift 2
  if [ "$BASHPID" = "$$" ] && [ -n "$relay_pid" ] && ! kill -0 "$relay_pid" 2>/dev/null; then
    relay_pid=
    fail "the GitHub relay stopped before the runner's $command: $(tail -n1 "$evidence/relay.jsonl" 2>/dev/null)"
  fi
  STAGING_RUN_TARGET=single-node STAGING_RUN_PROJECT="$project" STAGING_RUN_REPOSITORY="$repo" \
    STAGING_RUN_DISPATCH_URL="$dispatch_base" STAGING_RUN_SCRATCH_TOKEN="$(cat "$work/dispatch-token")" \
    bun "$root/scripts/e2e/staging-run.ts" "$command" --run-dir "$dir" "$@" &


  runner_active=$! runner_active_dir=$dir
  if [ "$BASHPID" = "$$" ] && [ -n "$relay_pid" ]; then
    wait -n -p finished "$runner_active" "$relay_pid" || status=$?
    if [ "$finished" != "$runner_active" ]; then
      relay_pid=
      fail "the GitHub relay stopped (exit $status) while the runner's $command ran: $(tail -n1 "$evidence/relay.jsonl" 2>/dev/null)"
    fi
  else
    wait "$runner_active" || status=$?
  fi
  runner_active=
  return "$status"
}
runner() { runner_in "$run_dir" "$@"; }



new_run() {
  local case=$1 spec=$2 plan=${3:-} verification=${4:-}
  run_dir=$evidence/runs/$case
  issue=$(runner create --case "$case" --spec-file "$spec" ${plan:+--plan-file "$plan"} \
    ${verification:+--verification-file "$verification"} | jq -er .issue) ||
    fail "the runner created no issue for $case"
  run_dirs+=("$run_dir")
  note "issue $issue ($case), runner directory $run_dir"
}

now() { date -u +%FT%T.%6NZ; }




count_writes() {
  local label=$1 line
  shift
  bun "$root/scripts/e2e/daemon-writes.ts" count --dsn-file "$work/store-dsn" --out "$evidence/counter/$label" "$@" \
    >"$evidence/counter/$label.txt" 2>&1 || true
  while IFS= read -r line; do note "$label: $line" >&2; done <"$evidence/counter/$label.txt"
  head -n1 "$evidence/counter/$label.txt"
}




architect_plan_answer() {
  local file
  file=$(claims_list | jq -er --arg issue "$issue" \
    '[.claims[] | select(.issue == $issue and .role == "architect" and (.sessionFile // "") != "")] | last | .sessionFile') || return 1
  bun "$root/scripts/e2e/lib/plan-answer.ts" "$file"
}



architect_failed() {
  claims_list | jq -e --arg issue "$issue" 'any(.claims[]; .issue == $issue and .role == "architect" and .state == "failed")' >/dev/null
}



plan_answered_or_architect_failed() { architect_plan_answer >/dev/null || architect_failed; }



agent_turns() {
  claims_list | jq -r '.claims[] | select((.sessionFile // "") != "") | [.issue, .role, .token, .sessionFile] | @tsv' |
    while IFS=$'\t' read -r i role token file; do
      printf '%s %s %s: %s assistant turns\n' "$i" "$role" "$token" \
        "$(jq -R -s '[split("\n")[] | fromjson? | objects | select(.message.role? == "assistant")] | length' "$file" 2>/dev/null || echo '?')"
    done
}



store_answers() { docker exec "$rig_postgres_id" psql -U legion -d legion -tAc "$1" | grep -q 1; }
issue_branch_row_done() {
  store_answers "select 1 from single_node_outbox_audit where op = 'DELETE' and row->>'issue' = '$issue' and row->>'kind' = 'issue_branch'"
}



before_issue_branch() {
  docker exec "$rig_postgres_id" psql -U legion -d legion -tAc "select to_char((date_trunc('milliseconds', at) - interval '1 millisecond') at time zone 'utc', 'YYYY-MM-DD\"T\"HH24:MI:SS.MS\"Z\"')
    from single_node_outbox_audit where op = 'INSERT' and row->>'issue' = '$issue' and row->>'kind' = 'issue_branch' order by seq limit 1"
}
outbox_row_done() { store_answers "select 1 from single_node_outbox_audit where op = 'DELETE' and (row->>'id')::bigint = $1"; }
issue_branch_made_after() {
  gh api "repos/$repo/activity?ref=refs/heads/legion/$issue&per_page=5" \
    --jq ".[] | select(.activity_type == \"branch_creation\" and .timestamp > \"$1\") | .id" | grep -q .
}

instructions_for_work() {
  cat >"$work/instructions.md" <<EOF
# Single-node acceptance run

This is a test project on a scratch Dispatch and the test repository $repo. Every issue's spec is
approved, and its plan is the issue's document plan-md, version 1.

For the architect: read plan-md version 1, then call the legion tool's register_plan with your
issue, artifactId plan-md and version 1. Make no change to that plan, and write or register no other
plan. If Legion refuses the plan, say so in one line and stop: do nothing more on the issue. Once
the plan registers, register the issue's spec with register_gate as your role says.

For every role: do your step's work as your role says, on your issue's own branches of $repo. Add
no external link to the issue, and communicate with no one outside the issue.
EOF
}

instructions_for_control() {
  cat >"$work/instructions.md" <<'EOF'
# Single-node acceptance run: a control of the run's own instruments

For the architect: this issue only checks the run's instruments. Register nothing: call neither
register_plan nor register_gate, change no document, write to no repository, and answer every task,
notice and reminder with one line saying that you are standing by.
EOF
}




two_merges_spec() {
  printf '%s\n' "# Fixture work in two merges" "" \
    "Add three one-line files under \`runs/<this issue's key>/\` in \`$repo\`, each holding its own name and the issue's key: \`left.txt\`, \`right.txt\` and \`combine.txt\`." \
    "\`left.txt\` merges by itself first; \`right.txt\` and \`combine.txt\` merge together after it, from a branch that starts from the default branch with \`left.txt\` on it." \
    "Review each change before it merges, and change nothing else in the repository." >"$work/spec.md"
}

two_merges_plan() {
  cat >"$work/plan.md" <<'EOF'
:::plan_task{#left steps="implementer reviewer" merges="true"}
Add `runs/{{ISSUE}}/left.txt` holding the one line `left {{ISSUE}}`, push it and open the task's pull request. This task merges by itself.
:::

:::plan_task{#right steps="implementer reviewer"}
Add `runs/{{ISSUE}}/right.txt` holding the one line `right {{ISSUE}}`, push it and open the task's pull request. Its work merges with combine's.
:::

:::plan_task{#combine needs="dispatch://{{ISSUE}}/artifact/plan-md#b-left dispatch://{{ISSUE}}/artifact/plan-md#b-right" steps="implementer reviewer"}
On the task's branch, which carries right's work and starts from the default branch with left's merged work, add `runs/{{ISSUE}}/combine.txt` holding the one line `combine {{ISSUE}}`, push it and open the task's pull request.
:::
EOF
}


two_merges_verification() {
  cat >"$work/verification.md" <<'EOF'
# Verification

:::check{#files-on-main run="Read runs/{{ISSUE}}/left.txt, right.txt and combine.txt on the default branch of the issue's repository." when="after_merge"}
Each of the three files is on the default branch, and each holds its one line: its own name and {{ISSUE}}.
:::
EOF
}


begin prerequisites
model_route=${LEGION_E2E_MODEL_ROUTE:-}
case "$model_route" in gateway | key-file) ;; *) fail "LEGION_E2E_MODEL_ROUTE must be gateway or key-file, not '$model_route'" ;; esac
model_base_url=${LEGION_E2E_MODEL_BASE_URL:-}
if [ -n "$model_base_url" ] && why=$(model_base_url_refusal "$model_base_url") && [ -n "$why" ]; then
  fail "LEGION_E2E_MODEL_BASE_URL $why"
fi
agent_key_file=${LEGION_E2E_ANTHROPIC_KEY_FILE:-}
[ "$model_route" != key-file ] || [ -r "$agent_key_file" ] ||
  fail "LEGION_E2E_MODEL_ROUTE=key-file needs LEGION_E2E_ANTHROPIC_KEY_FILE, a readable file holding the model endpoint's key"
implement_app_id=${SINGLE_NODE_IMPLEMENT_APP_ID:-$default_implement_app_id}
implement_app_secret=${SINGLE_NODE_IMPLEMENT_APP_SECRET:-$default_implement_app_secret}
review_app_id=${SINGLE_NODE_REVIEW_APP_ID:-}
review_app_secret=${SINGLE_NODE_REVIEW_APP_SECRET:-}
[[ $implement_app_id =~ ^[1-9][0-9]*$ ]] && [[ $implement_app_secret =~ ^[A-Z][A-Z0-9_]*$ ]] ||
  fail "SINGLE_NODE_IMPLEMENT_APP_ID and SINGLE_NODE_IMPLEMENT_APP_SECRET must name the implement App and its broker github-app secret"
one_app=no
if [[ $scenario == architect-a2 || $scenario == engine-events || $scenario == merger-submits || $scenario == engine-delivery ]]; then
  review_app_id=$implement_app_id
  review_app_secret=$implement_app_secret
  one_app=yes
else
  [[ $review_app_id =~ ^[1-9][0-9]*$ ]] && [[ $review_app_secret =~ ^[A-Z][A-Z0-9_]*$ ]] ||
    fail "SINGLE_NODE_REVIEW_APP_ID and SINGLE_NODE_REVIEW_APP_SECRET must name the review App and its broker github-app secret"
  [ "$review_app_id" != "$implement_app_id" ] || fail "the review App must be another App than the implement App"
fi


app_credential_unsets "$implement_app_secret" "$review_app_secret"
refuse_leftovers legion-sna
for tool in jq curl python3 tmux bun mise gh jj git docker agent-secrets; do command -v "$tool" >/dev/null || fail "$tool is required"; done
docker compose version >/dev/null 2>&1 || fail "docker compose is required"
if [ "$model_route" = key-file ]; then
  (umask 077 && tr -d '[:space:]' <"$agent_key_file" >"$work/agent-model-key")
  [ -s "$work/agent-model-key" ] || fail "LEGION_E2E_ANTHROPIC_KEY_FILE holds no key"
  model_key_preflight "$model_base_url" "$work/agent-model-key" "$work/agent-key-header" "LEGION_E2E_ANTHROPIC_KEY_FILE"
  rm -f "$work/agent-model-key"
fi
write_role_apps
read_app_logins
realbin=$(real_bin_path "$work/realbin" gh jj tmux bun)
require_proof_human
gh repo view "$repo" --json name >/dev/null || fail "the driver's gh, the proof human's, cannot read $repo"
if [[ $scenario == merger-submits || $scenario == engine-delivery ]]; then
  command -v openssl >/dev/null || fail 'openssl is required to prove the merge-bot App installation'
  command -v go >/dev/null || fail 'Go is required to build the merge-window worker'
  train_preflight
fi
project=$(fresh_project_key)
ptoken=${project,,}
note "project $project; the runner's create refuses it if $repo already holds anything under legion/$project-"
if [ -z "$kit" ]; then
  kit=$work/kit
  mkdir -p "$kit"
  (cd "$source_root/packages/daemon" && go build -o "$kit/legion" ./cmd/legion)
  (cd "$source_root/packages/envoy" && go build -tags testhooks -o "$kit/envoy-dispatch" ./cmd/dispatch)
fi
for binary in legion envoy-dispatch; do [ -x "$kit/$binary" ] || fail "the kit $kit has no $binary"; done
built=$(bash "$root/scripts/e2e/lib/built-from.sh" "$source_root" "$kit/legion" "$kit/envoy-dispatch") ||
  fail "lib/built-from.sh says the kit was not built from $source_root"
while IFS= read -r line; do note "$line"; done <<<"$built"
printf '%s\n' "$built" >"$evidence/build-info.txt"
if [ "$expect" = blocker-gap ]; then
  if ! go version -m "$kit/legion" | grep -Eq '^[[:space:]]+build[[:space:]]+-tags=([^, ]+,)*enginefault([,[:space:]]|$)'; then
    printf '%s\n' 'UNKNOWN: the blocker gap needs a pinned Legion CLI built with -tags enginefault'
    exit 3
  fi
fi
mkdir -p "$state" "$work/xdg" "$work/tmux" "$evidence/counter"
chmod 0700 "$state" "$work/xdg" "$work/tmux"
make_omp_home "$omp_home"
case "$model_route" in
  gateway)
    key_command=$(bash "$root/scripts/e2e/lib/install-model-gateway.sh" --profile "$profile" --home "$omp_home" --dest "$evidence/model-gateway" --cache-dir "$work/model-gateway-cache") ||
      fail "the agents' model route through the Hawk model gateway could not be installed (above)"
    ;;
  key-file)
    key_command=$(bash "$root/scripts/e2e/lib/install-key-file-model-route.sh" --profile "$profile" --home "$omp_home" --dest "$evidence/model-gateway" \
      --key-dir "$work/model-gateway-key" --key-file "$agent_key_file" --base-url "${model_base_url:-$anthropic_base_url}") ||
      fail "the agents' model route through the key file could not be installed (above)"
    ;;
esac
note "the agents' model route ($model_route): keyed by $key_command"
export XDG_STATE_HOME="$work/xdg"
export TMUX_TMPDIR="$work/tmux"
pass


begin rig
(umask 077 && for name in envoy-token dispatch-token operator-token postgres-password webhook-secret; do
  head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n' >"$work/$name"
done &&
  printf 'Authorization: Bearer %s\n' "$(cat "$work/envoy-token")" >"$work/envoy-auth-header" &&
  printf 'Authorization: Bearer %s\n' "$(cat "$work/dispatch-token")" >"$work/dispatch-auth-header" &&
  printf 'X-Dispatch-User: %s\n' smoke >"$work/dispatch-human-header")
ln -s "$kit/legion" "$work/legion"
start_docker_postgres
(umask 077 && printf '%s/legion?sslmode=disable\n' "$pg_url" >"$work/store-dsn")
note "Postgres on 127.0.0.1:$port_pg (container $rig_postgres_id)"
dispatch_identity_start
case "$scenario" in
  architect-a2 | architect-a2-e3 | architect-a2-e4 | merger-submits | engine-delivery) dispatch_broker_start "$project" ;;
  *) dispatch_broker_start ;;
esac
claim_nats_host "$work" || fail "no loopback address could be claimed for NATS and the listener (above)"
listener_host=$nats_host
start_envoy
note "Envoy: compose project $compose_project, NATS on $nats_host:$port_nats, the listener on $listener_host:$port_listener"
case "$scenario" in
  architect-a2) architect_a2_start_dispatch ;;
  merger-submits | engine-delivery)
    if [ "$expect" = held ]; then train_start_dispatch off; else train_start_dispatch land; fi
    ;;
  architect-a2-e3)
    architect_a2_e3_start_classifier
    DISPATCH_MERGE_WINDOW_WORKER_URL="$e3_classifier_url" architect_a2_start_dispatch
    ;;
  architect-a2-e4) architect_a2_start_dispatch ;;
  *) start_scratch_dispatch "$kit/envoy-dispatch" ;;
esac
dispatch_human POST projects "$(jq -cn --arg key "$project" --arg name "Single-node acceptance $project" '{key:$key,name:$name}')" >/dev/null
dispatch_human PUT "projects/$project/default-repository" "$(jq -cn --arg repo "$repo" '{repo:$repo}')" >/dev/null
case $expect in
  local-tree|grant-boundary|one-slot|committed-rank|blocker-gap|rank-gap|status-only|stop-at-receipt|boot-repair|overdue-deadline|adopted-admission)
    curl -fsS --max-time 20 -X PATCH -H "@$work/dispatch-human-header" -H 'Content-Type: application/json' \
      --data '{"default_mode":"a2"}' "$dispatch_base/api/v2/projects/$project" >"$evidence/project-mode.json"
    jq -e '.default_mode == "a2"' "$evidence/project-mode.json" >/dev/null ||
      { printf 'UNKNOWN: scratch project %s did not read back default mode A2\n' "$project"; exit 3; }
    ;;
esac

[ -d "$source_root/node_modules" ] || (cd "$source_root" && bun install --frozen-lockfile --ignore-scripts >/dev/null)
pin=$(<"$source_root/.omp-pin")
mise where "$pin" >/dev/null 2>&1 || mise install "$pin" >&2
for package in pi-envoy pi-legion; do
  (cd "$source_root" && bash scripts/e2e/lib/install-plugin-profile.sh --package "$package" --profile "$profile" --home "$omp_home" \
    --dest "$work/$package" --omp "$pin") >"$work/$package.manifest"
done
case $scenario:$expect in
  v-engine-issue-slots:wait-retains-slot) instructions_for_work ;;
  v-unplanned-takeover:adopted-admission)
    mkdir -m 0700 "$work/take-in"
    rig_admission_cap=2
    cat >"$work/instructions.md" <<EOF
# Take-in fixture

At the first architect turn, wait up to 240 seconds for $work/take-in/input.json.
If this issue is in its parents array, run one Dispatch command and no other write.
Use the child, this issue's key as the parent, and the exact expected_sequence from that JSON file.
Run: dispatch issue-update --issue CHILD --parent THIS_ISSUE --expected-sequence SEQUENCE
Save its standard output and error to $work/take-in/THIS_ISSUE.json.
Save its numeric exit status to $work/take-in/THIS_ISSUE.exit, even if the command fails.
Do not retry a failed write.
If this issue is not in the array, read its own issue in Dispatch and report what it is about.
Do not register a plan, change a document or write to the repository.
EOF
    ;;
  architect-a2:) architect_a2_setup; architect_a2_instructions ;;
  architect-a2-e4:) architect_a2_setup; e4_instructions ;;
  counter-control:*|v-*:*) instructions_for_control ;;
  architect-a2-e3:) architect_a2_setup; architect_a2_e3_instructions ;;
  merger-submits:|merger-submits:held) train_case_setup ;;
  engine-delivery:) engine_delivery_setup ;;
  *) instructions_for_work ;;
esac
if [ "$expect" = grant-boundary ] || [ "$expect" = overdue-deadline ]; then
  . "$root/scripts/e2e/engine-cases/e7/single-node.sh"
  e7_start_grant_proxy
fi
if [ "$scenario" = v-tree-stop ]; then rig_admission_cap=3; fi
case $expect in
  status-only|stop-at-receipt|boot-repair|overdue-deadline|wait-retains-slot) mkdir -m 0700 "$work/enginefault" ;;
esac
if [ "$expect" = status-only ]; then
  rig_project_settings='{experiments: {planning: {mode: on, unit: issue, on_variant: b, variants: [{name: a, plan: owner}, {name: b, plan: owner}]}}}'
fi
if [ "$expect" = overdue-deadline ]; then
  rig_child_wait_limit=1h
  printf '0\n' >"$work/enginefault/clock-offset-seconds"
fi
start_daemon
bun "$root/scripts/e2e/daemon-writes.ts" install --dsn-file "$work/store-dsn" >/dev/null
if [ "$scenario" = architect-a2-e3 ]; then architect_a2_e3_start_webhooks; fi
start_process relay bun "$root/scripts/e2e/lib/github-relay.ts" --repo "$repo" --prefix "legion/$project-" \
  --listener "${e3_webhook_url:-http://$listener_host:$port_listener}" --secret-file "$work/webhook-secret" --log "$evidence/relay.jsonl"
note "project $project, profile $profile, Oh My Pi $pin, Dispatch/listener/daemon ports $port_dispatch/$port_listener/$port_daemon"
pass


run_two_merges() {
  local started verdict answer judged control run_open='' plan_refused=''
  two_merges_spec
  two_merges_plan
  two_merges_verification
  new_run two-merges "$work/spec.md" "$work/plan.md" "$work/verification.md"
  started=$(now)
  runner start >/dev/null
  printf '%s\n' "$started" >"$run_dir/started-at"
  runner watch --until-role architect --timeout 600 >/dev/null
  until_true 1200 "the architect's register_plan answer" plan_answered_or_architect_failed
  ! architect_failed ||
    fail "the daemon gave up $issue's architect, whose agent died before it answered (logs/daemon.log, \"supervise: process died\")"
  answer=$(architect_plan_answer)
  printf '%s\n' "$answer" >"$run_dir/register-plan-answer.txt"
  note "register_plan answered: ${answer:0:400}"
  if [[ $answer == *PLAN_REFUSED* || $answer == *"refused this plan"* ]]; then
    plan_refused=1
  else
    runner watch --until 'done' --timeout 5400 >"$run_dir/done.json" || run_open=1
  fi
  printf '%s\n' "$(now)" >"$run_dir/ended-at"
  note "started $started, ended $(<"$run_dir/ended-at"), Dispatch status $(dispatch_get "issues/$issue" | jq -r .status)"
  runner capture --label end >/dev/null || note "the capture is incomplete; see $run_dir/snapshots/end/index.json"
  agent_turns | tee "$run_dir/agent-turns.txt" | while IFS= read -r line; do note "$line"; done
  verdict=$(count_writes two-merges --repo "$repo" --issue "$issue" --since "$started" --until "$(<"$run_dir/ended-at")" \
    --steps-file "$run_dir/snapshots/end/steps.json")
  note "the daemon's writes in the run: $verdict"
  case $expect in
    refused)
      [ -n "$plan_refused" ] || fail "register_plan took the plan of two merging tasks: $answer"
      [[ $answer == *"tasks that merge"* ]] || fail "register_plan refused the plan for another reason than its merges: $answer"
      ;;
    two-merges)
      [ -z "$plan_refused" ] || fail "register_plan refused the plan of two merging tasks: $answer"
      [ -z "$run_open" ] || fail "$issue did not reach done within 90 minutes (the run's records are captured above)"
      jq -e -s 'any(.[]; .delivered != null and .status == 200)' "$evidence/relay.jsonl" >/dev/null ||
        fail "the GitHub relay delivered nothing the listener took; see $evidence/relay.jsonl"
      judged=$(bun "$root/scripts/e2e/several-merges-judge.ts" --repo "$repo" --capture "$run_dir/snapshots/end") || true
      control=$(bun "$root/scripts/e2e/several-merges-judge.ts" --repo "$repo" --capture "$run_dir/snapshots/end" --drop-merge left) || true
      printf '%s\n' "$judged" >"$run_dir/judge.txt"
      printf '%s\n' "$control" >"$run_dir/judge-one-merge-control.txt"
      while IFS= read -r line; do note "judge: $line"; done <<<"$judged"
      note "judge without left's merge, the one-merge control: $(tail -n1 <<<"$control")"
      [[ $(tail -n1 <<<"$control") == "FAIL: expected two merges"* ]] ||
        fail "the one-merge control did not fail on the run's records: $(tail -n1 <<<"$control")"
      [[ $(tail -n1 <<<"$judged") == PASS:* ]] || fail "the judge says: $(tail -n1 <<<"$judged")"
      ;;
  esac
}

run_counter_control() {
  local t0 t1 t2 generation row deleted verdict
  printf '%s\n' "# Counter control" "" "No work: this issue checks the run's instruments." >"$work/spec.md"
  new_run counter-control "$work/spec.md"
  begin control-unobserved
  verdict=$(count_writes unobserved --repo "$repo" --issue "$project-99" --since "$(now)")
  [[ $verdict == "daemon writes: UNKNOWN "* ]] || fail "an issue the daemon never saw reads '$verdict', not UNKNOWN"
  pass
  begin control-observed-zero



  t0=$(now)
  runner start >/dev/null
  runner watch --until-role architect --timeout 600 >/dev/null
  until_true 300 "the daemon's issue branch row of $issue to finish" issue_branch_row_done
  t1=$(before_issue_branch)
  [ -n "$t1" ] || fail "the outbox audit holds no issue_branch row of $issue"
  verdict=$(count_writes observed-zero --repo "$repo" --issue "$issue" --since "$t0" --until "$t1")
  [ "$verdict" = "daemon writes: ZERO 0" ] || fail "a window with the daemon at work and no write reads '$verdict', not ZERO 0"
  pass
  begin control-injected
  timeout 60 gh api -X DELETE "repos/$repo/git/refs/heads/legion/$issue" >/dev/null ||
    fail "the driver could not delete legion/$issue to let the injected row make it again"
  t2=$(now)
  generation=$(docker exec "$rig_postgres_id" psql -U legion -d legion -tAc "select generation from issues where key = '$issue'")
  row=$(docker exec "$rig_postgres_id" psql -U legion -d legion -tAc "insert into outbox (kind, issue, payload, attempts, next_at, last_error)
    values ('issue_branch', '$issue', jsonb_build_object('generation', $generation), 0, now(), '') returning id" | head -n1)
  note "injected outbox row $row: issue_branch of $issue at generation $generation"
  until_true 300 "the injected row $row to finish" outbox_row_done "$row"
  deleted=$(now)
  until_true 300 "GitHub's activity to show legion/$issue again" issue_branch_made_after "${t2:0:19}Z"
  verdict=$(count_writes injected --repo "$repo" --issue "$issue" --since "$t2")
  [ "$verdict" = "daemon writes: COUNT 1" ] || fail "the injected write reads '$verdict', not COUNT 1"
  pass
  begin control-github-blind


  verdict=$(count_writes github-blind --repo "${SINGLE_NODE_BLIND_REPOSITORY:-cybermonklabs/legion-verdict-scratch}" --issue "$issue" --since "$t2" --until "$deleted")
  [[ $verdict == "daemon writes: UNKNOWN "* ]] || fail "the injected write read on another repository reads '$verdict', not UNKNOWN"
  grep -q 'ran and GitHub shows no write' "$evidence/counter/github-blind.txt" ||
    fail "the injected write read on another repository is UNKNOWN for another reason than a row that ran with no GitHub write (counter/github-blind.txt)"
  pass
  runner capture --label end >/dev/null || note "the capture is incomplete; see $run_dir/snapshots/end/index.json"
}

run_engine_events() {
  local fixture="$work/engine-events.md" grants="$evidence/engine-grants.log" rows="$evidence/engine-events.jsonl"
  printf '# Engine events\n\nScratch issue for a daemon read of a real status change.\n' >"$fixture"
  new_run engine-events "$fixture"
  "$work/single-node-engine" observe "nats://$nats_host:$port_nats" "$work" "$project" "$issue" >"$grants" 2>&1 &
  local probe=$!
  await_start engine-grants "$probe" 20 "daemon and monitor engine subscriptions" \
    grep -qxF 'engine subscriptions ready' "$grants"
  dispatch_human PATCH "issues/$issue" '{"status":"todo"}' >/dev/null
  wait "$probe" || fail "the engine grant check failed; see engine-grants.log"
  env "${dispatch_broker_daemon_env[@]}" "$kit/legion" engine events --config "$work/legion.yaml" \
    --project "$project" --after 0 >"$rows"
  jq -se --arg issue "$issue" 'any(.[]; .issue_key == $issue and .type == "issue.status_changed"
    and .payload.new_status == "todo" and .revision > 0 and .run_epoch > 0)' "$rows" >/dev/null ||
    fail "the broker read did not return this issue's todo fact with its revision and run epoch"
  note "daemon broker on $issue: $(jq -c --arg issue "$issue" 'select(.issue_key == $issue and .type == "issue.status_changed" and .payload.new_status == "todo")' "$rows")"
  note "the daemon and monitor received the engine fact, and the daemon without the engine grant was refused; see engine-grants.log"
}

case $scenario in
  two-merges) begin two-merges; run_two_merges; pass ;;
  counter-control) run_counter_control ;;
  architect-a2) begin architect-a2; run_architect_a2; pass ;;
  architect-a2-e3) begin architect-a2-e3; run_architect_a2_e3; pass ;;
  architect-a2-e4) run_architect_a2_e4 ;;
  engine-events) begin engine-events; run_engine_events; pass ;;
  merger-submits) begin merger-submits; run_merger_train_case; pass ;;
  engine-delivery) begin engine-delivery; run_engine_delivery_case; pass ;;
  v-*)
    . "$root/scripts/e2e/engine-cases/e7/single-node.sh"
    begin "$scenario/$expect"
    run_e7_row
    pass
    ;;
esac

begin teardown
teardown || fail "what the run made was not all removed (above)"
pass
ok=1
case $scenario in
  v-*) printf 'single-node acceptance row %s/%s: PASS (evidence: %s)\n' "$scenario" "$expect" "$evidence" ;;
  *) echo "single-node acceptance $scenario: PASS (evidence: $evidence)" ;;
esac
