#!/usr/bin/env bash
# The single-node acceptance rig: one isolated Legion deployment on this box drives one real issue
# end to end with real Oh My Pi agents against the real GitHub test repository, on the branches of
# a project key no other run holds. Its Envoy listener and NATS are
# packages/envoy/deploy/compose/single-node.compose.yml's, under a compose project of the run's own,
# with the listener image built from --source; its Postgres, Dispatch, daemon on the tmux runtime
# and state directory are its own too. The daemon, Dispatch, listener and plugins are --source's
# build; the rig, the shared runner (staging-run.ts), the GitHub relay (lib/github-relay.ts), the
# write counter (daemon-writes.ts) and the judge (several-merges-judge.ts) are this checkout's.
# docs/single-node-acceptance.md says what each scenario holds, what it needs and what it leaves.
set -Eeuo pipefail
# shellcheck source-path=SCRIPTDIR source=lib/subreaper.sh
. "$(dirname "$0")/lib/subreaper.sh"

usage() {
  printf '%s\n' 'usage: single-node-acceptance.sh --scenario two-merges|counter-control|order-judge|fixture --source CHECKOUT [--kit DIR] [--expect EXPECTATION] [--driver EXECUTABLE]' \
    '  two-merges:      --expect refused (register_plan refuses the plan) or two-merges' \
    '  counter-control: the counter'\''s own controls; takes no --expect' \
    '  order-judge:     four ordered role fixtures; takes no --expect' \
    '  fixture:         run an explicit test driver in the isolated deployment; requires --driver'
}
scenario='' source_root='' kit='' expect='' fixture_driver=''
while [ "$#" -gt 0 ]; do
  case "$1" in
    --help) usage; exit 0 ;;
    --scenario | --source | --kit | --expect | --driver)
      [ "$#" -ge 2 ] || { usage >&2; exit 2; }
      case "$1" in
        --scenario) scenario=$2 ;;
        --source) source_root=$2 ;;
        --kit) kit=$2 ;;
        --expect) expect=$2 ;;
        --driver) fixture_driver=$2 ;;
      esac
      shift 2 ;;
    *) usage >&2; exit 2 ;;
  esac
done
case "$scenario:$expect" in
  two-merges:refused | two-merges:two-merges | counter-control: | order-judge: | fixture:) ;;
  *) usage >&2; exit 2 ;;
esac
if [ "$scenario" = fixture ]; then
  [[ $fixture_driver = /* && -f $fixture_driver && -x $fixture_driver ]] ||
    { echo '--driver must be an absolute executable file' >&2; exit 2; }
elif [ -n "$fixture_driver" ]; then
  echo '--driver requires --scenario fixture' >&2
  exit 2
fi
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
# The run's own names: a random word, and the driver's pid last, which lib/leftovers.sh reads a
# container's owner from. The project key is drawn in prerequisites, once GitHub can be asked
# whether the test repository already holds anything under it.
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
daemon_keeper_pid=
relay_pid=
runner_active=
runner_active_dir=
port_daemon=
port_listener=
port_dispatch=
port_pg=
port_nats=
# The run's own loopback address, which claim_nats_host claims in the rig step: NATS and the
# listener bind there, so a port this run freed before compose bound it is no other stack's to take.
nats_host=
listener_host=
dispatch_base=
# The proof human writes to Dispatch through the trusted user header, as no session.
dispatch_actor=
rig_path=$PATH
issue=
run_dir=
run_dirs=()
fixture_pid=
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
unset DISPATCH_TOKEN
# The operator's own session is in this shell's environment, and the daemon would pass it to every
# pane: an agent would then take the operator's session file, settings, Envoy identity or GitHub
# credential for its own (session_environment_names), and a NATS_AUTH=broker has each agent's plugin
# trade a machine identity the rig's broker does not prove, and exit; the rig's NATS takes no
# credential. The driver keeps them, since its gh is the proof human; the daemon starts without
# them.
session_unsets=()
while IFS= read -r name; do session_unsets+=(-u "$name"); done < <(session_environment_names)
for name in $(compgen -e); do
  case $name in NATS_*) session_unsets+=(-u "$name") ;; esac
done

# ---- teardown ------------------------------------------------------------------------------------
# stop_agents stops what can write to the test repository: the relay, the daemon and every pane,
# each pane's process group first (tmux makes it the pane's own). A pane list that fails while the
# run's tmux server still answers, or a pane group that survives KILL, fails it. A command an agent
# runs in a session of its own (docs/lib/own-group.md) outlives its pane's group until the sweep,
# so the teardown reads GitHub back again after the sweep (github_read_back).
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
  # Only a process id above 1: `kill -- -1` would signal every process of the user.
  mapfile -t panes < <(grep -E '^[0-9]+$' <<<"$listed" | awk '$1 > 1' || true)
  for pane in "${panes[@]}"; do kill -TERM -- "-$pane" 2>/dev/null || true; done
  for _ in $(seq 20); do
    for pane in "${panes[@]}"; do kill -0 -- "-$pane" 2>/dev/null && break; pane=; done
    [ -n "${pane:-}" ] || break
    sleep 0.5
  done
  for pane in "${panes[@]}"; do kill -KILL -- "-$pane" 2>/dev/null || true; done
  TMUX_TMPDIR="$work/tmux" tmux -L "legion-$ptoken" kill-server >/dev/null 2>&1 || true
  # A group still exiting, or a member not yet reaped (a zombie), is no survivor: each group is
  # given five seconds to hold no member that is not a zombie.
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

# remove_run_github runs each issue's cleanup in the shared runner (staging-run.ts cleanup), which
# closes the pull requests and deletes the branches the issue's manifest owns and refuses any other,
# and then reads GitHub back (github_read_back). A cleanup that fails fails it.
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

# stop_runner ends the runner the driver was waiting on when the run stopped, and takes the lock it
# held. A runner ended by a signal runs no finally, so its run directory's .lock stays, and the
# teardown's cleanup would be refused it. The driver starts one runner at a time, so once the runner
# it started is gone, that lock is the driver's to take. A runner that survives KILL fails it.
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

# github_read_back reads back on GitHub that each of the run's issues holds no branch and that each
# pull request of the issue is closed, naming each it finds. It reads the issue and its pull
# requests from the issue's cleanup record, or, where the cleanup left none, from its manifest, so a
# failed cleanup's leftovers are named. A run directory with neither, a list or a read that fails
# fails it.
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

# remove_container REF removes a container by REF and reads back that docker holds it no more. A
# loaded docker daemon can answer a removal with an error, so the removal is tried six times, ten
# seconds apart. A read docker cannot answer is no removal.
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

# remove_postgres removes the run's Postgres container by the id docker answered. One whose create
# docker answered no id for, cut off or failed, goes by its fresh name too, but its absence proves
# nothing, since docker may still be making it, so the teardown fails with that outcome unknown.
# Each return names its status: a bare return in the exit trap's teardown would return the status
# of the command the run failed at.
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

# remove_envoy takes the run's compose project down with its volume and reads back that docker
# holds no container and no volume of the project. A compose up that never answered fails it with
# its outcome unknown, since docker may still be making the project's containers.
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

# teardown removes everything the run made, once, the agents first so nothing writes to GitHub
# while its objects go: the agents, the run's GitHub objects (Dispatch still serves the runner),
# the run's other services, every process carrying the run's mark, and the containers. It returns
# non-zero when any part was not removed.
teardown() {
  local failed=0 attempt swept
  [ -z "$teardown_done" ] || return "$teardown_status"
  teardown_done=1
  if [ -n "${fixture_pid:-}" ] && ! stop_tree "$fixture_pid"; then
    failed=1
    echo "teardown: the fixture driver did not stop; its run locks were left in place" >&2
  elif [ "${scenario:-}" = fixture ]; then
    register_fixture_runs || failed=1
  fi
  rm -f "$work/agent-model-key" "$work/agent-key-header" "$work/store-dsn"
  rm -rf "$work/model-gateway-key"
  stop_agents || { failed=1; echo "teardown: the run's agents were not all stopped (above)" >&2; }
  stop_runner || { failed=1; echo "teardown: the runner the driver waited on was not stopped (above)" >&2; }
  remove_run_github || { failed=1; echo "teardown: the run's GitHub objects were not all removed (above)" >&2; }
  stop_pid "$dispatch_pid"
  stop_pid "$dispatch_identity_issuer_pid"
  stop_pid "$dispatch_broker_pid"
  stop_pid "$daemon_keeper_pid"
  # The shell is a child subreaper (lib/subreaper.sh), so the walk passes another session's process
  # whose environment it cannot read by its line of parents (run_descendant). A line that changes
  # under the walk, such as a short test binary whose parent exits during the read, reads as one
  # that may carry the mark, which a busy shared box meets often; such a process ends within
  # seconds, while one of the run that cannot be read stays and fails each sweep.
  for attempt in 1 2 3; do
    swept=0
    stop_marked_processes "$work" && break
    swept=$?
    echo "the run's sweep of its own processes failed (stop_marked_processes exited $swept, attempt $attempt of 3)" >&2
    [ "$attempt" = 3 ] || sleep 10
  done
  [ "$swept" = 0 ] || { failed=1; echo "teardown: the run's processes were not all stopped (above)" >&2; }
  # A writer that outlived its pane's group ended at the sweep; what it wrote before then shows now.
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

# ---- the rig's services --------------------------------------------------------------------------
free_port() { python3 -c 'import socket, sys; s = socket.socket(); s.bind((sys.argv[1], 0)); print(s.getsockname()[1])' "$nats_host"; }

envoy_compose() {
  docker compose -p "$compose_project" -f "$envoy_compose_file" -f "$work/envoy.compose.yml" "$@"
}

# build_envoy_image builds the Envoy image of --source's commit from its own
# packages/envoy/docker/Dockerfile, once per commit, and checks the image's revision label is that
# commit. A tree with changes no commit holds, an untracked file among them, is refused, since its
# image would carry them under the commit's name.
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

# start_envoy brings up --source's single-node.compose.yml under the run's own compose project: its
# NATS, its one-shot that makes the buckets the listener copies, and its listener. A file of the
# run's own beside it gives each its ports, its container name and the run's own loopback address
# (nats_host: NATS's --addr and health check, the buckets' and the listener's NATS URL, the
# listener's listen host and health check), the listener the image of --source's commit, the
# GitHub webhook route the relay posts to (with envoy_ci_state, the one bucket that route opens,
# among the buckets made) and the review App as its verdict App, and NATS and the listener the
# overview's limits. The token and the webhook secret reach compose through its environment, never
# its arguments.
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

# An explicit read profile lets a dedicated test-repository App use its installation profile
# even when the broker does not publish a second profile with the conventional suffix.
role_app_entry() {
  local command
  if [ -n "${4:-}" ]; then
    # shellcheck disable=SC2016 # The credential subprocess expands these variables.
    printf -v command 'P=%s; [ -z "${LEGION_GITHUB_READ_ONLY:-}" ] || P=%s; exec agent-secrets "$P" --ttl 12h --reason=legion-live-proof-github-app-token ${LEGION_GITHUB_OWNER:+--target "$LEGION_GITHUB_OWNER"} -- printenv "$P"\n' "$3" "$4"
  else
    command=$(app_token_command "$3")
  fi
  printf '  %s:\n    app_id: "%s"\n    token_command: %s\n' "$1" "$2" \
    "$(printf '%s%s' "$dispatch_broker_client_preamble" "$command" | jq -Rs .)"
}

# The review App is distinct when the scenario requires approving an App-authored pull request.
write_role_apps() {
  {
    printf 'github_apps:\n'
    role_app_entry implement "$implement_app_id" "$implement_app_secret"
    if [ "$review_app_id" = "$implement_app_id" ]; then
      printf '  one_app_for_both_roles: true\n'
    else
      role_app_entry review "$review_app_id" "$review_app_secret" "$review_read_secret"
    fi
  } >"$work/github-apps.yaml"
}

write_legion_config() {
  local -a pane_env=()
  local project_settings='{}'
  if [ "$scenario" = fixture ] && [ "${SINGLE_NODE_FIXTURE_PRODUCTION_CHECK:-}" = off ]; then
    project_settings='{production_check: off}'
  fi
  [ -z "$model_base_url" ] || pane_env+=("ANTHROPIC_BASE_URL=$model_base_url")
  {
    scratch_legion_config "$project_settings"
    cat "$work/github-apps.yaml"
    scratch_pane_env "${pane_env[@]}"
    if [ "$scenario" = fixture ] && [ -n "${SINGLE_NODE_FIXTURE_CONFIG:-}" ]; then
      cat "$SINGLE_NODE_FIXTURE_CONFIG"
    fi
  } >"$work/legion.yaml"
}

start_daemon() {
  keep_port daemon_keeper port_daemon
  write_legion_config
  start_kept daemon daemon_keeper LEGION_LISTEN_FD -- \
    env -u NATS_NKEY_SEED -u NATS_NKEY_SEED_FILE -u NATS_DAEMON_NKEY_SEED -u NATS_DAEMON_NKEY_SEED_FILE \
    -u GH_PUBLIC_REPO_PAT "${app_key_unsets[@]}" "${session_unsets[@]}" -u ANTHROPIC_API_KEY \
    HOME="$omp_home" OMP_PROFILE="$profile" PATH="$(legion_path "$state" "$realbin:$rig_path")" \
    "${dispatch_broker_daemon_env[@]}" "$kit/legion" start --config "$work/legion.yaml"
  await_start daemon "$daemon_pid" 180 "the Go daemon to answer /healthz" \
    curl -fsS --max-time 5 "http://127.0.0.1:$port_daemon/healthz"
}

# fresh_project_key prints SN and eight random characters. The shared runner's single-node create
# (staging-run.ts requireUnusedProject) refuses a project under which the test repository already
# holds a branch or a pull request, or whose branches or pull requests cannot be listed whole, so
# the run's issues are created only under a project that is its own.
fresh_project_key() {
  local key
  key=$(head -c 96 /dev/urandom | LC_ALL=C tr -dc 'A-Z0-9')
  [ "${#key}" -ge 8 ] || fail "/dev/urandom gave too few characters for a project key"
  printf 'SN%s\n' "${key:0:8}"
}

# ---- driving an issue ----------------------------------------------------------------------------
# runner_in DIR COMMAND ARGS… runs the shared runner (staging-run.ts) against the rig's own
# Dispatch and the real test repository, the driver's gh acting as the proof human. Bash runs a
# signal's trap only once its foreground child ends, and a watch runs up to 90 minutes, so the
# runner runs in the background and the shell waits on it: a stop signal then reaches the teardown
# at once, whose sweep ends the runner by the run's mark. In the driver's own shell it waits on the
# relay too: a relay that has already ended, as one can while the run polls for the architect's
# answer, or that ends first, fails the run at once, with its last line, since the issue can make
# no progress with no relay.
runner_in() {
  local dir=$1 command=$2 finished status=0
  shift 2
  if [ "$BASHPID" = "$$" ] && [ -n "$relay_pid" ] && ! kill -0 "$relay_pid" 2>/dev/null; then
    relay_pid=
    fail "the GitHub relay stopped before the runner's $command: $(tail -n1 "$evidence/relay.jsonl" 2>/dev/null)"
  fi
  STAGING_RUN_TARGET=single-node STAGING_RUN_PROJECT="$project" STAGING_RUN_REPOSITORY="$repo" \
    STAGING_RUN_DISPATCH_URL="$dispatch_base" STAGING_RUN_SCRATCH_TOKEN="$(cat "$work/dispatch-token")" \
    STAGING_RUN_TRANSCRIPT_READER="${order_reader:-}" ORDER_RIG_WORK="$work" ORDER_RIG_SESSIONS="$profile_agent/sessions" \
    bun "$root/scripts/e2e/staging-run.ts" "$command" --run-dir "$dir" "$@" &
  # The runner the driver waits on, which the teardown ends and takes the lock of (stop_runner)
  # where the run stops before it does.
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

# new_run CASE SPEC [PLAN [VERIFICATION]] creates one issue through the runner and sets issue and
# run_dir; the runner directory is the teardown's once the issue exists.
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

# count_writes LABEL ARGS… runs the write counter over the run's store and the test repository,
# notes its whole report on stderr and prints its verdict line; ARGS are its --issue, --since and
# other options.
count_writes() {
  local label=$1 line
  shift
  bun "$root/scripts/e2e/daemon-writes.ts" count --dsn-file "$work/store-dsn" --out "$evidence/counter/$label" "$@" \
    >"$evidence/counter/$label.txt" 2>&1 || true
  while IFS= read -r line; do note "$label: $line" >&2; done <"$evidence/counter/$label.txt"
  head -n1 "$evidence/counter/$label.txt"
}

# architect_plan_answer prints the architect's register_plan answer once its session holds one:
# lib/plan-answer.ts reads the text of the legion tool's result to the register_plan call, by its
# call id, as the production rehearsal does.
architect_plan_answer() {
  local file
  file=$(claims_list | jq -er --arg issue "$issue" \
    '[.claims[] | select(.issue == $issue and .role == "architect" and (.sessionFile // "") != "")] | last | .sessionFile') || return 1
  bun "$root/scripts/e2e/lib/plan-answer.ts" "$file"
}

# architect_failed succeeds when the daemon has given up the architect's claim, which then answers
# nothing.
architect_failed() {
  claims_list | jq -e --arg issue "$issue" 'any(.claims[]; .issue == $issue and .role == "architect" and .state == "failed")' >/dev/null
}

# plan_answered_or_architect_failed ends the poll for the architect's register_plan answer on either
# outcome: until_true silences the command it polls, so the run decides between them afterwards.
plan_answered_or_architect_failed() { architect_plan_answer >/dev/null || architect_failed; }

# agent_turns prints, for each Oh My Pi session of the run, its role's claim and the number of
# assistant turns its session file holds.
agent_turns() {
  claims_list | jq -r '.claims[] | select((.sessionFile // "") != "") | [.issue, .role, .token, .sessionFile] | @tsv' |
    while IFS=$'\t' read -r i role token file; do
      printf '%s %s %s: %s assistant turns\n' "$i" "$role" "$token" \
        "$(jq -R -s '[split("\n")[] | fromjson? | objects | select(.message.role? == "assistant")] | length' "$file" 2>/dev/null || echo '?')"
    done
}

# The counter control's polls, each a function until_true runs: the daemon's store, read in the
# run's Postgres container, and GitHub's activity of the issue's branch.
store_answers() { docker exec "$rig_postgres_id" psql -U legion -d legion -tAc "$1" | grep -q 1; }
issue_branch_row_done() {
  store_answers "select 1 from single_node_outbox_audit where op = 'DELETE' and row->>'issue' = '$issue' and row->>'kind' = 'issue_branch'"
}
# The last millisecond before the one that holds the issue's first issue_branch row: the end of a
# window that holds the daemon's first rows of the issue and none of its writes. The counter reads
# times to the millisecond, so a window that ended a microsecond before the row held it.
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

# Feature 3's case: left merges by itself, right merges with combine, and combine, an implementation
# task that needs both, starts once left's merge is on the default branch (the spec: a task that
# needs a task that merges by itself, and does not attest it, starts when that merge is on main).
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

# The check whose standing pass the issue's close waits for, after both merges.
two_merges_verification() {
  cat >"$work/verification.md" <<'EOF'
# Verification

:::check{#files-on-main run="Read runs/{{ISSUE}}/left.txt, right.txt and combine.txt on the default branch of the issue's repository." when="after_merge"}
Each of the three files is on the default branch, and each holds its one line: its own name and {{ISSUE}}.
:::
EOF
}

# ---- prerequisites -------------------------------------------------------------------------------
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
review_read_secret=${SINGLE_NODE_REVIEW_READ_PROFILE:-}
if [ -n "$review_read_secret" ]; then
  [[ $scenario = fixture && $review_read_secret =~ ^[A-Z][A-Z0-9_]*$ && -n "$review_app_secret" ]] ||
    fail "SINGLE_NODE_REVIEW_READ_PROFILE requires a named broker profile and an explicit review App in fixture mode"
fi
[[ $implement_app_id =~ ^[1-9][0-9]*$ ]] && [[ $implement_app_secret =~ ^[A-Z][A-Z0-9_]*$ ]] ||
  fail "SINGLE_NODE_IMPLEMENT_APP_ID and SINGLE_NODE_IMPLEMENT_APP_SECRET must name the implement App and its broker github-app secret"
if [[ $scenario = order-judge || $scenario = fixture ]] && [ -z "$review_app_id$review_app_secret" ]; then
  review_app_id=$implement_app_id
else
  [[ $review_app_id =~ ^[1-9][0-9]*$ ]] && [[ $review_app_secret =~ ^[A-Z][A-Z0-9_]*$ ]] ||
    fail "SINGLE_NODE_REVIEW_APP_ID and SINGLE_NODE_REVIEW_APP_SECRET must name the review App and its broker github-app secret"
  [ "$review_app_id" != "$implement_app_id" ] || fail "the review App must be another App than the implement App"
fi
# No process the run starts inherits an App credential: the two broker secrets and their read
# profiles, a review App key command or key, and every *PRIVATE_KEY* variable (lib/github-apps.sh).
app_credential_unsets "$implement_app_secret" ${review_app_secret:+"$review_app_secret"} ${review_read_secret:+"$review_read_secret"}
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

# ---- the rig -------------------------------------------------------------------------------------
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
start_scratch_dispatch "$kit/envoy-dispatch"
dispatch_human POST projects "$(jq -cn --arg key "$project" --arg name "Single-node acceptance $project" '{key:$key,name:$name}')" >/dev/null
dispatch_human PUT "projects/$project/default-repository" "$(jq -cn --arg repo "$repo" '{repo:$repo}')" >/dev/null
# The plugins are packed from --source, which needs its own packages installed.
[ -d "$source_root/node_modules" ] || (cd "$source_root" && bun install --frozen-lockfile --ignore-scripts >/dev/null)
pin=$(<"$source_root/.omp-pin")
mise where "$pin" >/dev/null 2>&1 || mise install "$pin" >&2
for package in pi-envoy pi-legion; do
  (cd "$source_root" && bash scripts/e2e/lib/install-plugin-profile.sh --package "$package" --profile "$profile" --home "$omp_home" \
    --dest "$work/$package" --omp "$pin") >"$work/$package.manifest"
done
case $scenario in
  counter-control) instructions_for_control ;;
  fixture)
    if [ -n "${SINGLE_NODE_FIXTURE_INSTRUCTIONS:-}" ]; then
      cp "$SINGLE_NODE_FIXTURE_INSTRUCTIONS" "$work/instructions.md"
    else
      instructions_for_work
    fi
    if [ -n "${SINGLE_NODE_FIXTURE_PROFILE_SETUP:-}" ]; then
      "$SINGLE_NODE_FIXTURE_PROFILE_SETUP" "$profile_agent"
    fi
    ;;
  *) instructions_for_work ;;
esac
start_daemon
bun "$root/scripts/e2e/daemon-writes.ts" install --dsn-file "$work/store-dsn" >/dev/null
start_process relay bun "$root/scripts/e2e/lib/github-relay.ts" --repo "$repo" --prefix "legion/$project-" \
  --listener "http://$listener_host:$port_listener" --secret-file "$work/webhook-secret" --log "$evidence/relay.jsonl"
note "project $project, profile $profile, Oh My Pi $pin, Dispatch/listener/daemon ports $port_dispatch/$port_listener/$port_daemon"
pass

# ---- the scenarios -------------------------------------------------------------------------------
# GitHub refuses a review by the pull request's author. For an order fixture with no
# second App, the proof human opens the issue's pull request before the implementer pushes.
seed_order_pull() {
  local branch=legion/$issue api=repos/$repo head pull
  head=$(timeout 120 gh api "$api/git/ref/heads/main" --jq .object.sha)
  [[ $head =~ ^[a-f0-9]{40}$ ]] || fail "the order fixture could not read the default head in $repo"
  timeout 120 gh api -X POST "$api/git/refs" -f "ref=refs/heads/$branch" -f "sha=$head" >/dev/null
  runner track-branch --name "$branch"
  timeout 120 gh api -X PUT "$api/contents/order-fixtures/$issue.txt" \
    -f "branch=$branch" -f "message=test: seed pull request for $issue" \
    -f "content=$(printf '%s\n' "$issue" | base64 -w0)" >/dev/null
  pull=$(timeout 120 gh api -X POST "$api/pulls" -f "head=$branch" -f base=main \
    -f "title=$issue: order fixture" --jq .number)
  runner track-pr --number "$pull"
}

write_transcript_reader() {
  order_reader=$work/read-session
  cat >"$order_reader" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
[ "$#" = 2 ] && [ "$1" = --session ]
record=$("$ORDER_RIG_WORK/legion" claims list --json --config "$ORDER_RIG_WORK/legion.yaml" \
  --operator-token-file "$ORDER_RIG_WORK/operator-token" |
  jq -cer --arg session "$2" '[.claims[] | select(.session == $session and (.sessionFile // "") != "") | {token, file: .sessionFile}] | unique | if length == 1 then .[0] else empty end')
file=$(jq -er .file <<<"$record")
token=$(jq -er '.token | select(test("^legion-[A-Za-z0-9._-]+$"))' <<<"$record")
case "$(realpath "$file")" in "$ORDER_RIG_SESSIONS/"*) ;; *) exit 1 ;; esac
prompt=$ORDER_RIG_WORK/state/secrets/$token-system-prompt.md
if [ -f "$prompt" ]; then
  jq -cs --rawfile prompt "$prompt" '{entries: ., composed_prompt: $prompt}' "$file"
else
  jq -cs '{entries: .}' "$file"
fi
EOF
  chmod 0700 "$order_reader"
}

register_fixture_runs() {
  local manifest dir failed=0
  shopt -s globstar nullglob
  for manifest in "$evidence/runs/fixture"/**/manifest.json; do
    dir=${manifest%/manifest.json}
    if [ -d "$dir/.lock" ]; then rmdir "$dir/.lock" || failed=1; fi
    run_dirs+=("$dir")
  done
  shopt -u globstar nullglob
  return "$failed"
}

run_fixture() {
  local finished status=0 commit
  write_transcript_reader
  mkdir -m 0700 "$evidence/runs/fixture"
  commit=$(git -C "$source_root" rev-parse HEAD)
  STAGING_RUN_TARGET=single-node STAGING_RUN_PROJECT="$project" STAGING_RUN_REPOSITORY="$repo" \
    STAGING_RUN_DISPATCH_URL="$dispatch_base" STAGING_RUN_SCRATCH_TOKEN="$(cat "$work/dispatch-token")" \
    STAGING_RUN_TRANSCRIPT_READER="$order_reader" STAGING_RUN_BUILD_COMMIT="$commit" \
    ORDER_RIG_WORK="$work" ORDER_RIG_SESSIONS="$profile_agent/sessions" \
    SINGLE_NODE_FIXTURE_SOURCE="$source_root" SINGLE_NODE_FIXTURE_DIRECTORY="$work" \
    SINGLE_NODE_FIXTURE_REVIEWER="$review_app_login" \
    start_process fixture "$fixture_driver" "$evidence/runs/fixture"
  wait -n -p finished "$fixture_pid" "$relay_pid" || status=$?
  [ "${finished:-}" = "$fixture_pid" ] || fail "the GitHub relay stopped before the fixture (exit $status)"
  [ "$status" = 0 ] || fail "the fixture did not pass (exit $status; logs/fixture.log)"
}

run_order_judge() {
  local role dir
  local -A issues_by_role=()
  write_transcript_reader
  for role in reviewer tester implementer planner; do
    dir=$evidence/runs/order-$role-input
    bun "$root/scripts/e2e/staging-order-run.ts" prepare "$role" "$dir"
    new_run "order-$role" "$dir/spec.md" "$dir/plan.md"
    issues_by_role[$role]=$issue
  done
  # Once a fixture opens even a closed pull request, the shared runner refuses another
  # root in that project. Create all four while the project has no GitHub objects.
  for role in reviewer tester implementer planner; do
    issue=${issues_by_role[$role]}
    dir=$evidence/runs/order-$role-input
    run_dir=$evidence/runs/order-$role
    if [ "$review_app_id" = "$implement_app_id" ] && [[ $role = reviewer || $role = tester ]]; then
      seed_order_pull
    fi
    runner start >/dev/null
    if ! runner watch --until-role "$role" --completed; then
      runner capture --label incomplete >/dev/null || true
      fail "$issue did not complete its $role step"
    fi
    runner capture --label completed >/dev/null
    STAGING_RUN_REPOSITORY=$repo bun "$root/scripts/e2e/staging-order-run.ts" verify "$role" "$dir" "$run_dir" "$issue"
    runner cleanup
  done
}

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
  # The daemon's first rows of an issue come before its issue branch (the design gate and the
  # issue's status in the same transaction), and no GitHub write can, so the window from the start
  # to just before the issue branch row holds the daemon at work and no write.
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
  # A small repository the proof human reads whole, which holds none of the run's writes: the read
  # must answer UNKNOWN because the row ran and GitHub there shows no write it made.
  verdict=$(count_writes github-blind --repo "${SINGLE_NODE_BLIND_REPOSITORY:-cybermonklabs/legion-verdict-scratch}" --issue "$issue" --since "$t2" --until "$deleted")
  [[ $verdict == "daemon writes: UNKNOWN "* ]] || fail "the injected write read on another repository reads '$verdict', not UNKNOWN"
  grep -q 'ran and GitHub shows no write' "$evidence/counter/github-blind.txt" ||
    fail "the injected write read on another repository is UNKNOWN for another reason than a row that ran with no GitHub write (counter/github-blind.txt)"
  pass
  runner capture --label end >/dev/null || note "the capture is incomplete; see $run_dir/snapshots/end/index.json"
}

case $scenario in
  two-merges) begin two-merges; run_two_merges; pass ;;
  counter-control) run_counter_control ;;
  order-judge) begin order-judge; run_order_judge; pass ;;
  fixture) begin fixture; run_fixture; pass ;;
esac

begin teardown
teardown || fail "what the run made was not all removed (above)"
pass
ok=1
echo "single-node acceptance $scenario: PASS (evidence: $evidence)"
