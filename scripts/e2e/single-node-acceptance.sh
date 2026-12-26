#!/usr/bin/env bash









set -Eeuo pipefail
# shellcheck source-path=SCRIPTDIR source=lib/subreaper.sh
. "$(dirname "$0")/lib/subreaper.sh"

usage() {
  printf '%s\n' 'usage: single-node-acceptance.sh --scenario two-merges|daemon-inputs|counter-control|relay-control --source CHECKOUT [--kit DIR]' \
    '  two-merges:      --expect refused (register_plan refuses the plan) or two-merges' \
    '  daemon-inputs:   --expect two-merges: the two-merges run with the daemon'\''s Dispatch and GitHub requests through the egress recorder, after its controls' \
    '  counter-control: the counter'\''s own controls' \
    '  relay-control:   --probe-pull NUMBER --probe-sha SHA for an open same-repository Legion pull request'
}
scenario='' source_root='' kit='' expect=''
probe_pull='' probe_sha='' ci_delivery=''
while [ "$#" -gt 0 ]; do
  case "$1" in
    --help) usage; exit 0 ;;
    --scenario | --source | --kit | --expect | --probe-pull | --probe-sha)
      [ "$#" -ge 2 ] || { usage >&2; exit 2; }
      case "$1" in
        --scenario) scenario=$2 ;;
        --source) source_root=$2 ;;
        --kit) kit=$2 ;;
        --expect) expect=$2 ;;
        --probe-pull) probe_pull=$2 ;;
        --probe-sha) probe_sha=$2 ;;
      esac
      shift 2 ;;
    *) usage >&2; exit 2 ;;
  esac
done
case "$scenario:$expect:$probe_pull:$probe_sha" in
  two-merges:refused:: | counter-control:::) ;;
  two-merges:two-merges:: | daemon-inputs:two-merges::) ci_delivery=1 ;;
  relay-control::[1-9]*:*)
    [[ $probe_pull =~ ^[1-9][0-9]*$ && $probe_sha =~ ^[0-9a-f]{40}$ ]] || { usage >&2; exit 2; }
    ci_delivery=1 ;;
  *) usage >&2; exit 2 ;;
esac
[ -d "$source_root/packages/daemon" ] || { echo "--source must name a Legion checkout" >&2; exit 2; }
source_root=$(cd "$source_root" && pwd -P)

root=$(cd "$(dirname "$0")/../.." && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/legion-sna.$$.XXXXXXXX")
evidence=${SINGLE_NODE_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-sna-evidence.XXXXXXXX")}
mkdir -p "$evidence/logs" "$evidence/transcripts" "$evidence/runs"
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
export LEGION_E2E_RUN=$work
ok=
check=setup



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
dispatch_github_pid=
broker_state_home=${XDG_STATE_HOME:-"$HOME/.local/state"}
daemon_keeper_pid=
relay_pid=
control_daemon_pid=
egress_recorder_pid=
runner_active=
runner_active_dir=
port_daemon=
port_listener=
port_dispatch=
port_pg=
port_nats=
port_recorder=
recorder_url=
recorder_env=()
recorder_client_pid_file=$work/daemon-inputs-client.pid
planted_document=/api/v1/artifacts/daemon-inputs-control-$run_word/versions/1
planted_github=/repos/$repo/pulls/1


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
fail() { printf 'FAIL %s: %s\n' "$check" "$*" >&2; exit 1; }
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
# shellcheck source-path=SCRIPTDIR source=lib/leftovers.sh
. "$root/scripts/e2e/lib/leftovers.sh"
# shellcheck source-path=SCRIPTDIR source=lib/model-endpoint.sh
. "$root/scripts/e2e/lib/model-endpoint.sh"
# shellcheck source-path=SCRIPTDIR source=../../packages/envoy/scripts/lib/nats-host.sh
. "$root/packages/envoy/scripts/lib/nats-host.sh"
unset DISPATCH_TOKEN DISPATCH_APP_PEM_B64 DISPATCH_APP_CLIENT_ID DISPATCH_APP_ID
unset DISPATCH_CLOSE_PULL_REQUESTS DISPATCH_MERGE_WINDOW_REPOS DISPATCH_MERGE_BOT_MODES






session_unsets=()
while IFS= read -r name; do session_unsets+=(-u "$name"); done < <(session_environment_names)
for name in $(compgen -e); do
  case $name in NATS_*) session_unsets+=(-u "$name") ;; esac
done







stop_agents() {
  local -a panes=()
  local pane listed survived=''
  stop_pid "$relay_pid"
  relay_pid=
  stop_pid "$daemon_pid"
  daemon_pid=
  stop_pid "$control_daemon_pid"
  control_daemon_pid=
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
  stop_pid "$dispatch_pid"
  stop_pid "$dispatch_github_pid"
  stop_pid "$dispatch_identity_issuer_pid"
  stop_pid "$dispatch_broker_pid"
  stop_pid "$daemon_keeper_pid"
  stop_pid "$egress_recorder_pid"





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
    exit "$((status == 0 ? 1 : status))"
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










rig_nats() {
  env "${session_unsets[@]}" nats --no-context --server "nats://$nats_host:$port_nats" "$@"
}

provision_ci_streams() {
  local stream consumer subject age
  for stream in ENVOY_CI_COPIES ENVOY_CI_RECEIPTS; do
    if [ "$stream" = ENVOY_CI_COPIES ]; then
      consumer=dispatch-ci subject='envoy.ci.copies.>' age=12h
    else
      consumer=dispatch-ci-receipts subject='envoy.ci.receipts.>' age=72h
    fi
    rig_nats stream add "$stream" --subjects "$subject" --storage file --retention limits \
      --discard new --replicas 1 --max-age "$age" --dupe-window "$age" --max-bytes 67108864 \
      --deny-delete --defaults || return
    rig_nats consumer add "$stream" "$consumer" --filter "$subject" --pull --ack explicit --deliver all \
      --replay instant --wait 2m --max-deliver=-1 --max-pending 1000 --defaults || return
  done
  rig_nats stream add ENVOY_CI_EVENTS --subjects 'notifications.ci.>' --storage file --retention limits \
    --discard old --replicas 1 --max-age 72h --dupe-window 2m --max-bytes 67108864 --defaults
}

start_envoy() {
  local monitor
  envoy_compose_file=$source_root/packages/envoy/deploy/compose/single-node.compose.yml
  [ -f "$envoy_compose_file" ] || fail "--source holds no packages/envoy/deploy/compose/single-node.compose.yml"
  build_envoy_image
  port_nats=$(free_port)
  monitor=$(free_port)
  port_listener=$(free_port)
  [ "$port_nats" != "$monitor" ] && [ "$port_nats" != "$port_listener" ] && [ "$monitor" != "$port_listener" ] ||
    fail "the kernel gave the same free port twice ($port_nats, $monitor, $port_listener); run again"
  cat >"$work/envoy.compose.yml" <<EOF
services:
  nats:
    container_name: legion-sna-nats-$run_word-$$
    cpus: 1
    mem_limit: 512m
    command: [--name=envoy-nats, "--addr=$nats_host", "--port=$port_nats", "--http_port=$monitor", --jetstream, --store_dir=/data]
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
  if [ -n "$ci_delivery" ]; then
    printf '%s\n' '      ENVOY_GITHUB_CI_COPIES: "on"' '      ENVOY_CI_LANE: "on"' >>"$work/envoy.compose.yml"
    ENVOY_IMAGE_TAG=unused ENVOY_MACHINE_ID=unused envoy_compose up -d --wait \
      --wait-timeout "$rig_service_wait" nats >>"$evidence/logs/envoy-compose.log" 2>&1 || up=$?
    envoy_compose_answered=1
    [ "$up" = 0 ] || fail "NATS did not come up; see logs/envoy-compose.log"
    provision_ci_streams >>"$evidence/logs/envoy-compose.log" 2>&1 ||
      fail "the CI streams or Dispatch durables did not provision; see logs/envoy-compose.log"
  fi
  envoy_compose_answered=
  ENVOY_IMAGE_TAG=unused ENVOY_MACHINE_ID="legion-sna-$$" NATS_PORT="$port_nats" NATS_MONITOR_PORT="$monitor" \
    ENVOY_LISTENER_PORT="$port_listener" ENVOY_API_TOKEN="$(cat "$work/envoy-token")" \
    ENVOY_GITHUB_WEBHOOK_SECRET="$(cat "$work/webhook-secret")" \
    env "${dispatch_identity_listener_env[@]}" docker compose -p "$compose_project" -f "$envoy_compose_file" \
    -f "$work/envoy.compose.yml" up -d --wait --wait-timeout "$rig_service_wait" >>"$evidence/logs/envoy-compose.log" 2>&1 ||
    up=$?
  envoy_compose_answered=1
  [ "$up" = 0 ] || fail "the compose project $compose_project did not come up; see logs/envoy-compose.log"
  until_true 60 "the Envoy listener to answer /v1/sessions" listener_answers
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
    role_app_entry review "$review_app_id" "$review_app_secret"
  } >"$work/github-apps.yaml"
}

write_legion_config() {

  local -a pane_env=("RUSTUP_HOME=${RUSTUP_HOME:-$HOME/.rustup}" "CARGO_HOME=${CARGO_HOME:-$HOME/.cargo}")
  [ -z "$model_base_url" ] || pane_env+=("ANTHROPIC_BASE_URL=$model_base_url")
  [ -z "${recorder_url:-}" ] || pane_env+=("HTTPS_PROXY=" "HTTP_PROXY=")
  {
    if [ -n "${recorder_url:-}" ]; then port_dispatch=${recorder_url##*:} scratch_legion_config; else scratch_legion_config; fi
    cat "$work/github-apps.yaml"
    scratch_pane_env "${pane_env[@]}"
  } >"$work/legion.yaml"
}

start_daemon() {
  local name=${1:-daemon} binaries=${2:-$kit} state=${3:-$state} legion_database=${4:-legion}
  [ -n "${rig_keeper_socket[daemon_keeper]:-}" ] || keep_port daemon_keeper port_daemon
  write_legion_config
  launch_daemon "$name" "$binaries"
  await_daemon_health "$name"
}

launch_daemon() {
  local name=${1:-daemon} binaries=${2:-$kit} pid
  start_kept "$name" daemon_keeper LEGION_LISTEN_FD -- \
    env -u NATS_NKEY_SEED -u NATS_NKEY_SEED_FILE -u NATS_DAEMON_NKEY_SEED -u NATS_DAEMON_NKEY_SEED_FILE \
    -u GH_PUBLIC_REPO_PAT "${app_key_unsets[@]}" "${session_unsets[@]}" -u ANTHROPIC_API_KEY "${recorder_env[@]}" \
    HOME="$omp_home" OMP_PROFILE="$profile" PATH="$(legion_path "$state" "$realbin:$rig_path")" \
    "${dispatch_broker_daemon_env[@]}" "$binaries/legion" start --config "$work/legion.yaml"
  pid=${name}_pid
  if [ -n "$recorder_url" ]; then
    printf '%s\n' "${!pid}" >"$recorder_client_pid_file.new"
    mv -f "$recorder_client_pid_file.new" "$recorder_client_pid_file"
  fi
}

await_daemon_health() {
  local name=${1:-daemon} pid=${1:-daemon}_pid
  await_start "$name" "${!pid}" 180 "the Go daemon to answer /healthz" \
    curl -fsS --max-time 5 "http://127.0.0.1:$port_daemon/healthz"
}

start_recorder() {
  local label=$1
  rm -f "$work/egress_recorder.port"
  start_process egress_recorder "$work/egress-recorder" --dispatch "$dispatch_base" \
    --record "$evidence/daemon-inputs/$label.jsonl" --port-file "$work/egress_recorder.port" \
    --client-pid-file "$recorder_client_pid_file" --ca-dir "$work/egress-ca-$label"
  await_port_file egress_recorder "$work/egress_recorder.port" port_recorder
  recorder_url=http://127.0.0.1:$port_recorder
  recorder_env=(-u https_proxy -u http_proxy -u all_proxy -u ALL_PROXY -u no_proxy -u NO_PROXY
    "HTTPS_PROXY=$recorder_url" "HTTP_PROXY=$recorder_url" "SSL_CERT_FILE=$work/egress-ca-$label/trust.pem")
  note "the egress recorder ($label) on $recorder_url is the daemon's Dispatch URL, HTTPS_PROXY and HTTP_PROXY; it records to daemon-inputs/$label.jsonl"
}

stop_recorder() {
  stop_pid "$egress_recorder_pid"
  egress_recorder_pid=
  recorder_url=
  recorder_env=()
}

daemon_inputs_control_source() {
  cat <<EOF
  package daemon

  import (
      "context"
      "io"
      "net/http"
      "strings"
      "time"

      "github.com/sjawhar/legion/daemon/internal/githubrest"
  )

  func plantDaemonInputsReads(ctx context.Context, dispatchURL string) {
      read := func(client *http.Client, target string) {
          bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
          defer cancel()
          request, err := http.NewRequestWithContext(bounded, http.MethodGet, target, nil)
          if err != nil {
              return
          }
          response, err := client.Do(request)
          if err != nil {
              return
          }
          _, _ = io.Copy(io.Discard, response.Body)
          _ = response.Body.Close()
      }
      go read(http.DefaultClient, strings.TrimRight(dispatchURL, "/")+$(jq -n --arg path "$planted_document" '$path'))
      go func() {
          for githubrest.HTTPClient() == http.DefaultClient {
              select {
              case <-ctx.Done():
                  return
              case <-time.After(100 * time.Millisecond):
              }
          }
          read(githubrest.HTTPClient(), "https://api.github.com"+$(jq -n --arg path "$planted_github" '$path'))
      }()
  }
EOF
}

build_control_kit() {
  local dir=$work/daemon-inputs-control daemon_dir=$source_root/packages/daemon/internal/daemon binary
  mkdir -p "$dir/kit"
  [ -f "$daemon_dir/daemon.go" ] ||
    fail "--source holds no packages/daemon/internal/daemon/daemon.go, where the control plants its reads"
  awk '{ print } !added && /^func run\(ctx context\.Context, cfg config\.Config[,)].*\{$/ { print "\tplantDaemonInputsReads(ctx, cfg.DispatchURL)"; added = 1 } END { exit !added }' \
    "$daemon_dir/daemon.go" >"$dir/daemon.go" ||
    fail "--source's packages/daemon/internal/daemon/daemon.go holds no func run(ctx context.Context, cfg config.Config, …), the daemon's start, where the control plants its reads"
  daemon_inputs_control_source >"$dir/daemon_inputs_control.go"
  jq -n --arg daemon "$daemon_dir/daemon.go" --arg planted "$dir/daemon.go" \
    --arg control "$daemon_dir/daemon_inputs_control.go" --arg source "$dir/daemon_inputs_control.go" \
    '{Replace: {($daemon): $planted, ($control): $source}}' >"$dir/overlay.json"
  for binary in "${kit_binaries[@]}"; do
    [ "$binary" != envoy-dispatch ] || continue
    (cd "$source_root/packages/daemon" && go build -overlay "$dir/overlay.json" -o "$dir/kit/$binary" "./cmd/$binary") ||
      fail "the control's $binary did not build from --source with its planted reads (above)"
    printf 'control %s: sha256 %s, --source with %s and %s\n' "$binary" "$(sha256sum "$dir/kit/$binary" | cut -d' ' -f1)" \
      "$dir/daemon.go" "$dir/daemon_inputs_control.go" >>"$evidence/build-info.txt"
  done
  note "the control's daemon: --source's with one plan-document read (GET $planted_document) and one GitHub read (GET $planted_github) at its start"
}

planted_reads_recorded() {
  jq -e -s --arg document "$planted_document" --arg github "$planted_github" \
    'any(.[]; .path == $document) and any(.[]; .path == $github)' "$evidence/daemon-inputs/control.jsonl" >/dev/null
}

count_inputs() {
  local label=$1 status=0 line
  shift
  bun "$root/scripts/e2e/daemon-inputs.ts" count --record "$evidence/daemon-inputs/$label.jsonl" \
    --out "$evidence/daemon-inputs/$label" "$@" >"$evidence/daemon-inputs/$label.txt" 2>&1 || status=$?
  while IFS= read -r line; do note "$label: $line"; done <"$evidence/daemon-inputs/$label.txt"
  return "$status"
}

run_daemon_inputs_controls() {
  local outer=$check control=$work/daemon-inputs-control
  begin daemon-inputs-control
  mkdir -p "$control/state"
  chmod 0700 "$control/state"
  docker exec "$rig_postgres_id" createdb -U legion legion_control ||
    fail "Postgres made no database legion_control for the control daemon (above)"
  start_recorder control
  start_daemon control_daemon "$control/kit" "$control/state" legion_control
  until_true 300 "the control daemon's two planted reads to reach the egress recorder" planted_reads_recorded
  stop_agents || fail "the control daemon and its tmux server were not all stopped (above)"
  rm -f "$recorder_client_pid_file"
  stop_recorder
  count_inputs control --control-document "$planted_document" --control-github "$planted_github" ||
    fail "the controls did not each count their planted read once, so no count of the run stands (daemon-inputs/control.txt)"
  pass
  check=$outer
}

judge_daemon_inputs() {
  local documents
  begin daemon-inputs
  count_inputs run || fail "the run's record reads UNKNOWN, so its counts do not stand (daemon-inputs/run.txt)"
  documents=$(jq -er '.documentReads | numbers' "$evidence/daemon-inputs/run/verdict.json") ||
    fail "daemon-inputs/run/verdict.json holds no count of Dispatch document reads"
  [ "$documents" = 0 ] || fail "the daemon made $documents Dispatch document reads in the run (daemon-inputs/run.txt)"
  pass
}





fresh_project_key() {
  local key=''
  while [ "${#key}" -lt 8 ]; do
    key+=$(head -c 96 /dev/urandom | LC_ALL=C tr -dc 'A-Z0-9') || fail "could not sample a project key from /dev/urandom"
  done
  printf 'SN%s\n' "${key:0:8}"
}










runner_in() {
  local dir=$1 command=$2 finished='' status=0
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
  [ ! -e "$run_dir" ] && [ ! -L "$run_dir" ] || fail "the runner directory already exists: $run_dir"
  local status=0
  runner create --case "$case" --spec-file "$spec" ${plan:+--plan-file "$plan"} \
    ${verification:+--verification-file "$verification"} >"$work/created-run.json" || status=$?
  if [ -f "$run_dir/manifest.json" ]; then run_dirs+=("$run_dir"); fi
  if [ "$status" != 0 ] || ! issue=$(jq -er .issue "$work/created-run.json"); then
    fail "the runner could not prepare the issue for $case"
  fi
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

counter_db() { docker exec "$rig_postgres_id" psql -X -v ON_ERROR_STOP=1 -U legion -d legion -tAc "$1"; }
counter_park_queued() {
  local seen
  seen=$(counter_db "select 1 from single_node_outbox_audit where op = 'INSERT' and row->>'issue' = '$issue'
    and row->>'kind' = 'supervise' and row->'payload'->>'op' in ('end_session', 'suspend') and at >= '$1' limit 1") || return 1
  [ "$seen" = 1 ]
}
counter_legacy_branch_visible() {
  local branches
  branches=$(gh api "repos/$repo/activity?ref=refs/heads/legion/$issue&per_page=100" \
    --jq '.[] | select(.activity_type == "branch_creation") | .id') || return 1
  [ -n "$branches" ]
}



counter_window_start() { sleep 1; date -u +%FT%TZ; }

counter_reviews_visible() {
  gh api --paginate "repos/$repo/pulls/$1/reviews?per_page=100" --jq '.[]' |
    jq -es --arg app "$review_app_login" --arg direct "$2" --arg daemon "$3" \
      '[.[] | select(.user.login == $app and .state == "COMMENTED")] as $reviews
       | ([$reviews[] | select(.body == $direct)] | length) == 1
         and ([$reviews[] | select(.body == $daemon)] | length) == 1'
}

counter_review_recorded() {
  local seen
  seen=$(counter_db "select 1 from submitted_reviews where issue = '$issue' and number = $1 and review_id is not null limit 1") || return 1
  [ "$seen" = 1 ]
}

counter_blind() {
  local verdict
  begin control-github-blind
  verdict=$(count_writes github-blind --repo "${SINGLE_NODE_BLIND_REPOSITORY:-cybermonklabs/legion-verdict-scratch}" \
    --issue "$issue" --since "$1" --until "$2")
  [[ $verdict == "daemon writes: UNKNOWN "* ]] || fail "the known write on another repository reads '$verdict', not UNKNOWN"
  jq -e --arg kind "$3" \
    '.count == 0 and (.unconfirmed | length == 1 and .[0].kind == $kind)
      and (.why | length == 1 and (.[0] | contains("ran and GitHub shows no write")))' \
    "$evidence/counter/github-blind/verdict.json" >/dev/null ||
    fail "the other repository did not return UNKNOWN specifically for the missing GitHub write"
  pass
}

counter_review_replay() {
  local review=$evidence/counter/review blind=$evidence/counter/github-blind


  # shellcheck disable=SC2016
  bun -e '
    import assert from "node:assert/strict";
    const [counter, evidence, blind, posted, direct, otherIssue] = process.argv.slice(1);
    const { judge } = await import(counter);
    const input = await Bun.file(evidence).json();
    const { repo: otherRepo } = await Bun.file(blind).json();
    const submission = input.reviews.find((row) => `review:${row.reviewId}` === posted);
    assert.ok(submission, `no daemon submission for ${posted}`);
    const replay = { ...input, audit: [], issues: [...input.issues, otherIssue], reviews: [submission] };
    const counted = judge({ ...replay, repo: input.repo.toUpperCase() });
    assert.equal(counted.observedOps, 0);
    assert.equal(counted.verdict, "COUNT");
    assert.equal(counted.count, 1);
    assert.deepEqual(counted.daemonWrites.flatMap((row) => row.github.map((write) => write.id)), [posted]);
    assert.ok(counted.unattributed.some((write) => write.id === direct), `direct review ${direct} was attributed`);
    for (const [name, change] of Object.entries({
      "missing review": { github: input.github.filter((write) => write.id !== posted) },
      "other repository": { repo: otherRepo },
      "other pull request": { reviews: [{ ...submission, number: submission.number + 1 }] },
      "other issue": { reviews: [{ ...submission, issue: otherIssue }] },
    })) {
      const verdict = judge({ ...replay, ...change });
      assert.equal(verdict.verdict, "UNKNOWN", name);
      assert.equal(verdict.count, 0, name);
      assert.deepEqual(verdict.unconfirmed.map((row) => row.kind), ["review_submit"], name);
      assert.ok(verdict.why.some((why) => why.includes("GitHub shows no write")), name);
      assert.ok(!verdict.why.some((why) => why.includes("did not see the daemon")), name);
    }
    console.log("COUNT 1 without outbox entries; UNKNOWN for a missing review or mismatched repository, pull request or issue");
  ' "$root/scripts/e2e/daemon-writes.ts" "$review/input.json" "$blind/input.json" "$1" "$2" "$3"
}

instructions_for_work() {
  cat >"$work/instructions.md" <<EOF
# Single-node acceptance run

This is a test project on a scratch Dispatch and the test repository $repo.
Use only the supplied plan-md and verification-md, both version 1.

For the architect: read plan-md version 1, then call the legion tool's register_plan with your
issue, artifactId plan-md and version 1. Make no change to that plan, and write or register no other
plan. If Legion refuses the plan, say so in one line and stop: do nothing more on the issue.

For every role: do your step's work as your role says, on your issue's own branches of $repo. Add
no external link to the issue, and communicate with no one outside the issue.
Do not set the issue's status to done or ask anybody to close it. Report your own work through
Legion and let its workflow and Dispatch close the issue.

For this rehearsal's timing only, the left reviewer reviews normally but reports completion
once GitHub shows the open pull request titled "test: right <issue key>". The right implementer
does the normal independent work and opens that ready pull request, then stays in the
implementation step until GitHub's default branch serves the left file and Dispatch records
the start of follow's follow-check step. Read that start with dispatch api --path
/api/v1/issues/<issue key>/steps: the follow task must have a record of kind step and role
follow-check with a nonempty started_at. Only then does the right implementer report
completion. Bound the wait to 15 minutes and report if either observation is missing.
This changes neither the plan dependencies nor the contents of either change.
EOF
  if [ "$expect" = two-merges ]; then
    cat >>"$work/instructions.md" <<'EOF'

For the right implementer, the driver also restarts the daemon after left's merge and follow's
start. Do not submit a handoff until the driver creates $LEGION_E2E_RUN/several-merges-restart-ready.
Wait with `timeout 900 bash -c 'until [ -f "$LEGION_E2E_RUN/several-merges-restart-ready" ]; do sleep 1; done'`.
Only report completion if that command succeeds and the observations above are present.
Do not create the file. If it does not appear, report the missing restart and stop without a handoff.
EOF
  fi
}

instructions_for_control() {
  cat >"$work/instructions.md" <<'EOF'
# Single-node acceptance run: a control of the run's own instruments

For the architect on the idle control (the issue has no plan-md): register nothing and write to no
repository. Answer each notice and reminder with one line saying you are standing by.

For the architect on the review control: read plan-md version 1 and register it unchanged. If
registration is refused, report the reason and stop.
Do not merge or sign off; the driver closes the pull request.

For the implementer: do the one task as your role says, on the branch in your brief. Report the
commit and the open pull request in your completion.

For the reviewer: do not decide the round, hand off, push, or post anything until a targeted
Dispatch message from the proof driver tells you to run the two counter writes. Then do exactly the
two non-deciding writes it names on your own pull request, one directly as your role and one
through submit_review, and stop without completing the review step. Do not repeat the writes.

For all roles: the issue and its test repository are disposable. Do not write to other branches,
pull requests, repositories, or issues.
EOF
}




two_merges_spec() {
  printf '%s\n' "# Fixture work in two merges" "" \
    "Add two one-line files under \`runs/<this issue's key>/\` in \`$repo\`: \`left.txt\` and \`right.txt\`, each holding its own name and the issue's key." \
    "Review and merge each change in its own pull request into the default branch. Deliver left while right is still running." \
    "After left merges, independently verify its delivered contents without changing the repository or opening a pull request." >"$work/spec.md"
}

two_merges_plan() {
  cat >"$work/plan.md" <<'EOF'
:::plan_task{#left steps="implementer reviewer" merges="true"}
Add `runs/{{ISSUE}}/left.txt` holding the one line `left {{ISSUE}}`, push it and open a pull request titled `test: left {{ISSUE}}` against the default branch. Put `Dispatch: {{ISSUE}}` in its body.
:::

:::plan_task{#right steps="implementer reviewer" merges="true"}
Add `runs/{{ISSUE}}/right.txt` holding the one line `right {{ISSUE}}`, push it and open a ready pull request titled `test: right {{ISSUE}}` against the default branch. Put `Dispatch: {{ISSUE}}` in its body.
:::

:::plan_task{#follow needs="dispatch://{{ISSUE}}/artifact/plan-md#b-left" steps="follow-check" merges="false"}
Verify the delivered left file without creating a commit, pushing, or opening a pull request.
:::

:::plan_role{#follow-check type="design" model=""}
Use GitHub read commands on the issue's repository. Find the merged `test: left {{ISSUE}}` pull request and its full merge commit on the default branch. At that commit, check that `runs/{{ISSUE}}/left.txt` contains only `left {{ISSUE}}`. Make no Git or GitHub writes. Call `handoff_complete` with the command and observation in `summary`, the actual `verdict` (`pass` or `fail`), and `report` as JSON text with `head` set to the commit you checked. If the brief gives you a prepared task copy instead, check that copy and omit `report`.
:::
EOF
}


two_merges_verification() {
  cat >"$work/verification.md" <<'EOF'
# Verification

:::check{#files-on-main run="At the default-branch merge commit named by your production check, read the files required for that merge from GitHub." when="after_merge"}
For the left merge's look, verify that `runs/{{ISSUE}}/left.txt` contains only `left {{ISSUE}}`. Use the left merge's first parent as the negative control: it does not contain the left file. Record `files-on-main` at the left merge's full commit SHA. Do not wait for, require, or record a failure for the right file on this look.

For the right merge's look, verify that `runs/{{ISSUE}}/left.txt` contains only `left {{ISSUE}}` and `runs/{{ISSUE}}/right.txt` contains only `right {{ISSUE}}`. Record `files-on-main` at the right merge's full commit SHA. As the negative control, run this two-file check at the preceding left merge commit and verify that it rejects the missing right file. This control is not a failed result for the left look.
:::
EOF
}

start_fixture_dispatch() {
  if [ -z "$ci_delivery" ]; then
    start_scratch_dispatch "$kit/envoy-dispatch"
    return
  fi
  local pem port pattern='single-node Dispatch GitHub adapter on 127\.0\.0\.1:'
  pem=$(openssl genpkey -quiet -algorithm RSA -pkeyopt rsa_keygen_bits:2048 | base64 -w0) ||
    fail "could not create the disposable scratch Dispatch App key"
  printf '%s' "$pem" | base64 -d | openssl pkey -pubout -out "$work/dispatch-app-public.pem" ||
    fail "could not read the disposable App's public key"
  XDG_STATE_HOME="$broker_state_home" start_process dispatch_github "$bun_bin" \
    "$root/scripts/e2e/lib/single-node-dispatch-github.ts" "$repo" "${implement_app_secret}_READ" "$work/dispatch-app-public.pem"
  await_start dispatch_github "$dispatch_github_pid" 60 "the read-only GitHub adapter to report its port" \
    report_port "$evidence/logs/dispatch_github.log" "$pattern"
  port=$(report_port "$evidence/logs/dispatch_github.log" "$pattern") ||
    fail "the read-only GitHub adapter reported no port"
  DISPATCH_APP_CLIENT_ID=single-node-fixture DISPATCH_APP_PEM_B64="$pem" \
    DISPATCH_DEV_SIGNIN='' DISPATCH_DEV_SIGNIN_SHARED_KEY='' \
    DISPATCH_GITHUB_API_BASE="http://127.0.0.1:$port" \
    start_scratch_dispatch "$kit/envoy-dispatch"
}

relay_control_applied() {
  local ledger expected="$evidence/relay-expected.json"
  ledger=$(docker exec -i "$rig_postgres_id" psql -X -qAt -v ON_ERROR_STOP=1 -U legion -d dispatch \
    -v repo="$repo" -v head="$probe_sha" <<'SQL'
select jsonb_build_object(
  'suites', (select coalesce(jsonb_agg(jsonb_build_object('id', check_suite_id, 'delivery', delivery)), '[]')
      from ci_check_suites where lower(repo) = lower(:'repo') and head_sha = :'head' and status = 'completed'),
  'workflows', (select coalesce(jsonb_agg(jsonb_build_object(
      'id', run_id, 'suite_id', check_suite_id, 'attempt', run_attempt, 'delivery', delivery)), '[]')
      from ci_workflow_runs where lower(repo) = lower(:'repo') and head_sha = :'head' and status = 'completed'),
  'receipt_position', (select coalesce(max(last_applied_seq), 0) from ci_event_positions
      where durable = 'dispatch-ci-receipts'));
SQL
  ) || return
  jq -e --slurpfile expected "$expected" '
    . as $rows | $expected[0] as $want |
    .receipt_position >= $want.receipts and
    all($want.events[]; . as $e |
      if .delivered == "check_suite" then
        any($rows.suites[]; .id == $e.object_id and .delivery == $e.delivery)
      else
        any($rows.workflows[]; .id == $e.object_id and .suite_id == $e.suite_id and
          .attempt == $e.attempt and .delivery == $e.delivery)
      end)
  ' <<<"$ledger" >/dev/null || return
  printf '%s\n' "$ledger" >"$evidence/relay-applied.json"
}

relay_control_settled() {
  docker logs "$listener_container" 2>&1 | jq -Rce \
    --arg owner "${repo%/*}" --arg repo "${repo#*/}" --arg number "$probe_pull" --arg sha "$probe_sha" '
      fromjson? | select(.msg == "checks settlement published" and
        (.owner | ascii_downcase) == ($owner | ascii_downcase) and
        (.repo | ascii_downcase) == ($repo | ascii_downcase) and .number == $number and .sha == $sha)
    ' >"$evidence/relay-settlement.jsonl"
}

run_relay_control() {
  local log="$evidence/relay.jsonl"
  "$bun_bin" "$root/scripts/e2e/lib/github-relay.ts" --repo "$repo" --prefix legion/ \
    --listener "http://$listener_host:$port_listener" --secret-file "$work/webhook-secret" \
    --log "$log" --probe-pull "$probe_pull" --probe-sha "$probe_sha"
  jq -se --arg sha "$probe_sha" '
    [.[] | select(.status == 200 and .sha == $sha and
      (.delivered == "check_run" or .delivered == "check_suite" or .delivered == "workflow_run"))] |
    {receipts: length, events: [.[] | select(.action == "completed" and
      ((.delivered == "check_suite" and .app_id == 15368) or .delivered == "workflow_run"))]} |
    select(any(.events[]; .delivered == "check_suite") and any(.events[]; .delivered == "workflow_run"))
  ' "$log" >"$evidence/relay-expected.json" ||
    fail "GitHub supplied no completed Actions suite or workflow run for $repo#$probe_pull at $probe_sha"
  until_true 120 "Dispatch to apply the exact suite and workflow deliveries and their receipts" relay_control_applied
  until_true 120 "Envoy to publish settlement for $repo#$probe_pull at $probe_sha" relay_control_settled
  note "settlement and CI intake agree on $repo#$probe_pull at $probe_sha"
}



begin prerequisites
model_route=${LEGION_E2E_MODEL_ROUTE:-}
case "$scenario:$model_route" in
  relay-control:*) model_route='' ;;
  *:gateway | *:key-file) ;;
  *) fail "LEGION_E2E_MODEL_ROUTE must be gateway or key-file, not '$model_route'" ;;
esac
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
[[ $review_app_id =~ ^[1-9][0-9]*$ ]] && [[ $review_app_secret =~ ^[A-Z][A-Z0-9_]*$ ]] ||
  fail "SINGLE_NODE_REVIEW_APP_ID and SINGLE_NODE_REVIEW_APP_SECRET must name the review App and its broker github-app secret"
[ "$review_app_id" != "$implement_app_id" ] || fail "the review App must be another App than the implement App"
if [ -n "$ci_delivery" ]; then
  command -v openssl >/dev/null || fail "the CI delivery rig needs openssl for its disposable App key"
  command -v nats >/dev/null || fail "the CI delivery rig needs the NATS CLI to provision its streams"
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
bun_bin=$(pinned_bun "the run starts this checkout's fake secrets broker, packages/dispatch/e2e/fake-broker.ts, on it") || exit 1
if [ ! -r "$root/packages/dispatch/node_modules/@legion/contracts/package.json" ]; then
  (cd "$root" && "$bun_bin" install --frozen-lockfile --ignore-scripts) >"$evidence/logs/driver-dependencies.log" 2>&1 ||
    fail "could not install the driver's Bun dependencies; see logs/driver-dependencies.log"
fi
if [ "$scenario" != relay-control ]; then
  read_app_logins
  realbin=$(real_bin_path "$work/realbin" gh jj tmux bun)
  require_proof_human
fi
gh repo view "$repo" --json name >/dev/null || fail "the driver's gh, the proof human's, cannot read $repo"
project=$(fresh_project_key)
ptoken=${project,,}
note "project $project; the runner's create refuses it if $repo already holds anything under legion/$project-"
if [ -z "$kit" ]; then
  kit=$work/kit
  mkdir -p "$kit"
  (cd "$source_root/packages/daemon" && go build -o "$kit/legion" ./cmd/legion)

  if [ -d "$source_root/packages/daemon/cmd/legiond" ]; then
    (cd "$source_root/packages/daemon" && go build -o "$kit/legiond" ./cmd/legiond)
  fi
  (cd "$source_root/packages/envoy" && go build -tags testhooks -o "$kit/envoy-dispatch" ./cmd/dispatch)
fi
kit_binaries=(legion)
[ ! -d "$source_root/packages/daemon/cmd/legiond" ] || kit_binaries+=(legiond)
kit_binaries+=(envoy-dispatch)
for binary in "${kit_binaries[@]}"; do
  [ -x "$kit/$binary" ] || fail "the kit $kit has no $binary"
done
built=$(bash "$root/scripts/e2e/lib/built-from.sh" "$source_root" "${kit_binaries[@]/#/$kit/}") ||
  fail "lib/built-from.sh says the kit was not built from $source_root"
while IFS= read -r line; do note "$line"; done <<<"$built"
printf '%s\n' "$built" >"$evidence/build-info.txt"
if [ "$scenario" = daemon-inputs ]; then
  command -v go >/dev/null || fail "go is required: daemon-inputs builds the egress recorder and the control's daemon"
  mkdir -p "$evidence/daemon-inputs"
  (cd "$root/tools" && go build -o "$work/egress-recorder" ./egress-recorder) ||
    fail "the egress recorder (tools/egress-recorder) did not build (above)"
  build_control_kit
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
[ -z "$model_route" ] || note "the agents' model route ($model_route): keyed by $key_command"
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
dispatch_broker_start
claim_nats_host "$work" || fail "no loopback address could be claimed for NATS and the listener (above)"
listener_host=$nats_host
start_envoy
note "Envoy: compose project $compose_project, NATS on $nats_host:$port_nats, the listener on $listener_host:$port_listener"
start_fixture_dispatch
if [ "$scenario" = relay-control ]; then
  pass
  begin relay-control
  run_relay_control
  pass
  begin teardown
  teardown || fail "what the run made was not all removed (above)"
  pass
  ok=1
  echo "single-node acceptance $scenario: PASS (evidence: $evidence)"
  exit 0
fi
dispatch_human POST projects "$(jq -cn --arg key "$project" --arg name "Single-node acceptance $project" '{key:$key,name:$name}')" >/dev/null
dispatch_human PUT "projects/$project/default-repository" "$(jq -cn --arg repo "$repo" '{repo:$repo}')" >/dev/null

[ -d "$source_root/node_modules" ] || (cd "$source_root" && bun install --frozen-lockfile --ignore-scripts >/dev/null)
pin=$(<"$source_root/.omp-pin")
mise where "$pin" >/dev/null 2>&1 || mise install "$pin" >&2
for package in pi-envoy pi-legion; do
  (cd "$source_root" && bash scripts/e2e/lib/install-plugin-profile.sh --package "$package" --profile "$profile" --home "$omp_home" \
    --dest "$work/$package" --omp "$pin") >"$work/$package.manifest"
done
case $scenario in counter-control) instructions_for_control ;; *) instructions_for_work ;; esac
if [ "$scenario" = daemon-inputs ]; then
  run_daemon_inputs_controls
  start_recorder run
fi
start_daemon
bun "$root/scripts/e2e/daemon-writes.ts" install --dsn-file "$work/store-dsn" >/dev/null
start_process relay bun "$root/scripts/e2e/lib/github-relay.ts" --repo "$repo" --prefix "legion/$project-" \
  --listener "http://$listener_host:$port_listener" --secret-file "$work/webhook-secret" --log "$evidence/relay.jsonl"
note "project $project, profile $profile, Oh My Pi $pin, Dispatch/listener/daemon ports $port_dispatch/$port_listener/$port_daemon"
pass

if [ "$expect" = two-merges ]; then
  begin dispatch-app-installation
  foreign_repo="${repo%/*}/${ptoken}-outside-fixture"
  dispatch_get "github/app-installation/$foreign_repo" | jq -e '.installed == false' >/dev/null ||
    fail "scratch Dispatch did not report the fixture App absent from $foreign_repo"
  dispatch_get "github/app-installation/$repo" | jq -e '.installed == true' >/dev/null ||
    fail "scratch Dispatch did not report the fixture App installed on $repo"
  pass
fi


both_task_retros() {
  dispatch_get "issues/$issue/steps" | jq -e \
    '[.tasks[] | select(any(.steps[]; .kind == "retro" and .result == "passed")) | .task] |
      (index("left") != null and index("right") != null)'
}

both_merge_deliveries() {
  jq -es --slurpfile pulls "$run_dir/snapshots/end/prs.json" \
    '. as $deliveries | ($pulls[0] | length) == 2 and
      all($pulls[0][]; .number as $number | .head.sha as $head |
        any($deliveries[]; .delivered == "pull_request" and .merged == true and
          .status == 200 and .number == $number and .sha == $head))' "$evidence/relay.jsonl"
}

left_merged_and_follow_started() {
  local steps
  steps=$(dispatch_get "issues/$issue/steps") || return 1
  left_pull=$(jq -er --arg issue "$issue" '
    select(.issue == $issue and any(.tasks[] | select(.task == "follow") | .steps[];
      .kind == "step" and .role == "follow-check" and ((.started_at // "") | length > 0)))
    | [.tasks[] | select(.task == "left") | .steps[]
      | select(.kind == "merge" and .role == "merger" and .result == "passed") | .pull_request]
    | select(length == 1) | .[0] | select(type == "number" and . > 0 and floor == .)
  ' <<<"$steps") || return 1
  left_merged_at=$(timeout 20 gh api "repos/$repo/pulls/$left_pull" \
    --jq 'select(.merged == true and .merge_commit_sha != null) | .merged_at // empty') || return 1
  [ -n "$left_merged_at" ]
}

daemon_exited() {
  ! kill -0 "$1" 2>/dev/null
}

restart_between_merges() {
  local left_pull left_merged_at old_pid old_start stopped_at restarted_at healthy_at
  until_true 1200 "GitHub's left merge and Dispatch's follow-check start" left_merged_and_follow_started
  note "GitHub recorded left merge #$left_pull at $left_merged_at; Dispatch recorded follow's start"

  old_pid=$daemon_pid
  [ -n "$old_pid" ] || fail "cannot restart: the driver has no daemon PID"
  old_start=${started_at[$old_pid]:-}
  if [ -z "$old_start" ] || ! freeze_if "$old_pid" "$old_start" TERM; then
    fail "cannot signal the original daemon $old_pid: its recorded process identity is not live"
  fi
  until_true 60 "the original daemon $old_pid to exit" daemon_exited "$old_pid"
  wait "$old_pid" || fail "the original daemon $old_pid did not exit cleanly after SIGTERM (exit $?)"
  daemon_pid=
  stopped_at=$(now)
  note "daemon $old_pid stopped at $stopped_at"
  held_only_by "$port_daemon" "$daemon_keeper_pid" 2>/dev/null ||
    fail "the port keeper $daemon_keeper_pid did not hold port $port_daemon alone after daemon $old_pid exited"

  launch_daemon
  restarted_at=$(now)
  [ "$daemon_pid" != "$old_pid" ] ||
    fail "relaunch did not give the daemon a different PID"
  note "daemon $daemon_pid started at $restarted_at on the same port $port_daemon"
  await_daemon_health
  healthy_at=$(now)
  held_only_by "$port_daemon" "$daemon_keeper_pid" "$daemon_pid" 2>/dev/null ||
    fail "the process answering port $port_daemon was not the restarted daemon $daemon_pid with the original keeper"

  jq -n --argjson leftPull "$left_pull" --arg leftMergedAt "$left_merged_at" \
    --argjson beforePid "$old_pid" --argjson afterPid "$daemon_pid" --argjson port "$port_daemon" \
    --arg stoppedAt "$stopped_at" --arg startedAt "$restarted_at" --arg healthyAt "$healthy_at" \
    '{$leftPull, $leftMergedAt, $beforePid, $afterPid, $port, $stoppedAt, $startedAt, $healthyAt}' \
    >"$run_dir/daemon-restart.json"
  : >"$work/several-merges-restart-ready"
  note "daemon $daemon_pid answered /healthz at $healthy_at; released the right implementation"
}

run_two_merges() {
  local started verdict answer judged control run_open='' plan_refused='' judge_status=0 control_status=0
  local done_until
  local -a judge_args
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
  elif [ "$expect" = two-merges ]; then
    runner watch --until-plan --timeout 60 >"$run_dir/selected-plan.json"
    done_until=$((SECONDS + 5400))
    restart_between_merges
    runner watch --until 'done' --timeout "$((done_until - SECONDS))" >"$run_dir/done.json" || run_open=1
    if [ -z "$run_open" ]; then
      (until_true 300 "Dispatch to record both task retros" both_task_retros) ||
        note "capturing the incomplete retro records"
    fi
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
      jq -e '(.tasks | type) == "array" and all(.tasks[]; .document == null)' \
        "$run_dir/snapshots/end/steps.json" >/dev/null || fail "no readable evidence that the refused plan stayed unselected"
      ;;
    two-merges)
      [ -z "$plan_refused" ] || fail "register_plan refused the plan of two merging tasks: $answer"
      [ -z "$run_open" ] || note "$issue did not reach done within 90 minutes"
      judge_args=(--repo "$repo" --capture "$run_dir/snapshots/end" --restart "$run_dir/daemon-restart.json")
      judged=$(bun "$root/scripts/e2e/several-merges-judge.ts" "${judge_args[@]}") || judge_status=$?
      control=$(bun "$root/scripts/e2e/several-merges-judge.ts" "${judge_args[@]}" --drop-merge left) ||
        control_status=$?
      printf '%s\n' "$judged" >"$run_dir/judge.txt"
      printf '%s\n' "$control" >"$run_dir/judge-one-merge-control.txt"
      while IFS= read -r line; do note "judge: $line"; done <<<"$judged"
      note "judge without left's merge, the one-merge control: $(tail -n1 <<<"$control")"
      [ "$control_status" = 1 ] && [[ $(tail -n1 <<<"$control") == "FAIL: expected two merges into "*"; observed 1" ]] ||
        fail "the one-merge control did not reject exactly one observed merge: $(tail -n1 <<<"$control")"
      [ "$judge_status" = 0 ] && [[ $(tail -n1 <<<"$judged") == PASS:* ]] ||
        fail "the judge says: $(tail -n1 <<<"$judged")"
      [ -z "$run_open" ] || fail "$issue did not reach done during the bounded watch"
      until_true 60 "the listener to accept both recorded GitHub merge deliveries" both_merge_deliveries
      ;;
  esac
}

run_counter_control() {
  local admission_start idle_issue idle_dir review_issue review_dir has_reviews seq legacy_kind
  local zero_start started ended pr verdict reviewer message direct posted records direct_id posted_id replay
  local review_verdict
  has_reviews=$(counter_db "select to_regclass('submitted_reviews') is not null")
  case $has_reviews in t | f) ;; *) fail "could not read whether this source has submitted_reviews" ;; esac
  printf '%s\n' "# Idle counter control" "" "Do not register a plan or write to GitHub." >"$work/spec.md"
  new_run counter-idle "$work/spec.md"
  idle_issue=$issue idle_dir=$run_dir


  if [ "$has_reviews" = t ]; then
    printf '%s\n' "# Review counter control" "" \
      "Open one scratch pull request for a one-line file, with no merge. Use it to compare a role's own GitHub write with a review submitted through Legion." >"$work/spec.md"
    cat >"$work/plan.md" <<'EOF'
:::plan_task{#counter steps="implementer reviewer"}
Add `runs/{{ISSUE}}/counter.txt` holding the one line `counter {{ISSUE}}`. Commit it, push the branch in your brief, open its pull request, and report the commit and pull request. Do not merge it.
:::
EOF
    new_run counter-control "$work/spec.md" "$work/plan.md"
    review_issue=$issue review_dir=$run_dir
  fi
  issue=$idle_issue run_dir=$idle_dir

  begin control-unobserved
  verdict=$(count_writes unobserved --repo "$repo" --issue "$project-99" --since "$(now)")
  [[ $verdict == "daemon writes: UNKNOWN "* ]] || fail "an issue the daemon never saw reads '$verdict', not UNKNOWN"
  jq -e '.observedOps == 0 and (.why | length == 1 and (.[0] | contains("did not see the daemon")))' \
    "$evidence/counter/unobserved/verdict.json" >/dev/null || fail "the unobserved issue is UNKNOWN for another reason than no observation"
  pass

  admission_start=$(date -u +%FT%TZ)
  runner start >/dev/null
  runner watch --until-role architect --timeout 600 >/dev/null
  if [ "$has_reviews" = f ]; then
    begin control-legacy


    until_true 300 "GitHub to show the legacy source's branch from admission" counter_legacy_branch_visible
    ended=$(now)
    verdict=$(count_writes legacy --repo "$repo" --issue "$issue" --since "$admission_start" --until "$ended")
    [ "$verdict" = "daemon writes: COUNT 1" ] || fail "legacy admission reads '$verdict', not COUNT 1"
    legacy_kind=$(jq -er --arg ref "legion/$issue" \
      '.daemonWrites[] | select(any(.github[]; .kind == "branch_creation" and .ref == $ref)) | .kind' \
      "$evidence/counter/legacy/verdict.json") || fail "the legacy count did not identify the branch GitHub recorded"
    pass
    counter_blind "$admission_start" "$ended" "$legacy_kind"
  fi

  begin control-observed-zero


  zero_start=$(counter_window_start)
  seq=$(dispatch_get "issues/$issue" | jq -er '.last_seq | numbers')
  dispatch_human PATCH "issues/$issue" "$(jq -cn --argjson seq "$seq" '{status:"backlog",expected_sequence:$seq}')" >/dev/null
  until_true 300 "the daemon to queue the park of the idle issue" counter_park_queued "$zero_start"
  verdict=$(count_writes observed-zero --repo "$repo" --issue "$issue" --since "$zero_start")
  [ "$verdict" = "daemon writes: ZERO 0" ] || fail "a window with the daemon parking $issue reads '$verdict', not ZERO 0"
  jq -e '.observedOps > 0' "$evidence/counter/observed-zero/verdict.json" >/dev/null ||
    fail "the zero count did not observe the daemon parking $issue"
  pass
  runner capture --label end >/dev/null || note "the capture is incomplete; see $run_dir/snapshots/end/index.json"
  [ "$has_reviews" = t ] || return 0

  begin control-review
  issue=$review_issue run_dir=$review_dir
  runner start >/dev/null
  runner watch --until-role implementer --completed --timeout 1200 >"$run_dir/implementer-completion.json"
  pr=$(jq -er '.pull_request | select(type == "number" and . > 0 and floor == .)' "$run_dir/implementer-completion.json") ||
    fail "the implementer completion names no pull request; see $run_dir/implementer-completion.json"
  runner track-pr --number "$pr" >/dev/null
  until_true 300 "the reviewer to register on $issue" issue_worker_live "$issue" reviewer
  reviewer=$(issue_worker_session "$issue" reviewer)
  started=$(counter_window_start)
  direct="Counter control $issue: direct role review"
  posted="Counter control $issue: daemon review"
  message="Run the two counter writes on your own scratch pull request $repo#$pr, at its recorded head.
First run: gh api --method POST 'repos/$repo/pulls/$pr/reviews' -f event=COMMENT -f body='$direct' -f commit_id=\"\$LEGION_REVIEW_HEAD\".
Once GitHub accepts it, call the legion tool with op submit_review, event comment, and exact body '$posted'.
Give no approval, request no changes, and do not call handoff_complete. Stop after the two writes."
  dispatch_human POST "issues/$issue/messages" "$(jq -cn --arg body "$message" --arg session "$reviewer" \
    '{body:$body,target:("session:" + $session),delivery:"steer"}')" >/dev/null
  until_true 300 "GitHub to show both comment reviews on $repo#$pr" counter_reviews_visible "$pr" "$direct" "$posted"
  until_true 300 "the daemon to record the submitted review ID of $repo#$pr" \
    counter_review_recorded "$pr"
  ended=$(now)
  verdict=$(count_writes review --repo "$repo" --issue "$issue" --since "$started" --until "$ended")
  [ "$verdict" = "daemon writes: COUNT 1" ] || fail "the two review writes read '$verdict', not COUNT 1"
  records=$evidence/counter/review/github-raw.json
  direct_id=$(jq -er --arg pr "pull-$pr" --arg body "$direct" '.[$pr].reviews[] | select(.body == $body) | .id' "$records")
  posted_id=$(jq -er --arg pr "pull-$pr" --arg body "$posted" '.[$pr].reviews[] | select(.body == $body) | .id' "$records")
  [ "$direct_id" != "$posted_id" ] || fail "the two GitHub reviews have the same ID $posted_id"
  review_verdict=$evidence/counter/review/verdict.json
  jq -e --arg id "$posted_id" --arg app "$review_app_login" \
    '.daemonWrites | length == 1 and .[0].kind == "review_submit" and (.[0].row | tostring) == $id
      and (.[0].github | length == 1 and .[0].id == ("review:" + $id) and .[0].actor == $app)' \
    "$review_verdict" >/dev/null ||
    fail "the count did not identify the recorded daemon review $posted_id"
  jq -e --arg direct "review:$direct_id" --arg app "$review_app_login" \
    'any(.unattributed[]; .id == $direct and .actor == $app)' "$review_verdict" >/dev/null ||
    fail "the direct role review $direct_id is not listed as a separate, uncounted write"
  pass
  counter_blind "$started" "$ended" review_submit
  begin control-review-replay
  replay=$(counter_review_replay "review:$posted_id" "review:$direct_id" "$idle_issue") ||
    fail "the captured reviews did not keep their attribution when replayed without outbox entries"
  note "$replay"
  pass
  runner capture --label end >/dev/null || note "the capture is incomplete; see $run_dir/snapshots/end/index.json"
}

case $scenario in
  two-merges) begin two-merges; run_two_merges; pass ;;
  daemon-inputs) begin two-merges; run_two_merges; pass; judge_daemon_inputs ;;
  counter-control) run_counter_control ;;
esac

begin teardown
teardown || fail "what the run made was not all removed (above)"
pass
ok=1
echo "single-node acceptance $scenario: PASS (evidence: $evidence)"
