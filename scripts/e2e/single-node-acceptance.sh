#!/usr/bin/env bash









set -Eeuo pipefail
case ${BASH_SOURCE[0]} in */*) e2e_script_dir=${BASH_SOURCE[0]%/*} ;; *) e2e_script_dir=. ;; esac
# shellcheck source-path=SCRIPTDIR source=lib/subreaper.sh
. "$e2e_script_dir/lib/subreaper.sh"

usage() {
  printf '%s\n' 'usage: single-node-acceptance.sh --scenario two-merges|counter-control|relay-control|tree-stop|v-forward-judge|v-own-work --source CHECKOUT [--kit DIR] [--control CONTROL]' \
    '  two-merges:      --expect refused (register_plan refuses the plan) or two-merges' \
    '  counter-control: the counter'\''s own controls' \
    '  relay-control:   --probe-pull NUMBER --probe-sha SHA for an open same-repository Legion pull request' \
    '  v-forward-judge and v-own-work accept --case NAME for one development trial and --preflight to stop before services start' \
    '  --boot-preflight: start the isolated role rig and verify daemon boot without admitting a fixture issue' \
    '  tree-stop:       takes no --expect; --control child-left-running counts the moved child among the sessions the parent'\''s stop must end, so the run must FAIL'
}
scenario='' source_root='' kit='' expect='' tree_stop_control=''
probe_pull='' probe_sha='' ci_delivery='' proof_case='' proof_preflight=''
while [ "$#" -gt 0 ]; do
  case "$1" in
    --help) usage; exit 0 ;;
    --preflight) proof_preflight=prerequisites; shift ;;
    --boot-preflight) proof_preflight=boot; shift ;;
    --scenario | --source | --kit | --expect | --probe-pull | --probe-sha | --control | --case)
      [ "$#" -ge 2 ] || { usage >&2; exit 2; }
      case "$1" in
        --scenario) scenario=$2 ;;
        --source) source_root=$2 ;;
        --kit) kit=$2 ;;
        --expect) expect=$2 ;;
        --probe-pull) probe_pull=$2 ;;
        --probe-sha) probe_sha=$2 ;;
        --control) tree_stop_control=$2 ;;
        --case) [ -n "$2" ] || { usage >&2; exit 2; }; proof_case=$2 ;;
      esac
      shift 2 ;;
    *) usage >&2; exit 2 ;;
  esac
done
case "$scenario:$tree_stop_control" in
  tree-stop: | tree-stop:child-left-running | *:) ;;
  *) usage >&2; exit 2 ;;
esac
case "$scenario:$expect:$probe_pull:$probe_sha" in
  two-merges:refused:: | counter-control::: | tree-stop:::) ;;
  two-merges:two-merges::) ci_delivery=1 ;;
  v-forward-judge::: | v-own-work:::) ci_delivery=1 ;;
  relay-control::[1-9]*:*)
    [[ $probe_pull =~ ^[1-9][0-9]*$ && $probe_sha =~ ^[0-9a-f]{40}$ ]] || { usage >&2; exit 2; }
    ci_delivery=1 ;;
  *) usage >&2; exit 2 ;;
esac
case "$scenario:$proof_case" in
  *: | v-forward-judge:retro | v-forward-judge:passing-merger | v-forward-judge:review-wait | v-forward-judge:required-check-refusal | \
    v-own-work:review-text | v-own-work:review-behavior | v-own-work:test-author-pass | v-own-work:test-ineffective) ;;
  *) usage >&2; exit 2 ;;
esac
case "$scenario:$proof_preflight" in
  v-own-work: | v-forward-judge:)
    [ -n "${LEGION_E2E_GITHUB_EVENTS_NATS_URL:-}" ] ||
      { echo 'these role trials need LEGION_E2E_GITHUB_EVENTS_NATS_URL for Envoy GitHub events' >&2; exit 2; }
    [ -n "${LEGION_E2E_GITHUB_EVENTS_SUBSCRIBED_AT:-}" ] ||
      { echo 'these role trials need LEGION_E2E_GITHUB_EVENTS_SUBSCRIBED_AT from the confirmed Envoy subscription' >&2; exit 2; }
    relay_mode=(--envoy-events)
    ;;
  *) relay_mode=() ;;
esac
if [ -n "$proof_preflight" ] && [[ $scenario != v-forward-judge && $scenario != v-own-work ]]; then
  usage >&2
  exit 2
fi
[ -d "$source_root/packages/daemon" ] || { echo "--source must name a Legion checkout" >&2; exit 2; }
source_root=$(cd "$source_root" && pwd -P)

root=$(cd "$(dirname "$0")/../.." && pwd)
secrets=$(mktemp -d -p /dev/shm legion-sna.$$.XXXXXXXX)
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
model_proxy_pid=
model_proxy_url=
review_git_dir=
github_route=
verdict_app_id=
airlock_bundle="$work/airlock-bundle.pem"
runner_active=
runner_active_dir=
port_daemon=
port_listener=
port_dispatch=
port_nats=


nats_host=
listener_host=
dispatch_base=

dispatch_actor=
issue=
run_dir=
run_dirs=()
timeout_hook=
tree_stop_cap=3
tree_stop_owed=
[ "$scenario" != tree-stop ] || tree_stop_owed=1
tree_stop_dir=
tree_stop_failures=()
tree_stop_unknowns=()
tree_stop_p_live=()
tree_stop_c_live=()
tree_stop_watched=()
tree_stop_stopped=()
tree_stop_left=()

begin() { check=$1; printf '== %s\n' "$check"; }
note() { printf '   %s\n' "$*"; }
pass() { printf 'ok %s\n' "$check"; }
fail() { printf 'FAIL %s: %s\n' "$check" "$*" >&2; exit 1; }
# shellcheck source-path=SCRIPTDIR source=lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/rig-services.sh
. "$root/scripts/e2e/lib/rig-services.sh"
rig_path=$PATH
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
# shellcheck source-path=SCRIPTDIR source=lib/airlock.sh
. "$root/scripts/e2e/lib/airlock.sh"
# shellcheck source-path=SCRIPTDIR source=lib/model-endpoint.sh
. "$root/scripts/e2e/lib/model-endpoint.sh"
# shellcheck source-path=SCRIPTDIR source=../../packages/envoy/scripts/lib/nats-host.sh
. "$root/packages/envoy/scripts/lib/nats-host.sh"
case $scenario in
  v-forward-judge)
    # shellcheck source-path=SCRIPTDIR source=lib/forward-judge-scenario.sh
    . "$root/scripts/e2e/lib/forward-judge-scenario.sh" ;;
  v-own-work)
    # shellcheck source-path=SCRIPTDIR source=lib/own-work-scenario.sh
    . "$root/scripts/e2e/lib/own-work-scenario.sh" ;;
esac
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
  local ref=$1 attempt out inspect_status
  for attempt in 1 2 3 4 5 6; do
    rig_docker rm -f -v "$ref" >/dev/null 2>&1 || true
    inspect_status=0 rig_docker_complete=no rig_docker_reason=
    rig_docker container inspect "$ref" >/dev/null 2>"$work/remove-container-inspect.err" || inspect_status=$?
    if [[ $rig_docker_complete != yes || $inspect_status != 0 ]]; then
      out=$(<"$work/remove-container-inspect.err")
      if [[ $rig_docker_complete == yes && $inspect_status == 1 && ${out,,} == *"no such container"* ]]; then return 0; fi
      printf 'docker container inspect could not say whether %s is gone: status %s (%s, bound %s s): %s\n' \
        "$ref" "$inspect_status" "${rig_docker_reason:-unreported}" "$rig_docker_wait" "$out" >&2
      [ "$rig_docker_complete" = yes ] || return 1
    fi
    [ "$attempt" = 6 ] || sleep 10
  done
  if [ "$inspect_status" = 0 ]; then printf 'docker still holds %s\n' "$ref" >&2; fi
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
  rig_docker logs "$listener_container" >"$evidence/logs/listener.log" 2>&1 || true
  ENVOY_IMAGE_TAG=unused ENVOY_MACHINE_ID=unused envoy_compose "$rig_service_wait" down -v --rmi local --remove-orphans --timeout 30 \
    >>"$evidence/logs/envoy-compose.log" 2>&1 ||
    printf 'docker compose down of %s failed (logs/envoy-compose.log)\n' "$compose_project" >&2
  if ! containers=$(rig_docker ps -aq --filter "label=com.docker.compose.project=$compose_project" && [ "$rig_docker_complete" = yes ]) ||
    ! volumes=$(rig_docker volume ls -q --filter "label=com.docker.compose.project=$compose_project" && [ "$rig_docker_complete" = yes ]) ||
    ! images=$(rig_docker image ls -q --filter "reference=$compose_project-*" && [ "$rig_docker_complete" = yes ]); then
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
  # An exit inside until_true (rig.sh) runs this with its poll context still set, and docker_call
  # then refuses each call as a poll's: the removals below are no poll.
  rig_docker_registration_file='' rig_docker_poll_id='' rig_docker_poll_result_file='' rig_docker_registration_error_fd=''
  [ -z "$teardown_done" ] || return "$teardown_status"
  teardown_done=1
  rm -f "$secrets/agent-model-key" "$secrets/agent-key-header" "$work/store-dsn"
  rm -rf "$work/model-gateway-key"
  retire_airlock_guard
  stop_agents || { failed=1; echo "teardown: the run's agents were not all stopped (above)" >&2; }
  stop_pid "$model_proxy_pid"
  stop_runner || { failed=1; echo "teardown: the runner the driver waited on was not stopped (above)" >&2; }
  remove_run_github || { failed=1; echo "teardown: the run's GitHub objects were not all removed (above)" >&2; }
  stop_pid "$dispatch_pid"
  stop_pid "$dispatch_github_pid"
  stop_pid "$dispatch_identity_issuer_pid"
  stop_pid "$dispatch_broker_pid"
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
  rm -rf "$secrets"
  release_nats_host
  teardown_status=$failed
  return "$failed"
}

cleanup() {
  local status=$? removed=0
  set +e
  # A second signal would cut the removals short.
  trap '' HUP INT TERM
  trap 'printf "cleanup warning: line %s exited %s\n" "$LINENO" "$?" >&2' ERR
  teardown || removed=$?
  if [ -n "${ok:-}" ] && [ "$removed" = 0 ]; then rm -rf "$work"; else printf "the run's scratch workspace is %s\n" "$work" >&2; fi
  printf "the run's evidence is %s\n" "$evidence" >&2
  [ -z "$tree_stop_owed" ] || printf 'tree-stop: UNKNOWN the run ended at %s before its verdict (above)\n' "$check"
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

# The compose project's calls, bounded at $1 seconds.
envoy_compose() {
  local seconds=$1
  shift
  rig_docker --within "$seconds" compose -p "$compose_project" -f "$envoy_compose_file" -f "$work/envoy.compose.yml" "$@"
}





build_prebuilt_listener_image() {
  local commit=$1 expected_digest=$2 context=$work/listener-image
  local image_id
  mkdir "$context"
  cp -- "$kit/envoy-listener" "$context/envoy-listener"
  [ "$(sha256sum "$context/envoy-listener" | cut -d' ' -f1)" = "$expected_digest" ] ||
    fail "the listener changed after the kit was verified"
  awk '
    /^FROM docker.io\/library\/debian:bookworm-slim@sha256:/ { printing = 1 }
    /^COPY --from=build \/out\/envoy-listener / { exit }
    printing { print }
  ' "$source_root/packages/envoy/docker/Dockerfile" >"$context/Dockerfile"
  [ -s "$context/Dockerfile" ] || fail "the subject Dockerfile has no pinned listener runtime stage"
  cat >>"$context/Dockerfile" <<EOF
COPY envoy-listener /usr/local/bin/envoy-listener
LABEL org.opencontainers.image.revision=$commit
LABEL org.cybermonklabs.envoy.listener.sha256=$expected_digest
USER envoy
ENTRYPOINT ["envoy-listener"]
EOF
  envoy_image="legion-sna-prebuilt-envoy:$commit-$run_word"
  rig_docker --within "$rig_build_wait" build -t "$envoy_image" "$context" >"$evidence/logs/envoy-image.log" 2>&1 ||
    fail "the prebuilt listener image did not build; see logs/envoy-image.log"
  image_id=$(rig_docker image inspect -f '{{.Id}}' "$envoy_image") || return
  printf '%s %s %s\n' "$image_id" "$commit" "$expected_digest" >"$evidence/listener-image.txt"
}

build_envoy_image() {
  local commit label out inspect_status=0 rig_docker_complete=no rig_docker_reason=
  commit=$(git -C "$source_root" rev-parse HEAD) || fail "--source is no git checkout"
  [ -z "$(git -C "$source_root" status --porcelain)" ] ||
    fail "--source holds changes no commit holds, so an Envoy image of it would carry them under $commit"
  if [ -n "${verified_listener_digest:-}" ]; then
    build_prebuilt_listener_image "$commit" "$verified_listener_digest"
    return
  fi
  envoy_image=legion-sna-envoy:$commit
  rig_docker image inspect "$envoy_image" >/dev/null 2>"$work/envoy-image-inspect.err" || inspect_status=$?
  if [[ $rig_docker_complete != yes || $inspect_status != 0 ]]; then
    out=$(<"$work/envoy-image-inspect.err")
    [[ $rig_docker_complete == yes && $inspect_status == 1 && ${out,,} == *"no such image"* ]] ||
      fail "docker image inspect of $envoy_image returned $inspect_status (${rig_docker_reason:-unreported}, bound $rig_docker_wait s): $out"
    note "building $envoy_image from --source's packages/envoy/docker/Dockerfile (logs/envoy-image.log)"
    rig_docker --within "$rig_build_wait" build -f "$source_root/packages/envoy/docker/Dockerfile" --build-arg "LEGION_COMMIT=$commit" \
      -t "$envoy_image" "$source_root" >"$evidence/logs/envoy-image.log" 2>&1 ||
      fail "the Envoy image of $commit did not build; see logs/envoy-image.log"
  fi
  label=$(rig_docker image inspect -f '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$envoy_image") ||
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
  # Dispatch's identity at the listener (dispatch_identity_start) goes into the override below, as
  # more of the listener's own settings. Compose reads each value as a double-quoted YAML scalar and
  # interpolates it, so none may hold a quote, a backslash, a dollar sign or a line break. Check them
  # all before the override is written.
  local setting setting_grammar=$'^[A-Z_]+=[^"\\$\n]*$'
  for setting in "${dispatch_identity_listener_env[@]}"; do
    [[ $setting =~ $setting_grammar ]] ||
      fail "Dispatch's identity setting ${setting%%=*} cannot be written into $work/envoy.compose.yml"
  done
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
      ENVOY_VERDICT_APP_ID: "$verdict_app_id"
EOF
  for setting in "${dispatch_identity_listener_env[@]}"; do
    printf '      %s: "%s"\n' "${setting%%=*}" "${setting#*=}"
  done >>"$work/envoy.compose.yml"
  envoy_compose_started=1
  local up=0 rig_docker_complete=no
  if [ -n "$ci_delivery" ]; then
    printf '%s\n' '      ENVOY_GITHUB_CI_COPIES: "on"' '      ENVOY_CI_LANE: "on"' >>"$work/envoy.compose.yml"
    ENVOY_IMAGE_TAG=unused ENVOY_MACHINE_ID=unused envoy_compose "$((rig_service_wait + rig_docker_wait))" up -d --wait \
      --wait-timeout "$rig_service_wait" nats >>"$evidence/logs/envoy-compose.log" 2>&1 || up=$?
    [ "$rig_docker_complete" != yes ] || envoy_compose_answered=1
    [[ $rig_docker_complete == yes && $up == 0 ]] || fail "NATS did not come up; see logs/envoy-compose.log"
    provision_ci_streams >>"$evidence/logs/envoy-compose.log" 2>&1 ||
      fail "the CI streams or Dispatch durables did not provision; see logs/envoy-compose.log"
  fi
  envoy_compose_answered=
  ENVOY_IMAGE_TAG=unused ENVOY_MACHINE_ID="legion-sna-$$" NATS_PORT="$port_nats" NATS_MONITOR_PORT="$monitor" \
    ENVOY_LISTENER_PORT="$port_listener" ENVOY_API_TOKEN="$(cat "$work/envoy-token")" \
    ENVOY_GITHUB_WEBHOOK_SECRET="$(cat "$work/webhook-secret")" \
    envoy_compose "$((rig_service_wait + rig_docker_wait))" up -d --wait --wait-timeout "$rig_service_wait" \
    >>"$evidence/logs/envoy-compose.log" 2>&1 || up=$?
  # An unfinished Compose call may still have asked the daemon to create containers.
  [ "$rig_docker_complete" != yes ] || envoy_compose_answered=1
  [[ $rig_docker_complete == yes && $up == 0 ]] ||
    fail "the compose project $compose_project did not come up; see logs/envoy-compose.log"
  until_true 60 "the Envoy listener to answer /v1/sessions" listener_answers
}

listener_answers() { curl -fsS -H "@$work/envoy-auth-header" "http://$listener_host:$port_listener/v1/sessions" >/dev/null; }

check_repository() {
  [ "$repo" = sjawhar/legion-smoke ] ||
    fail "SINGLE_NODE_REPOSITORY is $repo: this rehearsal opens, merges and deletes GitHub objects only on sjawhar/legion-smoke"
}

abort_if_guard_ended() {
  [ ! -s "$evidence/pane-endpoint-violation.txt" ] || fail "ABORT: $(<"$evidence/pane-endpoint-violation.txt")"
}

github_uses_airlock() {
  [ "${github_route:-}" = proxy ] && [ "${SINGLE_NODE_PROXY_TRANSPORT:-airlock}" = airlock ]
}

read_github_route() {
  local route_choice="set both SINGLE_NODE_REVIEW_APP_ID and SINGLE_NODE_REVIEW_APP_SECRET for the broker route, where the review role acts as a second App through the broker's release of its github-app secret, or neither for the proxy route, where both roles act as the implement App through the secrets broker's airlock proxy; no value is printed"
  implement_app_id=${SINGLE_NODE_IMPLEMENT_APP_ID:-$default_implement_app_id}
  implement_app_secret=$default_implement_app_secret
  review_app_id='' review_app_secret='' github_apps_read=()
  if [ -n "${SINGLE_NODE_REVIEW_APP_ID+set}" ] && [ -n "${SINGLE_NODE_REVIEW_APP_SECRET+set}" ]; then
    github_route=broker
    implement_app_secret=${SINGLE_NODE_IMPLEMENT_APP_SECRET:-$default_implement_app_secret}
    review_app_id=$SINGLE_NODE_REVIEW_APP_ID review_app_secret=$SINGLE_NODE_REVIEW_APP_SECRET
    [[ $implement_app_id =~ ^[1-9][0-9]*$ ]] && [[ $implement_app_secret =~ ^[A-Z][A-Z0-9_]*$ ]] ||
      fail "SINGLE_NODE_IMPLEMENT_APP_ID and SINGLE_NODE_IMPLEMENT_APP_SECRET must name the implement App and its broker github-app secret"
    [[ $review_app_id =~ ^[1-9][0-9]*$ ]] && [[ $review_app_secret =~ ^[A-Z][A-Z0-9_]*$ ]] ||
      fail "SINGLE_NODE_REVIEW_APP_ID and SINGLE_NODE_REVIEW_APP_SECRET must name the review App and its broker github-app secret"
    [ "$review_app_id" != "$implement_app_id" ] || fail "the review App must be another App than the implement App"
    verdict_app_id=$review_app_id
  elif [ -n "${SINGLE_NODE_REVIEW_APP_ID+set}" ]; then
    fail "SINGLE_NODE_REVIEW_APP_ID is set and SINGLE_NODE_REVIEW_APP_SECRET is not: $route_choice"
  elif [ -n "${SINGLE_NODE_REVIEW_APP_SECRET+set}" ]; then
    fail "SINGLE_NODE_REVIEW_APP_SECRET is set and SINGLE_NODE_REVIEW_APP_ID is not: $route_choice"
  else
    github_route=proxy
    [ -z "${SINGLE_NODE_IMPLEMENT_APP_SECRET+set}" ] ||
      fail "SINGLE_NODE_IMPLEMENT_APP_SECRET is set, but the proxy route, taken with neither SINGLE_NODE_REVIEW_APP_ID nor SINGLE_NODE_REVIEW_APP_SECRET, reads no github-app secret: the implement App acts through the broker profiles $app_proxy_write_profile and $app_proxy_read_profile. Unset it, or $route_choice"
    [[ $implement_app_id =~ ^[1-9][0-9]*$ && ${#implement_app_id} -le 12 ]] ||
      fail "SINGLE_NODE_IMPLEMENT_APP_ID must be the implement App's numeric id (1 to 12 digits, no leading zero); its value is not printed"
    verdict_app_id=$implement_app_id
    github_apps_read=(implement)
  fi
  case "${SINGLE_NODE_PROXY_TRANSPORT:-airlock}" in
    airlock) ;;
    release)
      [ "$github_route" = proxy ] ||
        fail "SINGLE_NODE_PROXY_TRANSPORT=release needs the proxy route's single App"
      [ -z "${HTTPS_PROXY:-}${https_proxy:-}${ALL_PROXY:-}${all_proxy:-}" ] ||
        fail "SINGLE_NODE_PROXY_TRANSPORT=release needs direct access to GitHub with no HTTPS proxy"
      ;;
    *) fail "SINGLE_NODE_PROXY_TRANSPORT must be airlock or release" ;;
  esac
}

note_github_route() {
  local roles reader
  case $github_route in
    proxy)
      if github_uses_airlock; then
        roles="the implement and the review role both act as $implement_app_login (app id $implement_app_id) through the secrets broker's airlock proxy, a write with the placeholder of the profile $app_proxy_write_profile and a read-only request with that of $app_proxy_read_profile, each narrowed to $repo"
        reader=$app_proxy_read_profile
      else
        roles="the implement and the review role both act as $implement_app_login (app id $implement_app_id) through direct installation token releases from $implement_app_secret and ${implement_app_secret}_READ, narrowed to $repo"
        reader=${implement_app_secret}_READ
      fi ;;
    *)
      roles="the implement role acts as $implement_app_login (app id $implement_app_id) through the broker's release of its github-app secret $implement_app_secret, the review role as $review_app_login (app id $review_app_id) through $review_app_secret, each with _READ appended for a read-only request"
      reader=${implement_app_secret}_READ ;;
  esac
  [ -z "${ci_delivery:-}" ] || roles+=", and scratch Dispatch reads $repo through $reader"
  note "GitHub, on the $github_route route: $roles; the proof human $proof_human acts through the driver's gh"
}




role_app_entry() {
  local command
  if [ "$#" = 4 ]; then
    # shellcheck disable=SC2016
    printf -v command 'P=%s${LEGION_GITHUB_READ_ONLY:+_READ}; exec agent-secrets "$P" --target '\''%s'\'' --ttl 1h --reason=legion-live-proof-github-app-token -- printenv "$P"' "$3" "$4"
  else
    command=$(app_token_command "$3")
  fi
  printf '  %s:\n    app_id: "%s"\n    token_command: %s\n' "$1" "$2" \
    "$(printf '%s%s' "$dispatch_broker_client_preamble" "$command" | jq -Rs .)"
}



write_role_apps() {
  if github_uses_airlock; then
    github_apps_client_preamble=$dispatch_broker_client_preamble
    write_github_apps --proxy "$repo" implement review
    return
  fi
  {
    printf 'github_apps:\n'
    if [ "$github_route" = proxy ]; then
      role_app_entry implement "$implement_app_id" "$implement_app_secret" "$repo"
      printf '  one_app_for_both_roles: true\n'
    else
      role_app_entry implement "$implement_app_id" "$implement_app_secret"
      role_app_entry review "$review_app_id" "$review_app_secret"
    fi
  } >"$work/github-apps.yaml"
}

write_legion_config() {

  local -a pane_env=("RUSTUP_HOME=${RUSTUP_HOME:-$HOME/.rustup}" "CARGO_HOME=${CARGO_HOME:-$HOME/.cargo}") edits=()
  local review_setting=
  local provider_url=${model_proxy_url:-$model_base_url}
  [ -z "$provider_url" ] || pane_env+=("ANTHROPIC_BASE_URL=$provider_url")
  [ "${scenario:-}" != tree-stop ] || edits+=(-e "s/^admission_cap: 1\$/admission_cap: $tree_stop_cap/")
  if github_uses_airlock; then
    pane_env+=("GIT_SSL_CAINFO=$airlock_bundle")
  fi
  if [ "${github_route:-}" = proxy ] && [ "${expect:-}" != refused ]; then
    review_setting="  $project: {review_on_github: comment}"
    edits+=(-e "s/^  $project: {}\$/$review_setting/")
  fi
  {
    scratch_legion_config | sed -e '' "${edits[@]}"
    cat "$work/github-apps.yaml"
    scratch_pane_env "${pane_env[@]}"
  } >"$work/legion.yaml"
  [ "${scenario:-}" != tree-stop ] || grep -qx "admission_cap: $tree_stop_cap" "$work/legion.yaml" ||
    fail "legion.yaml holds no admission_cap: $tree_stop_cap, which P, C and Q need to run at once"
  [ -z "$review_setting" ] || grep -qxF "$review_setting" "$work/legion.yaml" ||
    fail "legion.yaml gives $project no review_on_github: comment, which the proxy route's one App needs: GitHub refuses an App's approval of its own pull request"
}

start_daemon() {
  keep_port daemon_keeper port_daemon
  write_legion_config
  launch_daemon
  await_daemon_health
}

launch_daemon() {
  local -a daemon=("${dispatch_broker_daemon_env[@]}" "$kit/legion" start --config "$work/legion.yaml")
  local -a omp_unsets=()
  local daemon_path=$realbin:$rig_path
  case ${scenario:-} in
    v-forward-judge | v-own-work)
      omp_unsets=(-u LEGION_OMP_PATH)
      daemon_path+=${review_git_dir:+:$review_git_dir}
      ;;
  esac
  if github_uses_airlock; then
    airlock_daemon_run "single-node acceptance runs its Legion daemon as the implement App on $repo through the airlock proxy"
    daemon=("${airlock_run[@]}" env "${daemon[@]}")
  fi
  start_kept daemon daemon_keeper LEGION_LISTEN_FD -- \
    env -u NATS_NKEY_SEED -u NATS_NKEY_SEED_FILE -u NATS_DAEMON_NKEY_SEED -u NATS_DAEMON_NKEY_SEED_FILE \
    -u GH_PUBLIC_REPO_PAT -u SAMI_GH_PUBLIC_REPO_PAT "${app_key_unsets[@]}" "${session_unsets[@]}" "${omp_unsets[@]}" -u ANTHROPIC_API_KEY \
    HOME="$omp_home" OMP_PROFILE="$profile" PATH="$(legion_path "$state" "$daemon_path")" \
    "${daemon[@]}"
}

await_daemon_health() {
  await_start daemon "$daemon_pid" 180 "the Go daemon to answer /healthz" \
    curl -fsS --max-time 5 "http://127.0.0.1:$port_daemon/healthz"
  if github_uses_airlock; then guard_airlock_grant; fi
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
  local -a watched=()
  shift 2
  if [ "$BASHPID" = "$$" ] && [ -n "$relay_pid" ] && ! kill -0 "$relay_pid" 2>/dev/null; then
    relay_pid=
    fail "the GitHub relay stopped before the runner's $command: $(tail -n1 "$evidence/relay.jsonl" 2>/dev/null)"
  fi
  if [ "$BASHPID" = "$$" ] && [ -n "${guard_pid:-}" ] && [ -s "$evidence/pane-endpoint-violation.txt" ]; then
    fail "ABORT before the runner's $command: $(<"$evidence/pane-endpoint-violation.txt")"
  fi
  STAGING_RUN_TARGET=single-node STAGING_RUN_PROJECT="$project" STAGING_RUN_REPOSITORY="$repo" \
    STAGING_RUN_BASE_BRANCH="${proof_base:-}" \
    STAGING_RUN_DISPATCH_URL="$dispatch_base" STAGING_RUN_SCRATCH_TOKEN="$(cat "$work/dispatch-token")" \
    bun "$root/scripts/e2e/staging-run.ts" "$command" --run-dir "$dir" "$@" &


  runner_active=$! runner_active_dir=$dir
  if [ "$BASHPID" = "$$" ]; then
    [ -z "$relay_pid" ] || watched+=("$relay_pid")
    [ -z "${guard_pid:-}" ] || watched+=("$guard_pid")
  fi
  if [ "${#watched[@]}" -gt 0 ]; then
    wait -n -p finished "$runner_active" "${watched[@]}" || status=$?
    if [ -n "${guard_pid:-}" ] && { [ "${finished:-}" = "$guard_pid" ] || [ -s "$evidence/pane-endpoint-violation.txt" ]; }; then
      fail "ABORT while the runner's $command ran: $(cat "$evidence/pane-endpoint-violation.txt" 2>/dev/null)"
    fi
    if [ "${finished:-}" != "$runner_active" ]; then
      relay_pid=
      fail "the GitHub relay stopped (exit $status) while the runner's $command ran: $(tail -n1 "$evidence/relay.jsonl" 2>/dev/null)"
    fi
  else
    wait "$runner_active" || status=$?
    if [ -n "${guard_pid:-}" ] && [ -s "$evidence/pane-endpoint-violation.txt" ]; then
      fail "ABORT while the runner's $command ran: $(<"$evidence/pane-endpoint-violation.txt")"
    fi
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

role_evidence_capture() {
  local label=$1 dir number sha session file canonical project_sessions artifact version
  dir=$run_dir/snapshots/$label
  runner capture --label "$label" >/dev/null || return
  mkdir -m 0700 "$dir/role-turns"
  dispatch_get_v2 "issues/$issue/workflow" >"$dir/workflow.json" || return
  IFS=$'\t' read -r artifact version < <(jq -r '[.plan.artifact_id, .plan.version] | @tsv' "$dir/workflow.json")
  if [[ $artifact =~ ^[0-9a-f-]+$ && $version =~ ^[1-9][0-9]*$ ]]; then
    dispatch_get_v2 "artifacts/$artifact/versions/$version?include=blocks" >"$dir/selected-plan.json" || return
  fi
  claims_list >"$dir/claims.json" || return
  bun "$root/scripts/e2e/lib/role-evidence.ts" comments "$dispatch_base" "$work/dispatch-auth-header" "$issue" >"$dir/comments.json" || return
  jq -e '.files | index("prs.json") != null' "$dir/index.json" >/dev/null || return
  jq -er 'map(.number)[]' "$dir/prs.json" >"$dir/pull-numbers.txt" || return
  while IFS= read -r number; do
    timeout 45 gh api --paginate --slurp "repos/$repo/pulls/$number/commits?per_page=100" |
      jq -e 'add | arrays' >"$dir/pr-$number-commits.json" || return
    jq -er 'map(.sha)[]' "$dir/pr-$number-commits.json" >"$dir/pr-$number-commits.txt" || return
    while IFS= read -r sha; do
      [[ $sha =~ ^[0-9a-f]{40}$ ]] || return 1
      timeout 45 gh api --paginate --slurp "repos/$repo/commits/$sha?per_page=100" |
        jq -e '.[0] + {files: [.[].files[]]}' >"$dir/pr-$number-commit-$sha.json" || return
    done <"$dir/pr-$number-commits.txt"
  done <"$dir/pull-numbers.txt"
  project_sessions=$(realpath -e "$profile_agent/sessions") || return
  jq -r -s --arg issue "$issue" --arg scenario "$scenario" '
    .[0].claims as $claims |
    ((.[1].attempts[] |
        select(if $scenario == "v-own-work" then .task == "check"
          else .definition.role == "merger" or .definition.role == "retro" end) |
        .launches[].session),
      ($claims[] | select($scenario == "v-own-work" and .issue == $issue and .role == "tester") |
        .session)) |
    select(type == "string" and test("^[a-zA-Z0-9_-]+$")) | . as $session |
    [$session, first($claims[] | select(.issue == $issue and .session == $session) | .sessionFile)]
    | @tsv' "$dir/claims.json" "$dir/workflow.json" | sort -u >"$dir/sessions.tsv" || return
  while IFS=$'\t' read -r session file; do
    [ ! -e "$dir/role-turns/$session.jsonl" ] || continue
    if [ -z "$file" ]; then
      file=$(find "$project_sessions" -type f \( -name "$session.jsonl" -o -name "*_$session.jsonl" \) -print) || return
    fi
    canonical=$(realpath -e "$file") || return
    [[ $canonical = "$project_sessions/"* && -f $canonical ]] || return 1
    bun "$root/scripts/e2e/lib/role-evidence.ts" turns "$canonical" "$session" "$dir/role-turns" || return
  done <"$dir/sessions.tsv"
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
  claims_list | jq -e --arg issue "$issue" 'any(.claims[]; .issue == $issue and .role == "architect" and .state == "failed to start")' >/dev/null
}



plan_answered_or_architect_failed() { architect_plan_answer >/dev/null || architect_failed; }



agent_turns() {
  claims_list | jq -r '.claims[] | select((.sessionFile // "") != "") | [.issue, .role, .token, .sessionFile] | @tsv' |
    while IFS=$'\t' read -r i role token file; do
      printf '%s %s %s: %s assistant turns\n' "$i" "$role" "$token" \
        "$(jq -R -s '[split("\n")[] | fromjson? | objects | select(.message.role? == "assistant")] | length' "$file" 2>/dev/null || echo '?')"
    done
}

counter_db() { rig_psql legion -X -v ON_ERROR_STOP=1 -tAc "$1"; }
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
         and ([$reviews[] | select(.body | startswith($daemon + "\n\n<!-- legion: "))] | length) == 1'
}

proxy_comment_reviews() {
  local pull
  local -a pulls=()
  mapfile -t pulls < <(jq -r '.pulls[]? | select(type == "number" and . > 0 and floor == .)' "$1" 2>/dev/null)
  [ "${#pulls[@]}" = 2 ] || { echo "the run's capture names ${#pulls[@]} pull request(s), not the 2 merged ones"; return 1; }
  for pull in "${pulls[@]}"; do
    gh api --paginate "repos/$repo/pulls/$pull/reviews?per_page=100" --jq '.[]' |
      jq -es --arg app "$review_app_login" \
        'any(.[]; .user.login == $app and .state == "COMMENTED" and (.body // "" | test("\\S")))' >/dev/null ||
      { echo "GitHub shows no COMMENT review by $review_app_login on $repo#$pull"; return 1; }
  done
  echo "GitHub shows a COMMENT review by $review_app_login on $repo#${pulls[0]} and #${pulls[1]}"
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

This is a test project on a scratch Dispatch and the test repository $repo. The design gate is off.
Use only the supplied plan-md and verification-md, both version 1.

For the architect: read plan-md version 1, then call the legion tool's register_plan with your
issue, artifactId plan-md and version 1. Make no change to that plan, and write or register no other
plan. If Legion refuses the plan, say so in one line and stop: do nothing more on the issue. Once
the plan registers, carry on as your role says. The spec needs no approval, and there is nothing to
register for it: Dispatch reads the approval of the issue's documents itself.

For every role: do your step's work as your role says, on your issue's own branches of $repo. Add
no external link to the issue, and communicate with no one outside the issue.
Do not set the issue's status to done or ask anybody to close it. Report your own work through
Legion and let its workflow and Dispatch close the issue.

For this rehearsal's timing only, left's reviewer (task left-review) reviews normally but reports completion
once GitHub shows the open pull request titled "test: right <issue key>". The right implementer
does the normal independent work and opens that ready pull request, then stays in the
implementation step until GitHub's default branch serves the left file and Dispatch records
the start of follow's follow-check step. Read that start with dispatch steps --issue
<issue key>: the follow task must have a line of kind step and role follow-check that gives
a start time, not a dash. Only then does the right implementer report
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

For the architect on the review control: read plan-md version 1 and register it unchanged. If Legion
refuses the plan, report the reason and stop. The spec needs no approval, and there is nothing to
register for it: Dispatch reads the approval of the issue's documents itself.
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

instructions_for_tree_stop() {
  cat >"$work/instructions.md" <<'EOF'
# Single-node acceptance run: a tree a person rearranges and stops

This is a test project on a scratch Dispatch. Its issues hold no work: the driver moves one issue
from under one root to under another, moves a root to backlog, and reads what Legion does.

For every role on every issue: register no plan, write to no repository, branch or
pull request, create no issue, change no issue's status, labels or parent, and communicate with no
one outside the issue. Answer each notice, reminder and task with one line saying you are standing
by.
EOF
}




two_merges_spec() {
  printf '%s\n' "# Fixture work in two merges" "" \
    "Add two one-line files under \`runs/<this issue's key>/\` in \`$repo\`: \`left.txt\` and \`right.txt\`, each holding its own name and the issue's key." \
    "Review and merge each change in its own pull request into the default branch. Deliver left while right is still running." \
    "After left merges, independently verify its delivered contents without changing the repository or opening a pull request." >"$work/spec.md"
}

two_merges_plan() {
  if [ "$expect" = refused ]; then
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
EOF
    two_merges_follow_role
    return
  fi
  cat >"$work/plan.md" <<'EOF'
:::plan_task{#left role="implementer" merges="true"}
Add `runs/{{ISSUE}}/left.txt` holding the one line `left {{ISSUE}}`, push it and open a pull request titled `test: left {{ISSUE}}` against the default branch. Put `Dispatch: {{ISSUE}}` in its body.
:::

:::plan_task{#left-review role="reviewer" needs="dispatch://{{ISSUE}}/artifact/plan-md#b-left" attests="dispatch://{{ISSUE}}/artifact/plan-md#b-left"}
Review the work of left at its pull request's head.
:::

:::plan_task{#right role="implementer" merges="true"}
Add `runs/{{ISSUE}}/right.txt` holding the one line `right {{ISSUE}}`, push it and open a ready pull request titled `test: right {{ISSUE}}` against the default branch. Put `Dispatch: {{ISSUE}}` in its body.
:::

:::plan_task{#right-review role="reviewer" needs="dispatch://{{ISSUE}}/artifact/plan-md#b-right" attests="dispatch://{{ISSUE}}/artifact/plan-md#b-right"}
Review the work of right at its pull request's head.
:::

:::plan_task{#follow role="follow-check" needs="dispatch://{{ISSUE}}/artifact/plan-md#b-left" merges="false"}
Verify the delivered left file without creating a commit, pushing, or opening a pull request.
:::
EOF
  two_merges_follow_role
}

two_merges_follow_role() {
  cat >>"$work/plan.md" <<'EOF'

:::plan_role{#follow-check type="design" model=""}
Use GitHub read commands on the issue's repository. Find the merged `test: left {{ISSUE}}` pull request and its full merge commit on the default branch. At that commit, check that `runs/{{ISSUE}}/left.txt` contains only `left {{ISSUE}}`. Make no Git or GitHub writes. Call `handoff_complete` with the command and observation in `summary`, the actual `verdict` (`pass` or `fail`), and `report` as JSON text with `head` set to the commit you checked. If the brief gives you a prepared task copy instead, check that copy and omit `report`.
:::
EOF
}


two_merges_verification() {
  cat >"$work/verification.md" <<'EOF'
# Verification

:::check{#files-on-main run="Read the files delivered by each merge at its default-branch merge commit." when="after_merge"}
The architect runs and records `files-on-main` or adds a task with role `design` to do both.
At the left merge, verify that `runs/{{ISSUE}}/left.txt` contains only `left {{ISSUE}}`. Use the left merge's first parent as the negative control: it does not contain the left file. Record `files-on-main` at the left merge's full commit SHA. The right file is only required after the right merge.

At the right merge, verify that `runs/{{ISSUE}}/left.txt` contains only `left {{ISSUE}}` and `runs/{{ISSUE}}/right.txt` contains only `right {{ISSUE}}`. Record `files-on-main` at the right merge's full commit SHA. As the negative control, confirm that the two-file check at the preceding left merge rejects the missing right file.
:::
EOF
}

start_fixture_dispatch() {
  local -a dispatch_settings=()
  case "$scenario" in
    v-forward-judge | v-own-work) dispatch_settings+=(DISPATCH_CREATE_HELD_PLAN_FIELDS=on) ;;
  esac
  if [ -z "$ci_delivery" ]; then
    start_scratch_dispatch "$kit/envoy-dispatch" "${dispatch_settings[@]}"
    return
  fi
  local pem port pattern='single-node Dispatch GitHub adapter on 127\.0\.0\.1:'
  local -a adapter=("$bun_bin" "$root/scripts/e2e/lib/single-node-dispatch-github.ts" "$repo" "${implement_app_secret}_READ" "$work/dispatch-app-public.pem")
  if github_uses_airlock; then
    adapter=(agent-secrets "$app_proxy_read_profile" --target "$repo" --ttl "$(airlock_ttl)"
      --reason "single-node acceptance's scratch Dispatch reads $repo as the implement App through the airlock proxy" --
      "$bun_bin" "$root/scripts/e2e/lib/single-node-dispatch-github.ts" --airlock "$repo" "$app_proxy_read_profile" "$work/dispatch-app-public.pem")
  fi
  pem=$(openssl genpkey -quiet -algorithm RSA -pkeyopt rsa_keygen_bits:2048 | base64 -w0) ||
    fail "could not create the disposable scratch Dispatch App key"
  printf '%s' "$pem" | base64 -d | openssl pkey -pubout -out "$work/dispatch-app-public.pem" ||
    fail "could not read the disposable App's public key"
  XDG_STATE_HOME="$broker_state_home" start_process dispatch_github "${adapter[@]}"
  await_start dispatch_github "$dispatch_github_pid" 60 "the read-only GitHub adapter to report its port" \
    report_port "$evidence/logs/dispatch_github.log" "$pattern"
  port=$(report_port "$evidence/logs/dispatch_github.log" "$pattern") ||
    fail "the read-only GitHub adapter reported no port"
  DISPATCH_APP_CLIENT_ID=single-node-fixture DISPATCH_APP_PEM_B64="$pem" \
    DISPATCH_DEV_SIGNIN='' DISPATCH_DEV_SIGNIN_SHARED_KEY='' \
    DISPATCH_GITHUB_API_BASE="http://127.0.0.1:$port" \
    start_scratch_dispatch "$kit/envoy-dispatch" "${dispatch_settings[@]}"
}

relay_control_applied() {
  local ledger expected="$evidence/relay-expected.json"
  ledger=$(rig_psql -i dispatch -X -qAt -v ON_ERROR_STOP=1 \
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
  rig_docker logs "$listener_container" 2>&1 | jq -Rce \
    --arg owner "${repo%/*}" --arg repo "${repo#*/}" --arg number "$probe_pull" --arg sha "$probe_sha" '
      fromjson? | select(.msg == "checks settlement published" and
        (.owner | ascii_downcase) == ($owner | ascii_downcase) and
        (.repo | ascii_downcase) == ($repo | ascii_downcase) and .number == $number and .sha == $sha)
    ' >"$evidence/relay-settlement.jsonl"
}

run_relay_control() {
  local log="$evidence/relay.jsonl"
  (exec "$bun_bin" "$root/scripts/e2e/lib/github-relay.ts" --repo "$repo" --prefix legion/ \
    --listener "http://$listener_host:$port_listener" --secret-file "$work/webhook-secret" \
    --log "$log" --probe-pull "$probe_pull" --probe-sha "$probe_sha")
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

prepare_driver_bun() {
  bun_bin=$(pinned_bun "the run starts this checkout's fake secrets broker, packages/dispatch/e2e/fake-broker.ts, on it") || exit 1
  # pinned_bun prints an absolute path. Spelling its leading / out lets the source scan of
  # scripts/e2e/lib/start-settings.test.ts see that "$bun_bin" cannot name `source`.
  bun_bin=/${bun_bin#/}
  if [ ! -r "$root/packages/dispatch/node_modules/@legion/contracts/package.json" ]; then
    (cd "$root" && exec "$bun_bin" install --frozen-lockfile --ignore-scripts) >"$evidence/logs/driver-dependencies.log" 2>&1 ||
      fail "could not install the driver's Bun dependencies; see logs/driver-dependencies.log"
  fi
}



begin prerequisites
check_repository
if [ "${#relay_mode[@]}" -gt 0 ]; then
  prepare_driver_bun
  "$bun_bin" "$root/scripts/e2e/lib/github-relay.ts" --envoy-ci-preflight --repo "$repo" >"$evidence/envoy-ci-admission.json" ||
    fail "the Envoy GitHub feed is not ready for $repo (above)"
fi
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
proof_base=${SINGLE_NODE_FIXTURE_BASE:-}
if [ -n "$proof_base" ]; then
  [[ $scenario = v-forward-judge || $scenario = v-own-work ]] ||
    fail "SINGLE_NODE_FIXTURE_BASE applies only to the role proofs"
  [[ $proof_base =~ ^[A-Za-z0-9][A-Za-z0-9._/-]*$ ]] && git check-ref-format "refs/heads/$proof_base" ||
    fail "SINGLE_NODE_FIXTURE_BASE must be an existing GitHub branch name"
  base_ref=$(jq -rn --arg branch "$proof_base" '$branch | @uri')
  timeout 20 gh api "repos/$repo/git/ref/heads/$base_ref" |
    jq -e --arg ref "refs/heads/$proof_base" '.ref == $ref and .object.type == "commit"' >/dev/null ||
    fail "cannot verify the selected fixture base in $repo"
fi
read_github_route
if [ "$scenario" = v-forward-judge ]; then
  forward_judge_prerequisites
fi
if [[ $scenario = v-forward-judge || $scenario = v-own-work ]] && [ "$model_route" = key-file ]; then
  [ "$model_base_url" = https://model-gateway.internal.theorem.dev ] ||
    fail "these role trials require the authorized model gateway"
fi
if [[ $scenario = v-forward-judge || $scenario = v-own-work ]]; then
  [ -n "$kit" ] || fail "the role proof needs a prebuilt --kit with a generation-pinned provenance file"
  kit=$(realpath -e -- "$kit") && [ -d "$kit" ] || fail "--kit is not an existing directory"
  provenance=${LEGION_E2E_KIT_PROVENANCE:-}
  [ -f "$provenance" ] || fail "LEGION_E2E_KIT_PROVENANCE must name the kit's provenance file"
  commit=$(git -C "$source_root" rev-parse HEAD) || fail "cannot read --source's commit"
  [ -z "$(git -C "$source_root" status --porcelain)" ] || fail "the prebuilt kit needs a clean source checkout"
  timeout 30 gh api "repos/cybermonklabs/legion/commits/$commit" \
    --jq '{sha,verification:(.commit.verification | {verified,reason})}' >"$evidence/source-verification.json" ||
    fail "cannot read the subject's commit signature record"
  jq -e --arg commit "$commit" '.sha == $commit and .verification.verified and .verification.reason == "valid"' \
    "$evidence/source-verification.json" >/dev/null || fail "GitHub could not verify the subject's commit signature"
  kit_binaries=(legion envoy-dispatch envoy-listener dev-oidc-issuer loopbackhost)
  [ ! -d "$source_root/packages/daemon/cmd/legiond" ] || kit_binaries+=(legiond)
  cp -- "$provenance" "$evidence/kit-provenance.json"
  jq -e --arg commit "$commit" '.commit == $commit and (.archive.uri | test("^gs://[^#]+#[0-9]+$"))
    and (.archive.sha256 | test("^[0-9a-f]{64}$"))' "$evidence/kit-provenance.json" >/dev/null ||
    fail "kit provenance has no matching signed commit, storage generation, and archive digest"
  for binary in "${kit_binaries[@]}"; do
    [ -f "$kit/$binary" ] && [ ! -L "$kit/$binary" ] && [ -x "$kit/$binary" ] ||
      fail "the prebuilt kit has no regular executable $binary"
    digest=$(sha256sum "$kit/$binary" | cut -d' ' -f1)
    jq -e --arg name "$binary" --arg digest "$digest" '.binaries[$name] == $digest' \
      "$evidence/kit-provenance.json" >/dev/null || fail "prebuilt digest does not match $binary"
    if [ "$binary" = envoy-listener ]; then verified_listener_digest=$digest; fi
  done
  for package in pi-envoy pi-legion; do
    tarball=$kit/$package.tgz
    [ -f "$tarball" ] && [ ! -L "$tarball" ] || fail "the prebuilt kit has no regular $package.tgz"
    digest=$(sha256sum "$tarball" | cut -d' ' -f1)
    jq -e --arg name "$package.tgz" --arg digest "$digest" '.plugins[$name] == $digest' \
      "$evidence/kit-provenance.json" >/dev/null || fail "prebuilt digest does not match $package.tgz"
  done
  kit_verified=$(bash "$root/scripts/e2e/lib/built-from.sh" "$source_root" "${kit_binaries[@]/#/$kit/}") ||
    fail "the prebuilt kit contains a mixed or unstamped source revision"
  printf '%s\n' "$kit_verified" >"$evidence/build-info.txt"
  dispatch_identity_issuer_bin=$kit/dev-oidc-issuer
  prebuilt_loopbackhost=$kit/loopbackhost
fi
if [ -n "$ci_delivery" ]; then
  command -v openssl >/dev/null || fail "the CI delivery rig needs openssl for its disposable App key"
  command -v nats >/dev/null || fail "the CI delivery rig needs the NATS CLI to provision its streams"
fi


app_credential_unsets "$implement_app_secret" ${review_app_secret:+"$review_app_secret"}
choose_rig_backend
refuse_leftovers legion-sna
for tool in jq curl python3 tmux bun mise gh jj git agent-secrets; do command -v "$tool" >/dev/null || fail "$tool is required"; done
[ "$rig_backend" = docker ] || fail "Docker is unavailable after a $rig_docker_wait s server-version probe: this rig runs Postgres and Envoy Compose in Docker"
rig_docker compose version >/dev/null || fail "docker compose is required (above)"
if [ "$model_route" = key-file ]; then
  if [[ $scenario = v-forward-judge || $scenario = v-own-work ]]; then
    code=$(printf 'x-api-key: %s\n' "$(tr -d '[:space:]' <"$agent_key_file")" |
      model_get "$model_base_url/v1/models" - /dev/null)
    [ "$code" = 200 ] || fail "the authorized model gateway refused GET /v1/models with HTTP $code"
  else
    (umask 077 && tr -d '[:space:]' <"$agent_key_file" >"$secrets/agent-model-key")
    [ -s "$secrets/agent-model-key" ] || fail "LEGION_E2E_ANTHROPIC_KEY_FILE holds no key"
    model_key_preflight "$model_base_url" "$secrets/agent-model-key" "$secrets/agent-key-header" "LEGION_E2E_ANTHROPIC_KEY_FILE"
    rm -f "$secrets/agent-model-key"
  fi
fi
write_role_apps
if [ "${#relay_mode[@]}" -eq 0 ]; then prepare_driver_bun; fi
if [ "$scenario" != relay-control ]; then
  read_app_logins
  realbin=$(real_bin_path "$work/realbin" gh jj tmux bun)
  case $scenario in
    v-forward-judge | v-own-work)
      if ! review_git=$(first_native git); then
        git_exec_dir=$(git --exec-path) || fail "Git could not name its executable directory"
        [[ $git_exec_dir = /* && -x $git_exec_dir/git ]] ||
          fail "Git's executable directory does not contain an executable git: $git_exec_dir"
        review_git=$(native_program "$git_exec_dir/git") ||
          fail "could not find compiled Git for fixture review: $review_git"
        review_git_dir=$git_exec_dir
      fi
      note "the role fixture makes compiled Git available for review at $review_git"
      ;;
  esac
  require_proof_human
  if [ "$scenario" = v-own-work ] &&
    { [ "$proof_human" = "$implement_app_login" ] || [ "$proof_human" = "$review_app_login" ]; }; then
    fail "v-own-work needs a proof driver distinct from the worker GitHub actors"
  fi
  note_github_route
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
if [ -z "${kit_verified:-}" ]; then
  kit_binaries=(legion)
  [ ! -d "$source_root/packages/daemon/cmd/legiond" ] || kit_binaries+=(legiond)
  kit_binaries+=(envoy-dispatch)
  for binary in "${kit_binaries[@]}"; do
    [ -x "$kit/$binary" ] || fail "the kit $kit has no $binary"
  done
  built=$(bash "$root/scripts/e2e/lib/built-from.sh" "$source_root" "${kit_binaries[@]/#/$kit/}") ||
    fail "lib/built-from.sh says the kit was not built from $source_root"
  printf '%s\n' "$built" >"$evidence/build-info.txt"
fi
while IFS= read -r line; do note "$line"; done <"$evidence/build-info.txt"
mkdir -p "$state" "$work/xdg" "$work/tmux" "$evidence/counter"
chmod 0700 "$state" "$work/xdg" "$work/tmux"
make_omp_home "$omp_home"
model_proxy_args=()
if [[ $proof_preflight != prerequisites && $model_route = key-file && ( $scenario = v-forward-judge || $scenario = v-own-work ) ]]; then
  (umask 077 && : >"$evidence/model-attempts.jsonl")
  MODEL_PROXY_UPSTREAM="$model_base_url" MODEL_PROXY_ATTEMPTS_LOG="$evidence/model-attempts.jsonl" \
    start_process model_proxy env -u MODEL_PROXY_TOKEN_FILE -u MODEL_PROXY_LOG -u MODEL_PROXY_CONVERSATION \
    "$bun_bin" "$root/scripts/e2e/lib/session-model-proxy.ts"
  await_start model_proxy "$model_proxy_pid" 15 "the model request proxy to report its loopback port" \
    report_port "$evidence/logs/model_proxy.log" 'model request proxy listening on 127\.0\.0\.1:'
  model_proxy_url="http://127.0.0.1:$(report_port "$evidence/logs/model_proxy.log" 'model request proxy listening on 127\.0\.0\.1:')"
  code=$(printf 'x-api-key: %s\n' "$(tr -d '[:space:]' <"$agent_key_file")" |
    model_get "$model_proxy_url/v1/models" - /dev/null)
  [ "$code" = 200 ] || fail "the loopback proxy's GET /v1/models returned HTTP $code"
  note "the model request proxy forwards to $model_base_url and records inference attempts in model-attempts.jsonl"
  model_proxy_args=(--loopback-proxy "$model_proxy_url")
fi
case "$model_route" in
  gateway)
    key_command=$(bash "$root/scripts/e2e/lib/install-model-gateway.sh" --profile "$profile" --home "$omp_home" --dest "$evidence/model-gateway" --cache-dir "$secrets/model-gateway-cache") ||
      fail "the agents' model route through the Hawk model gateway could not be installed (above)"
    ;;
  key-file)
    key_command=$(bash "$root/scripts/e2e/lib/install-key-file-model-route.sh" --profile "$profile" --home "$omp_home" --dest "$evidence/model-gateway" \
      --key-dir "$work/model-gateway-key" --key-file "$agent_key_file" --base-url "${model_base_url:-$anthropic_base_url}" \
      "${model_proxy_args[@]}") ||
      fail "the agents' model route through the key file could not be installed (above)"
    ;;
esac
[ -z "$model_route" ] || note "the agents' model route ($model_route): keyed by $key_command"
export XDG_STATE_HOME="$work/xdg"
export TMUX_TMPDIR="$work/tmux"
pass
[ "$proof_preflight" != prerequisites ] || exit 0


begin rig
(umask 077 && for name in envoy-token dispatch-token operator-token postgres-password webhook-secret; do
  head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n' >"$work/$name"
done &&
  printf 'Authorization: Bearer %s\n' "$(cat "$work/envoy-token")" >"$work/envoy-auth-header" &&
  printf 'Authorization: Bearer %s\n' "$(cat "$work/dispatch-token")" >"$work/dispatch-auth-header" &&
  printf 'X-Dispatch-User: %s\n' smoke >"$work/dispatch-human-header")
ln -s "$kit/legion" "$work/legion"
start_docker_postgres
(umask 077 && printf '%s\n' "$(pg_dsn legion)" >"$work/store-dsn")
note "Postgres on ${pg_url##*@} (container $rig_postgres_id)"
dispatch_identity_start
dispatch_broker_start
claim_nats_host "$work" "${prebuilt_loopbackhost:-}" || fail "no loopback address could be claimed for NATS and the listener (above)"
listener_host=$nats_host
start_envoy
note "Envoy: compose project $compose_project, NATS on $nats_host:$port_nats, the listener on $listener_host:$port_listener"
start_fixture_dispatch
if [[ $scenario = v-forward-judge || $scenario = v-own-work ]]; then
  curl -fsS --max-time 20 "$dispatch_base/api/v2/block-schema" >"$evidence/fixture-block-schema.json"
  note "scratch Dispatch serves Proof schema $(jq -er .version "$evidence/fixture-block-schema.json") with DISPATCH_CREATE_HELD_PLAN_FIELDS=on"
fi
if [ "$scenario" != relay-control ]; then
  dispatch_human POST /api/v2/projects "$(jq -cn --arg key "$project" --arg name "Single-node acceptance $project" '{key:$key,name:$name}')" >/dev/null
  dispatch_human PATCH "/api/v2/projects/$project" "$(jq -cn --arg repo "$repo" '{default_repository:$repo}')" >/dev/null

  if [ -z "${kit_verified:-}" ] && [ ! -d "$source_root/node_modules" ]; then
    (cd "$source_root" && bun install --frozen-lockfile --ignore-scripts >/dev/null)
  fi
  pin=$(<"$source_root/.omp-pin")
  mise where "$pin" >/dev/null 2>&1 || mise install "$pin" >&2
  for package in pi-envoy pi-legion; do
    plugin_input=()
    if [ -n "${kit_verified:-}" ]; then plugin_input=(--tarball "$kit/$package.tgz"); fi
    (
      cd "$source_root" &&
        bash "$source_root/scripts/e2e/lib/install-plugin-profile.sh" --package "$package" --profile "$profile" --home "$omp_home" \
          --dest "$work/$package" --omp "$pin" "${plugin_input[@]}"
    ) >"$work/$package.manifest"
  done
  case $scenario in
    counter-control) instructions_for_control ;;
    tree-stop) instructions_for_tree_stop ;;
    v-forward-judge) forward_judge_instructions ;;
    v-own-work) own_work_instructions ;;
    *) instructions_for_work ;;
  esac
  start_daemon
  if [ "$proof_preflight" = boot ]; then
    note "daemon boot passed with no fixture issue admitted"
    pass
    exit 0
  fi
  bun "$root/scripts/e2e/daemon-writes.ts" install --dsn-file "$work/store-dsn" >/dev/null
  if [ "${#relay_mode[@]}" -gt 0 ]; then
    relay_mode+=(--failure-file "$evidence/pane-endpoint-violation.txt")
  fi
  start_process relay bun "$root/scripts/e2e/lib/github-relay.ts" --repo "$repo" --prefix "legion/$project-" \
    --listener "http://$listener_host:$port_listener" --secret-file "$work/webhook-secret" --log "$evidence/relay.jsonl" \
    "${relay_mode[@]}"
  if [ "${#relay_mode[@]}" -gt 0 ]; then
    await_start relay "$relay_pid" 30 "the GitHub event relay to subscribe before admission" \
      grep -Fq '"mode":"envoy"' "$evidence/relay.jsonl"
  fi
  note "project $project, profile $profile, Oh My Pi $pin, Dispatch/listener/daemon ports $port_dispatch/$port_listener/$port_daemon"
  pass

  if [ "$expect" = two-merges ]; then
    begin dispatch-app-installation
    foreign_repo="${repo%/*}/${ptoken}-outside-fixture"
    dispatch_get_v2 "repositories/$foreign_repo/app-installation" | jq -e '.installed == false' >/dev/null ||
      fail "scratch Dispatch did not report the fixture App absent from $foreign_repo"
    dispatch_get_v2 "repositories/$repo/app-installation" | jq -e '.installed == true' >/dev/null ||
      fail "scratch Dispatch did not report the fixture App installed on $repo"
    pass
  fi
fi


both_task_retros() {
  dispatch_steps "$issue" | jq -e '
    def served: (capture("^generated/[a-z]+/[0-9]+/.*#(?<id>[^#@]+)@[0-9]+$").id) // .;
    [.tasks[] | select(any(.steps[]; .kind == "retro" and .result == "passed")) | .task | served] |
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
  steps=$(dispatch_steps "$issue") || return 1
  left_pull=$(jq -er --arg issue "$issue" '
    def served: (capture("^generated/[a-z]+/[0-9]+/.*#(?<id>[^#@]+)@[0-9]+$").id) // .;
    select(.issue == $issue and any(.tasks[] | select(.task == "follow") | .steps[];
      .kind == "step" and .role == "follow-check" and ((.started_at // "") | length > 0)))
    | [.tasks[] | select((.task | served) == "left") | .steps[]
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
  retire_airlock_guard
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
  local started verdict answer judged control reviewed run_open='' plan_refused='' judge_status=0 control_status=0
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
      jq -e '(.branches | type == "array" and length > 0) and .pulls == []' \
        "$run_dir/snapshots/end/inventory.json" >/dev/null ||
        fail "the refused plan has a pull request or the run's GitHub inventory is incomplete"
      note "the rejected plan stayed unselected, and GitHub lists no pull requests for the run's branches"
      ;;
    two-merges)
      [ -z "$plan_refused" ] || fail "register_plan refused the plan of two merging tasks: $answer"
      [ -z "$run_open" ] || note "$issue did not reach done within 90 minutes"
      judge_args=(--repo "$repo" --capture "$run_dir/snapshots/end" --restart "$run_dir/daemon-restart.json"
        --sessions "$profile_agent/sessions")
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
      if [ "${github_route:-}" = proxy ]; then
        reviewed=$(proxy_comment_reviews "$run_dir/snapshots/end/inventory.json") || fail "on the proxy route $reviewed"
        note "$reviewed"
      fi
      [ -z "$run_open" ] || fail "$issue did not reach done during the bounded watch"
      until_true 60 "the listener to accept both recorded GitHub merge deliveries" both_merge_deliveries
      ;;
  esac
}

run_counter_control() {
  local admission_start idle_issue idle_dir review_issue review_dir has_reviews review_control seq legacy_kind
  local zero_start started ended pr verdict reviewer message direct posted records direct_id posted_id replay
  local review_verdict
  has_reviews=$(counter_db "select to_regclass('submitted_reviews') is not null")
  case $has_reviews in t | f) ;; *) fail "could not read whether this source has submitted_reviews" ;; esac
  review_control=f
  if [ "$has_reviews" = t ] && grep -q '"submit_review"' "$source_root/packages/pi-legion/src/tools.ts" 2>/dev/null; then
    review_control=t
  elif [ "$has_reviews" = t ]; then
    note "this source's legion tool has no submit_review, so the run has no review control and ends UNKNOWN after its other controls"
  fi
  printf '%s\n' "# Idle counter control" "" "Do not register a plan or write to GitHub." >"$work/spec.md"
  new_run counter-idle "$work/spec.md"
  idle_issue=$issue idle_dir=$run_dir


  if [ "$review_control" = t ]; then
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
  dispatch_human PATCH "/api/v2/issues/$issue" "$(jq -cn --argjson seq "$seq" '{status:"backlog",expected_sequence:$seq}')" >/dev/null
  until_true 300 "the daemon to queue the park of the idle issue" counter_park_queued "$zero_start"
  verdict=$(count_writes observed-zero --repo "$repo" --issue "$issue" --since "$zero_start")
  [ "$verdict" = "daemon writes: ZERO 0" ] || fail "a window with the daemon parking $issue reads '$verdict', not ZERO 0"
  jq -e '.observedOps > 0' "$evidence/counter/observed-zero/verdict.json" >/dev/null ||
    fail "the zero count did not observe the daemon parking $issue"
  pass
  runner capture --label end >/dev/null || note "the capture is incomplete; see $run_dir/snapshots/end/index.json"
  if [ "$review_control" != t ]; then
    [ "$has_reviews" = t ] || return 0
    begin control-positive
    fail "UNKNOWN: this source's legion tool has no submit_review, and the run has no other daemon GitHub write to start, so it showed the counter's UNKNOWN and ZERO but never a COUNT of a daemon write"
  fi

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
  posted_id=$(jq -er --arg pr "pull-$pr" --arg body "$posted" '.[$pr].reviews[] | select(.body | startswith($body + "\n\n<!-- legion: ")) | .id' "$records")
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

tree_stop_spec() {
  printf '%s\n' "# Tree-stop $1" "" "$2" "" \
    "It holds no work: register no plan, write to no repository and change no issue; answer each notice with one line saying you are standing by." \
    >"$work/tree-stop-$1.md"
}

tree_stop_join() {
  local out='' item
  for item; do out+=${out:+; }$item; done
  printf '%s' "$out"
}

tree_stop_events() {
  bun "$root/scripts/e2e/lib/tree-stop-events.ts" "$1" --nats "nats://$nats_host:$port_nats" "${@:2}"
}

tree_stop_reparent_event() {
  tree_stop_events events --project "$project" --issue "$1" |
    jq -sce --arg parent "$2" \
      '[.[] | select(.type == "issue.updated" and .parent == $parent and (.changed | any(. == "parent")))] | first // empty'
}

tree_stop_taken() {
  tree_stop_events consumers --project "$project" | jq -e --argjson seq "$1" 'any(.[]; .ack_floor >= $seq)' >/dev/null
}

tree_stop_within() {
  local limit=$1 what=$2 began=$SECONDS
  shift 2
  note "waiting up to ${limit}s for $what"
  while ((SECONDS - began < limit)); do
    if "$@" >/dev/null 2>&1; then return 0; fi
    sleep 2
  done
  "$@" >/dev/null 2>&1
}

tree_stop_patch() {
  local key=$1 change=$2 seq attempt answer
  for attempt in 1 2 3 4 5; do
    seq=$(dispatch_get "issues/$key" | jq -er '.last_seq | numbers') || return 1
    if answer=$(dispatch_human PATCH "/api/v2/issues/$key" "$(jq -cn --argjson seq "$seq" --argjson change "$change" '$change + {expected_sequence: $seq}')" 2>&1); then
      printf '%s\n' "$answer" >>"$tree_stop_dir/patches.jsonl"
      return 0
    fi
    note "Dispatch refused the person's write of $change to $key at sequence $seq (attempt $attempt of 5): ${answer:0:300}"
    sleep 2
  done
  return 1
}

tree_stop_pane_alive() {
  local out dead pid
  [ -n "$1" ] || return 1
  out=$(TMUX_TMPDIR="$work/tmux" tmux -L "legion-$ptoken" display-message -p -t "$1" '#{pane_dead} #{pane_pid}' 2>/dev/null) || return 1
  read -r dead pid <<<"$out"
  if [ "$dead" != 0 ] || ! [[ $pid =~ ^[1-9][0-9]*$ ]]; then return 1; fi
  ps -o stat= -g "$pid" 2>/dev/null | awk '$1 !~ /^Z/ { alive = 1 } END { exit !alive }'
}

# The operator CLI states its contract, so `legion claims list` answers each claim in the claim
# words: `running` is a claim that is ready, working or idle.
tree_stop_live() {
  local token role session pane
  while IFS=$'\t' read -r token role session pane; do
    if [ -n "$token" ] && tree_stop_pane_alive "$pane"; then
      printf '%s\t%s\t%s\t%s\t%s\n' "$3" "$token" "$role" "$session" "$pane"
    fi
  done < <(jq -r --arg issue "$2" '.claims[]
    | select(.issue == $issue and (.session // "") != "" and .state == "running" and ((.processGone // false) | not))
    | [.token, .role, .session, (.locator.tmux.pane // "")] | @tsv' <<<"$1")
}

tree_stop_has_live() {
  local claims
  claims=$(claims_list) || return 1
  [ -n "$(tree_stop_live "$claims" "$1" "$1")" ]
}

tree_stop_still_live() {
  local token session pane
  IFS=$'\t' read -r _ token _ session pane <<<"$2"
  jq -e --arg token "$token" --arg session "$session" \
    'any(.claims[]; .token == $token and .session == $session and .state == "running" and ((.processGone // false) | not))' \
    <<<"$1" >/dev/null && tree_stop_pane_alive "$pane"
}

tree_stop_ended() {
  local token pane
  IFS=$'\t' read -r _ token _ _ pane <<<"$2"
  if jq -e --arg token "$token" \
    'any(.claims[]; .token == $token and .state == "running" and ((.processGone // false) | not))' \
    <<<"$1" >/dev/null; then
    return 1
  fi
  ! tree_stop_pane_alive "$pane"
}

tree_stop_reading() {
  local who token role session pane claim process=gone
  IFS=$'\t' read -r who token role session pane <<<"$2"
  claim=$(jq -r --arg token "$token" \
    'first(.claims[] | select(.token == $token) | "\(.state) with session \(.session)\(if .processGone then ", process gone" else "" end)") // "absent"' \
    <<<"$1")
  if tree_stop_pane_alive "$pane"; then process=live; fi
  printf '%s %s session %s (claim %s: %s, pane %s: %s)' "$who" "$role" "$session" "$token" "$claim" "${pane:-none}" "$process"
}

tree_stop_read_watch() {
  local line
  tree_stop_stopped=() tree_stop_left=()
  for line in "${tree_stop_c_live[@]}"; do
    tree_stop_still_live "$1" "$line" || tree_stop_stopped+=("$(tree_stop_reading "$1" "$line")")
  done
  for line in "${tree_stop_watched[@]}"; do
    tree_stop_ended "$1" "$line" || tree_stop_left+=("$(tree_stop_reading "$1" "$line")")
  done
  printf '%s: %s of %s watched session(s) ended%s; %s of %s session(s) of C live%s\n' "$(now)" \
    "$((${#tree_stop_watched[@]} - ${#tree_stop_left[@]}))" "${#tree_stop_watched[@]}" \
    "${tree_stop_left[*]:+, not yet: $(tree_stop_join "${tree_stop_left[@]}")}" \
    "$((${#tree_stop_c_live[@]} - ${#tree_stop_stopped[@]}))" "${#tree_stop_c_live[@]}" \
    "${tree_stop_stopped[*]:+, not: $(tree_stop_join "${tree_stop_stopped[@]}")}" >>"$tree_stop_dir/after-stop.log"
}

tree_stop_watch_stop() {
  local deadline=$((SECONDS + 300)) hold='' claims c_stopped='' reads=0 ended control=''
  while :; do
    if claims=$(claims_list); then
      reads=$((reads + 1))
      tree_stop_read_watch "$claims"
      if [ -z "$c_stopped" ] && ((${#tree_stop_stopped[@]} > 0)); then
        c_stopped=$(tree_stop_join "${tree_stop_stopped[@]}")
        note "C stopped after P's stop: $c_stopped"
      fi
      if [ -z "$hold" ] && ((${#tree_stop_left[@]} == 0)); then
        hold=$((SECONDS + 60))
        note "the ${#tree_stop_watched[@]} watched session(s) ended by $(now); C stays under watch for 60s more"
      fi
    fi
    if [ -n "$hold" ]; then
      ((SECONDS < hold)) || break
    elif ((SECONDS >= deadline)); then
      break
    fi
    sleep 3
  done
  if claims=$(claims_list); then
    reads=$((reads + 1))
    printf '%s\n' "$claims" >"$tree_stop_dir/claims-after-stop.json"
    tree_stop_read_watch "$claims"
  else
    note "the daemon's claims could not be read at the end of the watch; the last read stands"
  fi
  if ((reads == 0)); then
    tree_stop_unknowns+=("the daemon's claims could not be read once after P's stop")
    return 0
  fi
  [ -n "$c_stopped" ] || ((${#tree_stop_stopped[@]} == 0)) || c_stopped=$(tree_stop_join "${tree_stop_stopped[@]}")
  [ -z "$c_stopped" ] || tree_stop_failures+=("C stopped after P's stop: $c_stopped")
  ended=$((${#tree_stop_watched[@]} - ${#tree_stop_left[@]}))
  [ -z "$tree_stop_control" ] || control=" (--control $tree_stop_control counts C's sessions among them)"
  if ((${#tree_stop_left[@]} == 0)); then
    ((${#tree_stop_watched[@]} == 0)) || note "each of the ${#tree_stop_watched[@]} watched session(s) ended"
  elif ((ended == 0)); then
    tree_stop_unknowns+=("no session of P ended within 300s of its backlog move$control: $(tree_stop_join "${tree_stop_left[@]}")")
  else
    tree_stop_failures+=("$ended of the ${#tree_stop_watched[@]} session(s) P's stop must end ended, and these stayed live past 300s$control: $(tree_stop_join "${tree_stop_left[@]}")")
  fi
}

tree_stop_applied() {
  printf '%s\n' "select count(*) filter (where event_id = :'id'), count(*) from processed_events where source = 'dispatch'" |
    rig_psql -i legion -X -v ON_ERROR_STOP=1 -tA -v id="$1" -f - 2>&1
}

tree_stop_applied_late() {
  local answer
  answer=$(tree_stop_applied "$1") || return 1
  [[ $answer =~ ^[1-9][0-9]*\|[0-9]+$ ]]
}

tree_stop_verdict() {
  local line
  [ ! -s "$evidence/pane-endpoint-violation.txt" ] ||
    tree_stop_unknowns+=("the airlock guard ended the daemon and its panes: $(<"$evidence/pane-endpoint-violation.txt")")
  if ((${#tree_stop_failures[@]} > 0)); then
    line="tree-stop: FAIL $(tree_stop_join "${tree_stop_failures[@]}")"
    ((${#tree_stop_unknowns[@]} == 0)) || line+=" (also not observed: $(tree_stop_join "${tree_stop_unknowns[@]}"))"
  elif ((${#tree_stop_unknowns[@]} > 0)); then
    line="tree-stop: UNKNOWN $(tree_stop_join "${tree_stop_unknowns[@]}")"
  else
    printf 'every observation held\n' >"$tree_stop_dir/verdict.txt"
    note "every observation held; the run prints tree-stop: PASS once its teardown holds"
    return 0
  fi
  printf '%s\n' "$line" | tee "$tree_stop_dir/verdict.txt"
  tree_stop_owed=
  exit 1
}

run_tree_stop() {
  local p q c p_dir q_dir c_dir dir reparent reparent_seq reparent_event withheld move move_seq late late_seq applied claims p_status c_parent stop_at
  tree_stop_dir=$evidence/tree-stop
  mkdir -p "$tree_stop_dir"
  [ -z "$tree_stop_control" ] ||
    note "control $tree_stop_control: C's sessions count among the sessions P's stop must end, so this run must print FAIL"

  begin tree-stop-issues
  tree_stop_spec p "P: the root C first runs under."
  new_run tree-stop-p "$work/tree-stop-p.md"
  p=$issue p_dir=$run_dir
  tree_stop_spec q "Q: the root a person moves C under."
  new_run tree-stop-q "$work/tree-stop-q.md"
  q=$issue q_dir=$run_dir
  tree_stop_spec c "C: the child a person moves from under P to under Q."
  new_run tree-stop-c "$work/tree-stop-c.md"
  c=$issue c_dir=$run_dir
  printf 'P %s\nQ %s\nC %s\n' "$p" "$q" "$c" >"$tree_stop_dir/issues.txt"
  note "stopping the daemon $daemon_pid, so its Dispatch consumer takes no event of C's move under P"
  retire_airlock_guard
  stop_pid "$daemon_pid"
  daemon_pid=
  tree_stop_patch "$c" "$(jq -cn --arg parent "$p" '{parent: $parent}')" || fail "Dispatch refused the person's move of $c under $p (above)"
  [ "$(dispatch_get "issues/$c" | jq -r .parent)" = "$p" ] || fail "Dispatch does not show $c under $p after the person's move"
  until_true 120 "Dispatch's issue.updated naming $p as $c's new parent on the stream" tree_stop_reparent_event "$c" "$p"
  reparent=$(tree_stop_reparent_event "$c" "$p")
  printf '%s\n' "$reparent" >"$tree_stop_dir/reparent-event.json"
  reparent_seq=$(jq -er .stream_seq <<<"$reparent")
  withheld=$(tree_stop_events withhold --seq "$reparent_seq") ||
    fail "Dispatch's event of C's move under P (stream sequence $reparent_seq) could not be held out of the stream (above)"
  printf '%s\n' "$withheld" >"$tree_stop_dir/withheld-event.json"
  jq -e '.withheld and (.event_id | length > 0)' <<<"$withheld" >/dev/null ||
    fail "the stream still holds Dispatch's event of C's move under P, so the daemon would take it before C moves to Q: $withheld"
  reparent_event=$(jq -er .event_id <<<"$withheld")
  launch_daemon
  await_daemon_health
  note "P $p, Q $q, C $c; a person put C under P while the daemon was stopped, and Dispatch's event of it ($reparent_event, stream sequence $reparent_seq) is held out of the stream for a late delivery"
  note "the daemon $daemon_pid serves again on port $port_daemon"
  pass

  begin tree-stop-start
  runner_in "$p_dir" start >/dev/null
  until_true 600 "a live session of P ($p)" tree_stop_has_live "$p"
  tree_stop_patch "$c" '{"status":"todo","labels_add":["legion"]}' || fail "Dispatch refused the person's start of $c under $p (above)"
  until_true 600 "a live session of C ($c) under P" tree_stop_has_live "$c"
  runner_in "$q_dir" start >/dev/null
  until_true 600 "a live session of Q ($q)" tree_stop_has_live "$q"
  claims=$(claims_list) || fail "the daemon's claims could not be read"
  tree_stop_live "$claims" "$c" "C $c" >"$tree_stop_dir/c-sessions-before-move.tsv"
  pass

  begin tree-stop-move
  tree_stop_patch "$c" "$(jq -cn --arg parent "$q" '{parent: $parent}')" || fail "Dispatch refused the person's move of $c from $p to $q (above)"
  [ "$(dispatch_get "issues/$c" | jq -r .parent)" = "$q" ] || fail "Dispatch does not show $c under $q after the person's move"
  until_true 120 "Dispatch's issue.updated naming $q as $c's new parent on the stream" tree_stop_reparent_event "$c" "$q"
  move=$(tree_stop_reparent_event "$c" "$q")
  printf '%s\n' "$move" >"$tree_stop_dir/move-event.json"
  move_seq=$(jq -er .stream_seq <<<"$move")
  until_true 300 "the daemon's Dispatch consumer to acknowledge C's move under Q (stream sequence $move_seq)" tree_stop_taken "$move_seq"
  note "a person moved C from P to Q, and the daemon acknowledged Dispatch's event of it, stream sequence $move_seq"
  pass

  begin tree-stop-restart
  note "stopping the daemon $daemon_pid"
  retire_airlock_guard
  stop_pid "$daemon_pid"
  daemon_pid=
  launch_daemon
  await_daemon_health
  note "the daemon $daemon_pid serves again on port $port_daemon"
  until_true 300 "a live session of C on the restarted daemon" tree_stop_has_live "$c"
  pass

  begin tree-stop-late-event
  if ! applied=$(tree_stop_applied "$reparent_event"); then
    tree_stop_unknowns+=("psql could not read whether the daemon applied $reparent_event before its late delivery: ${applied:0:300}")
  elif [[ ! $applied =~ ^[0-9]+\|[0-9]+$ ]]; then
    tree_stop_unknowns+=("the read of the daemon's applied Dispatch facts answered ${applied:0:300}, which is no pair of counts")
  elif [ "${applied##*|}" = 0 ]; then
    tree_stop_unknowns+=("the daemon's store holds no applied Dispatch fact at all, so its silence on $reparent_event proves nothing")
  elif [ "${applied%%|*}" != 0 ]; then
    tree_stop_unknowns+=("the daemon applied $reparent_event before its late delivery (${applied%%|*} of ${applied##*|} Dispatch facts), so intake takes that delivery as a duplicate and the workflow never sees it")
  else
    note "before the late delivery the daemon's store holds none of $reparent_event among its ${applied##*|} applied Dispatch facts"
  fi
  late=$(tree_stop_events deliver --held "$tree_stop_dir/withheld-event.json") ||
    fail "the held event of C's move under P could not be delivered (above)"
  printf '%s\n' "$late" >"$tree_stop_dir/late-event.json"
  late_seq=$(jq -er .seq <<<"$late")
  if ! jq -e '.duplicate == false and .same_subject and .same_data' <<<"$late" >/dev/null; then
    tree_stop_unknowns+=("the stream did not store the held event of C's move under P with its own subject and bytes: $late")
  elif ! tree_stop_within 300 "the daemon's Dispatch consumer to acknowledge the late event (stream sequence $late_seq)" tree_stop_taken "$late_seq"; then
    tree_stop_unknowns+=("the daemon's Dispatch consumer did not acknowledge the late event of C's move under P (stream sequence $late_seq) within 300s")
  elif tree_stop_within 60 "the daemon to apply $reparent_event" tree_stop_applied_late "$reparent_event"; then
    note "the daemon took stream sequence $late_seq, the first delivery of $reparent_event, Dispatch's event of C's move under P, and applied it after C's move to Q"
  else
    tree_stop_unknowns+=("the daemon acknowledged the late event (stream sequence $late_seq) but applied no fact of $reparent_event, so the workflow did not see the stale parent")
  fi
  tree_stop_events consumers --project "$project" >"$tree_stop_dir/consumers-after-late-event.json" 2>&1 || true
  pass

  begin tree-stop-stop
  tree_stop_within 600 "a live session of P ($p), C no longer under it" tree_stop_has_live "$p" ||
    note "P has no live session after 600s"
  claims=$(claims_list) || fail "the daemon's claims could not be read before P's stop"
  printf '%s\n' "$claims" >"$tree_stop_dir/claims-before-stop.json"
  mapfile -t tree_stop_p_live < <(tree_stop_live "$claims" "$p" "P $p")
  mapfile -t tree_stop_c_live < <(tree_stop_live "$claims" "$c" "C $c")
  printf '%s\n' "${tree_stop_p_live[@]}" "${tree_stop_c_live[@]}" >"$tree_stop_dir/sessions-before-stop.tsv"
  ((${#tree_stop_p_live[@]} > 0)) || tree_stop_unknowns+=("no session of P was live before its stop, so there was none for the stop to end")
  ((${#tree_stop_c_live[@]} > 0)) || tree_stop_unknowns+=("C had no live session before P's stop, so whether the stop left C running was not observed")
  tree_stop_watched=("${tree_stop_p_live[@]}")
  [ -z "$tree_stop_control" ] || tree_stop_watched+=("${tree_stop_c_live[@]}")
  stop_at=$(now)
  tree_stop_patch "$p" '{"status":"backlog"}' || note "Dispatch refused each of the person's five backlog moves of $p (above)"
  p_status=$(dispatch_get "issues/$p" | jq -r .status) || p_status=unreadable
  printf '%s %s\n' "$stop_at" "$p_status" >"$tree_stop_dir/p-stop.txt"
  if [ "$p_status" = backlog ]; then
    note "a person moved P ($p) to backlog at $stop_at; watching ${#tree_stop_watched[@]} session(s) the stop must end and ${#tree_stop_c_live[@]} of C's it must not"
    tree_stop_watch_stop
  else
    tree_stop_unknowns+=("P never reached backlog: Dispatch shows $p $p_status after the person's move")
  fi
  if ! c_parent=$(dispatch_get "issues/$c" | jq -r '.parent // "no parent"'); then
    tree_stop_unknowns+=("Dispatch's issue $c could not be read after P's stop")
  elif [ "$c_parent" != "$q" ]; then
    tree_stop_failures+=("Dispatch shows C ($c) under $c_parent, not Q ($q)")
  fi
  pass

  begin tree-stop-capture
  for dir in "$p_dir" "$q_dir" "$c_dir"; do
    runner_in "$dir" capture --label end >/dev/null || note "the capture is incomplete; see $dir/snapshots/end/index.json"
  done
  agent_turns >"$tree_stop_dir/agent-turns.txt" || note "the agents' turns could not all be read"
  pass

  begin tree-stop-verdict
  tree_stop_verdict
  pass
}

case $scenario in
  relay-control) pass; begin relay-control; run_relay_control; pass ;;
  two-merges) begin two-merges; run_two_merges; pass ;;
  counter-control) run_counter_control ;;
  tree-stop) run_tree_stop ;;
  v-forward-judge) begin v-forward-judge; run_forward_judge ;;
  v-own-work) begin v-own-work; run_own_work ;;
esac
abort_if_guard_ended

begin teardown
teardown || fail "what the run made was not all removed (above)"
pass
ok=1
if [ "$scenario" = tree-stop ]; then
  tree_stop_owed=
  echo "tree-stop: PASS (evidence: $evidence)"
fi
case "$scenario" in
  v-forward-judge | v-own-work) jq -c . "$evidence/summary.json" ;;
  *) echo "single-node acceptance $scenario: PASS (evidence: $evidence)" ;;
esac
