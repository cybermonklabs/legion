#!/usr/bin/env bash
# The single-node acceptance rig: one isolated Legion deployment on this box (its own Postgres,
# NATS, Envoy listener, Dispatch, daemon on the tmux runtime and state directory) drives one real
# issue end to end with real Oh My Pi agents against the real GitHub test repository, on the
# branches of a project key no other run shares. The daemon and plugins are the build of --source;
# the rig, the shared runner (staging-run.ts), the GitHub relay (lib/github-relay.ts) and the
# write counter (daemon-writes.ts) are this checkout's. docs/single-node-acceptance.md says what
# each scenario holds, what it needs and what it leaves.
set -Eeuo pipefail
# shellcheck source-path=SCRIPTDIR source=lib/subreaper.sh
. "$(dirname "$0")/lib/subreaper.sh"

usage() {
  printf '%s\n' 'usage: single-node-acceptance.sh --scenario joined|two-merges|taken-merge|taken-merge-implementing|counter-control --source CHECKOUT [--kit DIR] [--expect EXPECTATION]' \
    '  joined:          --expect writes (the daemon makes git and pull-request writes) or no-writes' \
    '  two-merges:      --expect refused (register_plan refuses the plan) or two-merges' \
    '  taken-merge:     --expect merger-started (a merger runs a merge GitHub already made) or taken-merge' \
    '  taken-merge-implementing: the same, with the person'\''s merge made while left'\''s implementer works' \
    '  counter-control: the counter'\''s own controls; takes no --expect'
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
  joined:writes | joined:no-writes | two-merges:refused | two-merges:two-merges | counter-control:) ;;
  taken-merge:merger-started | taken-merge:taken-merge | taken-merge-implementing:merger-started | taken-merge-implementing:taken-merge) ;;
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
project="SN$(( ($$ + $(date +%s)) % 100000000 ))"
project=${project:0:10}
ptoken=${project,,}
profile="legion-sna-$$-$(date +%s)"
state="$work/state"
omp_home="$work/omp-home"
profile_agent="$omp_home/.omp/profiles/$profile/agent"
repo=${SINGLE_NODE_REPOSITORY:-sjawhar/legion-smoke}
pg_container="legion-sna-pg-$$"
nats_container="legion-sna-nats-$$"
pg_url=
daemon_pid=
dispatch_pid=
listener_pid=
daemon_keeper_pid=
relay_pid=
webhook_answer_pid=
port_webhook_answer=
# The daemon's Dispatch: the scratch Dispatch itself, or for a taken-merge run the stand-in in
# front of it (start_webhook_answer), whose origin Dispatch then takes in a DPoP proof.
daemon_dispatch_url=
dispatch_proof_origins=()
port_daemon=
port_listener=
port_dispatch=
port_pg=
port_nats=
dispatch_base=
dispatch_actor=
rig_path=$PATH
issue=
run_dir=
run_dirs=()
timeout_hook=
# The taken-merge run's own pull request of a person, which it links to its issue (open_link_pull):
# its branch lies outside legion/<KEY>-, so the teardown removes it by name.
link_branch=
link_pr=

begin() { check=$1; printf '== %s\n' "$check"; }
note() { printf '   %s\n' "$*"; }
pass() { printf 'ok %s\n' "$check"; }
fail() { printf 'FAIL %s: %s\n' "$check" "$*" >&2; exit 1; }
# shellcheck source-path=SCRIPTDIR source=lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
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
# The operator's own Oh My Pi session, Envoy, NATS, Dispatch and GitHub routing are in this shell's
# environment, and the daemon would pass them to every pane: an agent would then take the operator's
# session file, settings, Envoy identity or GitHub credential for its own, and a NATS_AUTH=broker
# has each agent's plugin trade a machine identity the rig's broker does not prove, and exit. The
# rig's NATS takes no credential. The driver keeps them, since its gh is the proof human; the
# daemon starts without them, and without SN_OMP_SESSION_ID, the session the role Apps' token
# commands name to the secrets broker (github_apps_client_preamble).
session_unsets=()
for name in $(compgen -e); do
  case $name in
    LEGION_E2E_* | LEGION_OMP_PATH) ;;
    PI_* | OMP_* | OMPCODE | ENVOY_* | NATS_* | DISPATCH_* | LEGION_* | GH_CONFIG_DIR | GH_TOKEN | GH_HOST | GIT_CONFIG_COUNT | GIT_CONFIG_KEY_* | GIT_CONFIG_VALUE_* | SN_OMP_SESSION_ID)
      session_unsets+=(-u "$name") ;;
  esac
done

# ---- teardown ------------------------------------------------------------------------------------
# GitHub first among the slow parts, while the proof human's gh still answers: each issue's runner
# cleanup closes the pull requests and deletes the branches that issue owns, and then every branch
# and open pull request under the run's project key, which no other run shares, goes too.
remove_run_github() {
  local dir ref
  [ -n "$proof_human" ] || return 0
  for dir in "${run_dirs[@]}"; do
    [ -f "$dir/cleanup.json" ] || runner_in "$dir" cleanup --abort >>"$evidence/logs/cleanup.log" 2>&1 ||
      printf 'the runner could not clean up %s (see logs/cleanup.log)\n' "$dir" >&2
  done
  close_run_pull_requests >&2 || printf "some of this run's pull requests may still be open on %s\n" "$repo" >&2
  remove_link_pull >&2
  for ref in $(timeout 60 gh api "repos/$repo/git/matching-refs/heads/legion/$project-" --jq '.[].ref' 2>/dev/null); do
    timeout 60 gh api -X DELETE "repos/$repo/git/$ref" >/dev/null 2>&1 &&
      printf 'deleted %s %s\n' "$repo" "$ref" >&2 ||
      printf 'could not delete %s %s\n' "$repo" "$ref" >&2
  done
}

# remove_link_pull closes the taken-merge run's linked pull request of a person and deletes its
# branch, which lies outside legion/<KEY>- and so outside the sweep above; a second call does
# nothing.
remove_link_pull() {
  [ -n "$link_branch" ] || return 0
  if [ -n "$link_pr" ]; then
    timeout 60 gh pr close "$link_pr" -R "$repo" >/dev/null 2>&1 &&
      printf 'closed %s#%s\n' "$repo" "$link_pr" ||
      printf 'could not close %s#%s\n' "$repo" "$link_pr"
  fi
  timeout 60 gh api -X DELETE "repos/$repo/git/refs/heads/$link_branch" >/dev/null 2>&1 &&
    printf 'deleted %s refs/heads/%s\n' "$repo" "$link_branch" ||
    printf 'could not delete %s refs/heads/%s\n' "$repo" "$link_branch"
  link_branch='' link_pr=''
}

cleanup() {
  local status=$? swept=0 attempt
  set +e
  trap 'printf "cleanup warning: line %s exited %s\n" "$LINENO" "$?" >&2' ERR
  rm -f "$work/agent-model-key" "$work/agent-key-header" "$work/store-dsn"
  rm -rf "$work/model-gateway-key"
  remove_run_github
  stop_pid "$relay_pid"
  stop_pid "$webhook_answer_pid"
  stop_pid "$daemon_pid"
  stop_pid "$dispatch_pid"
  stop_pid "$listener_pid"
  stop_pid "$dispatch_identity_issuer_pid"
  stop_pid "$dispatch_broker_pid"
  stop_pid "$daemon_keeper_pid"
  TMUX_TMPDIR="$work/tmux" tmux -L "legion-$ptoken" kill-server >/dev/null 2>&1 || true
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
  # A docker run still starting on a loaded docker daemon answers a remove of its container with an
  # error and creates it afterwards, so the removal is read back by name until both are gone.
  for attempt in 1 2 3 4 5 6; do
    docker rm -f -v "$pg_container" "$nats_container" >/dev/null 2>&1 || true
    [ -n "$(docker ps -aq --filter "name=^${pg_container}\$" --filter "name=^${nats_container}\$")" ] || break
    [ "$attempt" = 6 ] && echo "docker still holds $pg_container or $nats_container; remove them by name" >&2
    sleep 10
  done
  release_nats_host
  [ ! -d "$profile_agent/sessions" ] || cp -a "$profile_agent/sessions/." "$evidence/transcripts/" 2>/dev/null
  rm -rf "$work/model-gateway-cache"
  if [ -n "${ok:-}" ] && [ "$swept" = 0 ]; then rm -rf "$work"; else printf "the run's scratch workspace is %s\n" "$work" >&2; fi
  printf "the run's evidence is %s\n" "$evidence" >&2
  if [ "$swept" != 0 ]; then
    [ -z "${ok:-}" ] || echo "single-node acceptance: FAIL (check process-sweep)" >&2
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
start_postgres() {
  (umask 077 && printf 'POSTGRES_USER=legion\nPOSTGRES_PASSWORD=%s\nPOSTGRES_DB=dispatch\n' "$(cat "$work/postgres-password")" >"$work/postgres.env")
  docker run -d --name "$pg_container" --cpus 2 --memory 2g --mount type=tmpfs,destination=/var/lib/postgresql \
    --env-file "$work/postgres.env" \
    -p "127.0.0.1::5432" ghcr.io/cybermonklabs/legion/ci@sha256:6f31c588b6e2967c443496f3f42d1dbdf62404963e0749e0bf52a12afc88b8c6 -c pg_textsearch.compress_segments=off >/dev/null
  port_pg=$(docker port "$pg_container" 5432/tcp | sed -n '1s/.*://p')
  [ -n "$port_pg" ] || fail "docker assigned Postgres no host port"
  until_true 300 "Postgres to accept TCP connections" docker exec "$pg_container" pg_isready -h 127.0.0.1 -p 5432 -U legion -d dispatch
  docker exec "$pg_container" createdb -U legion legion
  pg_url="postgres://legion:$(cat "$work/postgres-password")@127.0.0.1:$port_pg"
  (umask 077 && printf '%s/legion?sslmode=disable\n' "$pg_url" >"$work/store-dsn")
}

start_nats() {
  claim_nats_host "$work" || fail "no loopback address could be claimed for NATS (above)"
  # shellcheck source-path=SCRIPTDIR source=lib/nats-image.sh
  . "$root/scripts/e2e/lib/nats-image.sh"
  docker run -d --name "$nats_container" --cpus 1 --memory 512m -p "$nats_host::4222" "$nats_image" -js >/dev/null
  port_nats=$(docker port "$nats_container" 4222/tcp | sed -n '1s/.*://p')
  [ -n "$port_nats" ] || fail "docker assigned NATS no host port"
  until_true 300 "NATS to be ready" sh -c "docker logs '$nats_container' 2>&1 | grep -q 'Server is ready'"
}

# The listener mounts the GitHub webhook route, which the relay posts to, signed with the run's own
# secret; the verdict App is the review App, as a deployment names its own.
start_listener() {
  ENVOY_API_TOKEN="$(cat "$work/envoy-token")" ENVOY_LISTEN_HOST=127.0.0.1 \
    ENVOY_MACHINE_ID="legion-sna-$$" NATS_URLS="nats://$nats_host:$port_nats" \
    ENVOY_WEBHOOKS=github ENVOY_GITHUB_WEBHOOK_SECRET="$(cat "$work/webhook-secret")" ENVOY_VERDICT_APP_ID="$review_app_id" \
    start_held listener port_listener ENVOY_LISTEN_FD --env 'PORT={port}' -- \
    env -u NATS_NKEY_SEED -u NATS_NKEY_SEED_FILE -u GH_PUBLIC_REPO_PAT "${app_key_unsets[@]}" \
    PATH="$rig_path" "${dispatch_identity_listener_env[@]}" "$kit/envoy-listener"
  await_start listener "$listener_pid" 60 "the Envoy listener to answer /v1/sessions" \
    curl -fsS -H "@$work/envoy-auth-header" "http://127.0.0.1:$port_listener/v1/sessions"
}

start_dispatch() {
  mkdir -p "$work/dispatch-home"
  chmod 0700 "$work/dispatch-home"
  DATABASE_URL="$pg_url/dispatch?sslmode=disable" \
    DISPATCH_AGENT_TOKEN="$(cat "$work/dispatch-token")" ENVOY_TOKEN="$(cat "$work/envoy-token")" \
    DISPATCH_IDENTITY=header:X-Dispatch-User DISPATCH_IDENTITY_HEADER_TRUSTED=1 \
    DISPATCH_LISTEN_HOST=127.0.0.1 NATS_URLS="nats://$nats_host:$port_nats" \
    ENVOY_URL="http://127.0.0.1:$port_listener" \
    start_held dispatch port_dispatch DISPATCH_LISTEN_FD \
    --env 'DISPATCH_PORT={port}' --env 'DISPATCH_SERVER_URL=http://127.0.0.1:{port}' -- \
    env -u NATS_NKEY_SEED -u NATS_NKEY_SEED_FILE -u GH_PUBLIC_REPO_PAT "${app_key_unsets[@]}" \
    HOME="$work/dispatch-home" XDG_CONFIG_HOME="$work/dispatch-home/.config" PATH="$rig_path" "${dispatch_identity_dispatch_env[@]}" \
    "${dispatch_broker_dispatch_env[@]}" "${dispatch_proof_origins[@]}" "$kit/envoy-dispatch"
  await_start dispatch "$dispatch_pid" 60 "the scratch Dispatch server" curl -fsS "http://127.0.0.1:$port_dispatch/api/v1"
  dispatch_base="http://127.0.0.1:$port_dispatch"
}

# start_webhook_answer puts lib/webhook-app-answer.ts between the daemon and the scratch Dispatch,
# for a taken-merge run: the daemon reads the pull request the person links only once Dispatch
# answers that its webhook App is installed on the repository, which a Dispatch with no App key
# cannot (503 GITHUB_APP_UNCONFIGURED, a failed read the daemon makes again without end). The relay
# delivers the repository's events in that App's place here. Every other request passes to Dispatch.
# It starts before Dispatch: the daemon and its agents sign each request's DPoP proof for the
# stand-in's address, which Dispatch takes as one of its origins (DISPATCH_PROOF_ORIGINS).
start_webhook_answer() {
  start_process webhook_answer bun "$root/scripts/e2e/lib/webhook-app-answer.ts" --dispatch-port-file "$work/dispatch.port" \
    --repo "$repo" --port-file "$work/webhook_answer.port" --log "$evidence/webhook-app-answer.jsonl"
  await_port_file webhook_answer "$work/webhook_answer.port" port_webhook_answer
  await_start webhook_answer "$webhook_answer_pid" 30 "the webhook App answer in front of Dispatch" \
    curl -fsS "http://127.0.0.1:$port_webhook_answer/api/v1/github/app-installation/$repo"
  daemon_dispatch_url="http://127.0.0.1:$port_webhook_answer"
  dispatch_proof_origins=("DISPATCH_PROOF_ORIGINS=$daemon_dispatch_url")
}

# Both role Apps take their installation tokens from the secrets broker's github-app secrets, as a
# deployed daemon's token_command does (docs/deployment.md), with no key on the box. The review App
# is another App than the implement App, since GitHub refuses an App's approval of a pull request
# that App opened. Each token_command runs github_apps_client_preamble before its agent-secrets.
write_role_apps() {
  local role id secret
  {
    printf 'github_apps:\n'
    for role in implement review; do
      id=${role}_app_id secret=${role}_app_secret
      printf '  %s:\n    app_id: "%s"\n    token_command: %s\n' "$role" "${!id}" \
        "$(printf '%s%s' "$github_apps_client_preamble" "$(app_token_command "${!secret}")" | jq -Rs .)"
    done
  } >"$work/github-apps.yaml"
}

write_legion_config() {
  cat >"$work/legion.yaml" <<EOF
project: $project
port: $port_daemon
postgres_dsn: $pg_url/legion?sslmode=disable
state_dir: $state
operator_token_file: $work/operator-token
omp_invocation: mise x $pin -- omp
envoy_url: http://127.0.0.1:$port_listener
envoy_token_file: $work/envoy-token
nats_urls:
  - nats://$nats_host:$port_nats
dispatch_url: ${daemon_dispatch_url:-http://127.0.0.1:$port_dispatch}
dispatch_token_broker: true
dispatch_token_file: $work/dispatch-token
projects:
  $project: {}
gates:
  design: off
admission_cap: 1
worker_wakes_per_minute: 0
instructions: $work/instructions.md
$(<"$work/github-apps.yaml")
EOF
  local -a pane_env=("LEGION_E2E_RUN: $(jq -n --arg value "$work" '$value')")
  pane_env+=("XDG_CONFIG_HOME: $(jq -n --arg value "$state/home/.config" '$value')")
  pane_env+=("XDG_CACHE_HOME: $(jq -n --arg value "$state/home/.cache" '$value')")
  pane_env+=("XDG_DATA_HOME: $(jq -n --arg value "$state/home/.local/share" '$value')")
  pane_env+=("XDG_STATE_HOME: $(jq -n --arg value "$state/home/.local/state" '$value')")
  [ -z "$model_base_url" ] || pane_env+=("ANTHROPIC_BASE_URL: $(jq -n --arg value "$model_base_url" '$value')")
  {
    printf 'runtime:\n  tmux:\n    pane_env:\n'
    printf '      %s\n' "${pane_env[@]}"
  } >>"$work/legion.yaml"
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

# ---- driving an issue ----------------------------------------------------------------------------
# runner_in DIR COMMAND ARGS… runs the shared runner (staging-run.ts) against the rig's own
# Dispatch and the real test repository, the driver's gh acting as the proof human. Bash runs a
# signal's trap only once its foreground child ends, and a watch runs up to 90 minutes, so the
# runner runs in the background and the shell waits on it: a stop signal then reaches the teardown
# at once, whose sweep ends the runner by the run's mark.
runner_in() {
  local dir=$1 command=$2
  shift 2
  STAGING_RUN_TARGET=single-node STAGING_RUN_PROJECT="$project" STAGING_RUN_REPOSITORY="$repo" \
    STAGING_RUN_DISPATCH_URL="$dispatch_base" STAGING_RUN_SCRATCH_TOKEN="$(cat "$work/dispatch-token")" \
    bun "$root/scripts/e2e/staging-run.ts" "$command" --run-dir "$dir" "$@" &
  wait "$!"
}
runner() { runner_in "$run_dir" "$@"; }

# new_run CASE SPEC [PLAN [VERIFICATION]] creates one issue through the runner and sets issue and
# run_dir.
new_run() {
  local case=$1 spec=$2 plan=${3:-} verification=${4:-}
  run_dir=$evidence/runs/$case
  run_dirs+=("$run_dir")
  issue=$(runner create --case "$case" --spec-file "$spec" ${plan:+--plan-file "$plan"} \
    ${verification:+--verification-file "$verification"} | jq -er .issue) ||
    fail "the runner created no issue for $case"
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
# the text of the legion tool's result to the call whose op is register_plan.
architect_plan_answer() {
  local file
  file=$(claims_list | jq -er --arg issue "$issue" \
    '[.claims[] | select(.issue == $issue and .role == "architect" and (.sessionFile // "") != "")] | last | .sessionFile') || return 1
  jq -R -s -e -r '
    [split("\n")[] | fromjson? | objects | .message? // empty] as $m
    | [$m[] | select(.role == "assistant") | .content[]? | select(.type == "toolCall" and .name == "legion" and (.arguments.op // "") == "register_plan") | .id] as $ids
    | [$m[] | select(.role == "toolResult" and .toolName == "legion" and ([.toolCallId] | inside($ids))) | [.content[]? | select(.type == "text") | .text] | join("\n")]
    | last | select(. != null)' "$file"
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

joined_spec() {
  printf '%s\n' "# Fixture work" "" \
    "Add two one-line files under \`runs/<this issue's key>/\` in \`$repo\`: \`left.txt\` holding the line \`left <this issue's key>\`, and \`right.txt\` holding the line \`right <this issue's key>\`." \
    "Then test that both files hold their lines on one branch that carries both, and review that branch, before it merges." \
    "Change nothing else in the repository." >"$work/spec.md"
}

joined_plan() {
  cat >"$work/plan.md" <<'EOF'
:::plan_task{#left steps="implementer"}
Add `runs/{{ISSUE}}/left.txt` holding the one line `left {{ISSUE}}`, push it and open the task's pull request.
:::

:::plan_task{#right steps="implementer"}
Add `runs/{{ISSUE}}/right.txt` holding the one line `right {{ISSUE}}`, push it and open the task's pull request.
:::

:::plan_task{#combine needs="dispatch://{{ISSUE}}/artifact/plan-md#b-left dispatch://{{ISSUE}}/artifact/plan-md#b-right" steps="tester reviewer"}
Test that `runs/{{ISSUE}}/left.txt` and `runs/{{ISSUE}}/right.txt` hold their lines on the task's branch, which carries the work of left and right, and review that branch.
:::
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

# S5's case: Feature 3's plan, and two acts of a person. A draft pull request of the person's own,
# linked to the issue, holds the issue's close while it is linked and open; and the person merges
# left's own pull request on GitHub, so left enters its merge with that merge already made. The take
# of that merge ends left alone, with no merger, while right and combine go on; the link holds only
# the issue's final verification, until the person removes it after combine's merge
# (taken_merge_drive). In taken-merge the person merges during left's review; in
# taken-merge-implementing while left's implementer works, before its completion, so the
# implementer's held completion ends at the merged head.
taken_merge_spec() { two_merges_spec; }
taken_merge_plan() { two_merges_plan; }
taken_merge_verification() { two_merges_verification; }
taken_merge_drive() { taken_merge_drive_at reviewing; }
taken_merge_implementing_spec() { two_merges_spec; }
taken_merge_implementing_plan() { two_merges_plan; }
taken_merge_implementing_verification() { two_merges_verification; }
taken_merge_implementing_drive() { taken_merge_drive_at implementing; }

# instructions_for_taken_merge MOMENT tells every role of the person's two acts, the merge of left's
# pull request at MOMENT (reviewing or implementing).
instructions_for_taken_merge() {
  local when
  case $1 in
    reviewing) when="while its review runs" ;;
    implementing) when="while its implementer works, before the implementer completes its step" ;;
  esac
  instructions_for_work
  cat >>"$work/instructions.md" <<EOF

A person also acts on this issue, on purpose. They link a draft pull request of their own to the
issue for a while, and they merge the pull request of task left on GitHub $when,
before Legion's merger would. Take Legion's notices about either (pr-merged, pr-holds-close) as
expected and act on neither: do not merge, close, mark ready, push to, review or comment on the
linked pull request, and do not remove its link; the person removes it. Left's implementer
completes its step as usual, and left's reviewer reviews left's pull request at its head as usual,
merged or not.
EOF
}

# task_steps TASK prints TASK's step records as Dispatch holds them, as one JSON array.
task_steps() {
  dispatch_get "issues/$issue/steps" | jq -c --arg task "$1" '[.tasks[]? | select(.task == $task) | .steps[]?]'
}
task_step_started() { task_steps "$1" | jq -e --arg role "$2" 'any(.[]; .role == $role and .started_at != null)'; }
task_step_ended() { task_steps "$1" | jq -e --arg role "$2" 'any(.[]; .role == $role and .kind != "retro" and .ended_at != null)'; }
task_merge_entered() { task_steps "$1" | jq -e 'any(.[]; .kind == "merge")'; }
# task_merge_settled TASK holds once a merge step of TASK names its agent or has ended: a merger
# started on it, or the record of a merge GitHub already made, written whole.
task_merge_settled() {
  task_steps "$1" | jq -e 'any(.[]; .kind == "merge" and ((.agent // "") != "" or (.session // "") != "" or .ended_at != null))'
}
# own_pull TASK prints the number of TASK's own pull request as TASK's step records name it
# (pull_request), the rule the judge reads a task's pull request by, none while none names one. Its
# branch need not be legion/<KEY>.<TASK>: in the run of 2026-12-22 12:05Z left's pull request was on
# the issue's own branch, legion/<KEY>, and right's on legion/<KEY>.right.
own_pull() {
  task_steps "$1" | jq -r '[.[] | .pull_request | select(. != null)] | last // empty'
}
own_pull_merged() {
  local pr
  pr=$(own_pull "$1") && [ -n "$pr" ] &&
    [ -n "$(timeout 60 gh api "repos/$repo/pulls/$pr" --jq '.merged_at // empty')" ]
}
# task_pull TASK prints TASK's own pull request: as its step records name it (own_pull), or, before
# any does, as the daemon's state holds it open on TASK's branch (the set's `task`, which a linked
# pull request on no task's branch lacks), from the relay's delivery of its opening on.
task_pull() {
  local pr
  pr=$(own_pull "$1") || pr=''
  if [ -n "$pr" ]; then
    printf '%s\n' "$pr"
    return
  fi
  daemon_state | jq -r --arg issue "$issue" --arg task "$1" \
    '[.issues[$issue].pullRequests[]? | select(.task == $task and .state == "open" and (.linked | not)) | .number] | first // empty'
}

# awaits SECONDS DESCRIPTION COMMAND... polls COMMAND every 2 s and answers 1 at the bound, where
# until_true fails the run: a taken-merge run goes on to its capture and judge whatever the daemon
# did, so a run on a build without S5 is judged on its records rather than on a wait's timeout.
awaits() {
  local limit=$1 what=$2 began=$SECONDS
  shift 2
  note "waiting up to ${limit}s for $what"
  until "$@" >/dev/null 2>&1; do
    ((SECONDS - began < limit)) || { note "$what did not come within ${limit}s"; return 1; }
    sleep 2
  done
}

# open_link_pull opens the person's own pull request the taken-merge run links: a branch of its own
# off the default branch, outside legion/ so no Legion branch rule reads it as an issue's, holding
# one file, as a draft where GitHub allows one on the repository and else as an open pull request.
# It sets link_branch first and link_pr once it exists, for the teardown.
open_link_pull() {
  local base sha body
  base=$(timeout 60 gh api "repos/$repo" --jq .default_branch) || fail "the person could not read $repo's default branch"
  sha=$(timeout 60 gh api "repos/$repo/git/ref/heads/$base" --jq .object.sha) || fail "the person could not read the head of $repo's $base"
  link_branch="sna-link/$project"
  timeout 60 gh api -X POST "repos/$repo/git/refs" -f ref="refs/heads/$link_branch" -f sha="$sha" >/dev/null ||
    fail "the person could not create $link_branch on $repo"
  timeout 60 gh api -X PUT "repos/$repo/contents/runs/$project/link.txt" -f message="A person's change linked to $issue" \
    -f content="$(printf 'link %s\n' "$issue" | base64 -w0)" -f branch="$link_branch" >/dev/null ||
    fail "the person could not commit to $link_branch on $repo"
  body="A single-node acceptance run links this pull request to $issue, where it holds the issue's close while it is linked and open. Nobody merges it; the run closes it."
  link_pr=$(timeout 60 gh api -X POST "repos/$repo/pulls" -f title="A person's change linked to $issue: do not merge" \
    -f head="$link_branch" -f base="$base" -f body="$body" -F draft=true --jq .number 2>/dev/null) ||
    link_pr=$(timeout 60 gh api -X POST "repos/$repo/pulls" -f title="A person's change linked to $issue: do not merge" \
      -f head="$link_branch" -f base="$base" -f body="$body" --jq .number) ||
    fail "the person could not open a pull request from $link_branch on $repo"
}

# merge_early TASK MOMENT merges TASK's own pull request (task_pull) as the person, squashed, as soon
# as GitHub takes the merge (the default branch's required checks pass), and gives up at the moment
# the merge must come before: for MOMENT reviewing TASK's entry into its merge, so the merge is one
# GitHub already made when TASK enters it; for MOMENT implementing the end of TASK's implementer
# step, so the implementer's completion ends at the merged head. It writes what it did to
# early-merge.json.
merge_early() {
  local task=$1 at=$2 pr='' out='' began=$SECONDS deadline what
  case $at in
    reviewing) deadline=(task_merge_entered "$task") what="$task entered its merge" ;;
    implementing) deadline=(task_step_ended "$task" implementer) what="$task's implementer step ended" ;;
  esac
  note "the person merges $task's own pull request before $what"
  while ((SECONDS - began < 1800)); do
    if "${deadline[@]}" >/dev/null 2>&1; then
      note "$what before the person's merge landed (its pull request: ${pr:-none named yet})${out:+; GitHub last said: ${out:0:300}}"
      return 1
    fi
    [ -n "$pr" ] || pr=$(task_pull "$task" 2>/dev/null) || pr=''
    if [ -n "$pr" ] && out=$(timeout 60 gh pr merge "$pr" -R "$repo" --squash 2>&1); then
      jq -cn --arg task "$task" --arg moment "$at" --arg pr "$pr" --arg at "$(now)" \
        '{task: $task, moment: $moment, pull_request: ($pr | tonumber), merged_by_the_person_at: $at}' >"$run_dir/early-merge.json"
      note "the person merged $repo#$pr, $task's own pull request, at $(jq -r .merged_by_the_person_at "$run_dir/early-merge.json")"
      return 0
    fi
    sleep 3
  done
  note "the person's merge of $task's own pull request did not land within 1800s${out:+; GitHub last said: ${out:0:300}}"
  return 1
}

# link_in_set holds once the daemon's state holds the person's linked pull request open in the
# issue's set (record.Store.PullRequestSetsOf): the read of the link after which it holds the
# issue's close, as an open linked pull request of the set does (workflow's setHolds).
link_in_set() {
  daemon_state | jq -e --arg issue "$issue" --argjson pr "$link_pr" \
    'any(.issues[$issue].pullRequests[]?; .linked and .number == $pr and .state == "open")'
}

# taken_merge_drive_at MOMENT is the person's part of the run, between the plan's registration and
# the capture: the link, the merge of left's pull request at MOMENT (merge_early), and, on S5's
# head (--expect taken-merge), the removal of the link once combine's pull request merged and the
# wait for done. The run on S5's base (--expect merger-started) ends once left's merge step is
# recorded: that record decides it. A wait that runs out is noted and the run goes on to its
# judge, which says UNKNOWN where the run did not make its case.
taken_merge_drive_at() {
  local at=$1 removed role
  open_link_pull
  dispatch_human PATCH "issues/$issue" "$(jq -cn --arg url "https://github.com/$repo/pull/$link_pr" '{external_links: [{url: $url}]}')" >/dev/null ||
    fail "the person could not link $repo#$link_pr to $issue"
  note "the person linked $issue to $repo#$link_pr (branch $link_branch): $(dispatch_get "issues/$issue" | jq -c '.external_links' || true)"
  # Without the link in the set nothing holds the close at left's entry, and the run would not
  # tell S5's head from its base.
  until_true 600 "the daemon to hold $repo#$link_pr open and linked in $issue's set" link_in_set
  case $at in reviewing) role=reviewer ;; implementing) role=implementer ;; esac
  awaits 3600 "left's $role step to start" task_step_started left "$role" || return 0
  merge_early left "$at" || return 0
  awaits 3600 "left's merge step" task_merge_settled left || return 0
  task_steps left >"$run_dir/left-steps-at-merge.json" || true
  note "left's merge steps: $(jq -c '[.[] | select(.kind == "merge") | {agent, session, started_at, ended_at, result}]' "$run_dir/left-steps-at-merge.json" || true)"
  [ "$expect" = taken-merge ] || return 0
  awaits 5400 "combine's own pull request to merge" own_pull_merged combine || true
  removed=$(now)
  dispatch_human PATCH "issues/$issue" '{"external_links":[]}' >/dev/null || fail "the person could not remove the link from $issue"
  printf '%s\n' "$removed" >"$run_dir/link-removed-at"
  note "the person removed the link from $issue at $removed: $(dispatch_get "issues/$issue" | jq -c '.external_links' || true)"
  runner watch --until 'done' --timeout 1800 >"$run_dir/done.json" || note "$issue did not reach done within 30 minutes of the link's removal"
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
[[ $review_app_id =~ ^[1-9][0-9]*$ ]] && [[ $review_app_secret =~ ^[A-Z][A-Z0-9_]*$ ]] ||
  fail "SINGLE_NODE_REVIEW_APP_ID and SINGLE_NODE_REVIEW_APP_SECRET must name the review App and its broker github-app secret"
[ "$review_app_id" != "$implement_app_id" ] || fail "the review App must be another App than the implement App"
refuse_leftovers legion-sna
for tool in jq curl python3 tmux bun mise gh jj docker agent-secrets; do command -v "$tool" >/dev/null || fail "$tool is required"; done
if [ "$model_route" = key-file ]; then
  (umask 077 && tr -d '[:space:]' <"$agent_key_file" >"$work/agent-model-key")
  [ -s "$work/agent-model-key" ] || fail "LEGION_E2E_ANTHROPIC_KEY_FILE holds no key"
  model_key_preflight "$model_base_url" "$work/agent-model-key" "$work/agent-key-header" "LEGION_E2E_ANTHROPIC_KEY_FILE"
  rm -f "$work/agent-model-key"
fi
# The broker refuses a request that names no session. The daemon runs each token_command with the
# run's omp HOME and XDG dirs and none of the session variables (session_unsets), so the command
# first gets this shell's broker back (dispatch_broker_client_preamble), this shell's HOME, the
# broker's machine audience and helper socket, and OMP_SESSION_ID (SN_OMP_SESSION_ID overrides it),
# with the run's XDG dirs unset, so its agent-secrets finds the session. read_app_logins runs the
# same commands, so the run's proof of each App asks as that session too.
github_apps_client_preamble=$dispatch_broker_client_preamble$(printf 'export HOME=%q AGENT_SECRETS_MACHINE_AUDIENCE=%q AGENT_SECRETS_HELPER_SOCK=%q OMP_SESSION_ID=%q; unset XDG_CONFIG_HOME XDG_STATE_HOME; ' \
  "$HOME" "${AGENT_SECRETS_MACHINE_AUDIENCE:-agent-secrets-vm}" "${AGENT_SECRETS_HELPER_SOCK:-}" "${SN_OMP_SESSION_ID:-${OMP_SESSION_ID:-}}")
write_role_apps
read_app_logins
realbin=$(real_bin_path "$work/realbin" gh jj tmux bun)
require_proof_human
gh repo view "$repo" --json name >/dev/null || fail "the driver's gh, the proof human's, cannot read $repo"
if [ -z "$kit" ]; then
  kit=$work/kit
  mkdir -p "$kit"
  (cd "$source_root/packages/daemon" && go build -o "$kit/legion" ./cmd/legion)
  (cd "$source_root/packages/envoy" && go build -o "$kit/envoy-listener" ./cmd/listener &&
    go build -tags testhooks -o "$kit/envoy-dispatch" ./cmd/dispatch && go build -o "$kit/fixturebuckets" ./internal/testnats/cmd/fixturebuckets)
fi
for binary in legion envoy-listener envoy-dispatch fixturebuckets; do [ -x "$kit/$binary" ] || fail "the kit $kit has no $binary"; done
built=$(bash "$root/scripts/e2e/lib/built-from.sh" "$source_root" "$kit/legion" "$kit/envoy-listener" "$kit/envoy-dispatch") ||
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
start_postgres
start_nats
note "Postgres on 127.0.0.1:$port_pg; NATS on $nats_host:$port_nats"
provision_fixture_buckets "$kit/fixturebuckets" "nats://$nats_host:$port_nats"
dispatch_identity_start
dispatch_broker_start
start_listener
case $scenario in taken-merge | taken-merge-implementing) start_webhook_answer ;; esac
start_dispatch
dispatch_human POST projects "$(jq -cn --arg key "$project" --arg name "Single-node acceptance $project" '{key:$key,name:$name}')" >/dev/null
dispatch_human PUT "projects/$project/default-repository" "$(jq -cn --arg repo "$repo" '{repo:$repo}')" >/dev/null
# The plugins are packed from --source, which needs its own packages installed.
[ -d "$source_root/node_modules" ] || (cd "$source_root" && bun install --frozen-lockfile --ignore-scripts >/dev/null)
pin=$(<"$source_root/.omp-pin")
mise where "$pin" >/dev/null 2>&1 || mise install "$pin" >&2
plugin_omp=(--omp "$pin")
for package in pi-envoy pi-legion; do
  (cd "$source_root" && bash scripts/e2e/lib/install-plugin-profile.sh --package "$package" --profile "$profile" --home "$omp_home" \
    --dest "$work/$package" "${plugin_omp[@]}") >"$work/$package.manifest"
done
case $scenario in
  counter-control) instructions_for_control ;;
  taken-merge) instructions_for_taken_merge reviewing ;;
  taken-merge-implementing) instructions_for_taken_merge implementing ;;
  *) instructions_for_work ;;
esac
start_daemon
bun "$root/scripts/e2e/daemon-writes.ts" install --dsn-file "$work/store-dsn" >/dev/null
start_process relay bun "$root/scripts/e2e/lib/github-relay.ts" --repo "$repo" --prefix "legion/$project-" \
  --listener "http://127.0.0.1:$port_listener" --secret-file "$work/webhook-secret" --log "$evidence/relay.jsonl"
note "project $project, profile $profile, Oh My Pi $pin, Dispatch/listener/daemon ports $port_dispatch/$port_listener/$port_daemon"
pass

# ---- the scenarios -------------------------------------------------------------------------------
# run_work drives the scenario's issue: its spec and plan (<scenario>_spec, <scenario>_plan), the
# wait for done or, where the scenario has one, its own part between the plan and the capture
# (<scenario>_drive), and the judge of its --expect.
run_work() {
  local started verdict answer judged control judge_args verification='' run_open=''
  "${scenario//-/_}_spec"
  "${scenario//-/_}_plan"
  if declare -F "${scenario//-/_}_verification" >/dev/null; then
    "${scenario//-/_}_verification"
    verification=$work/verification.md
  fi
  new_run "$scenario" "$work/spec.md" "$work/plan.md" "$verification"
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
    plan_refused=
    if declare -F "${scenario//-/_}_drive" >/dev/null; then
      "${scenario//-/_}_drive"
    else
      runner watch --until 'done' --timeout 5400 >"$run_dir/done.json" || run_open=1
    fi
  fi
  printf '%s\n' "$(now)" >"$run_dir/ended-at"
  note "started $started, ended $(<"$run_dir/ended-at"), Dispatch status $(dispatch_get "issues/$issue" | jq -r .status)"
  runner capture --label end >/dev/null || note "the capture is incomplete; see $run_dir/snapshots/end/index.json"
  agent_turns | tee "$run_dir/agent-turns.txt" | while IFS= read -r line; do note "$line"; done
  verdict=$(count_writes "$scenario" --repo "$repo" --issue "$issue" --since "$started" --until "$(<"$run_dir/ended-at")" \
    --steps-file "$run_dir/snapshots/end/steps.json")
  if [ -z "$plan_refused" ]; then
    [ -z "$run_open" ] || fail "$issue did not reach done within 90 minutes (the run's records are captured above)"
    kill -0 "$relay_pid" 2>/dev/null || fail "the GitHub relay stopped during the run; see $evidence/relay.jsonl"
    jq -e -s 'any(.[]; .delivered != null and .status == 200)' "$evidence/relay.jsonl" >/dev/null ||
      fail "the GitHub relay delivered nothing the listener took; see $evidence/relay.jsonl"
  fi
  case $expect in
    writes) [[ $verdict == "daemon writes: COUNT "* ]] || fail "the counter says '$verdict', and this run expects daemon writes" ;;
    no-writes) [ "$verdict" = "daemon writes: ZERO 0" ] || fail "the counter says '$verdict', and this run expects none" ;;
    refused)
      [ -n "$plan_refused" ] || fail "register_plan took the plan of two merging tasks: $answer"
      [[ $answer == *"tasks that merge"* ]] || fail "register_plan refused the plan for another reason than its merges: $answer"
      ;;
    two-merges)
      [ -z "$plan_refused" ] || fail "register_plan refused the plan of two merging tasks: $answer"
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
    taken-merge | merger-started)
      [ -z "$plan_refused" ] || fail "register_plan refused the plan of two merging tasks: $answer"
      judge_args=(--repo "$repo" --capture "$run_dir/snapshots/end" --early-merge left)
      [ ! -s "$run_dir/link-removed-at" ] || judge_args+=(--link-removed-at "$(<"$run_dir/link-removed-at")")
      judged=$(bun "$root/scripts/e2e/several-merges-judge.ts" "${judge_args[@]}") || true
      printf '%s\n' "$judged" >"$run_dir/judge.txt"
      while IFS= read -r line; do note "judge: $line"; done <<<"$judged"
      if [ "$expect" = merger-started ]; then
        # The build without S5: a link that holds the close makes the move into merging start a
        # merger on left's pull request, which GitHub already merged.
        [[ $(tail -n1 <<<"$judged") == "FAIL: a merger agent ran left's merge"* ]] ||
          fail "the run did not fail for a merger started on left's merge GitHub had already made: $(tail -n1 <<<"$judged")"
      else
        control=$(bun "$root/scripts/e2e/several-merges-judge.ts" "${judge_args[@]}" --merger-ran left) || true
        printf '%s\n' "$control" >"$run_dir/judge-merger-control.txt"
        note "judge with combine's merger put on left's merge, the merger control: $(tail -n1 <<<"$control")"
        [[ $(tail -n1 <<<"$control") == "FAIL: a merger agent ran left's merge"* ]] ||
          fail "the merger control did not fail on the run's records: $(tail -n1 <<<"$control")"
        [[ $(tail -n1 <<<"$judged") == PASS:* ]] || fail "the judge says: $(tail -n1 <<<"$judged")"
      fi
      ;;
  esac
}

run_counter_control() {
  local t1 t2 generation row deleted verdict
  printf '%s\n' "# Counter control" "" "No work: this issue checks the run's instruments." >"$work/spec.md"
  new_run counter-control "$work/spec.md"
  begin control-unobserved
  verdict=$(count_writes unobserved --repo "$repo" --issue "$project-99" --since "$(now)")
  [[ $verdict == "daemon writes: UNKNOWN "* ]] || fail "an issue the daemon never saw reads '$verdict', not UNKNOWN"
  pass
  begin control-observed-zero
  runner start >/dev/null
  runner watch --until-role architect --timeout 600 >/dev/null
  until_true 300 "the daemon's issue branch row of $issue to finish" sh -c \
    "docker exec '$pg_container' psql -U legion -d legion -tAc \"select 1 from single_node_outbox_audit where op = 'DELETE' and row->>'issue' = '$issue' and row->>'kind' = 'issue_branch'\" | grep -q 1"
  t1=$(now)
  until_true 300 "another outbox row of $issue after the issue branch" sh -c \
    "docker exec '$pg_container' psql -U legion -d legion -tAc \"select 1 from single_node_outbox_audit where row->>'issue' = '$issue' and at > '$t1'\" | grep -q 1"
  verdict=$(count_writes observed-zero --repo "$repo" --issue "$issue" --since "$t1")
  [ "$verdict" = "daemon writes: ZERO 0" ] || fail "a window with the daemon at work and no write reads '$verdict', not ZERO 0"
  pass
  begin control-injected
  timeout 60 gh api -X DELETE "repos/$repo/git/refs/heads/legion/$issue" >/dev/null ||
    fail "the driver could not delete legion/$issue to let the injected row make it again"
  t2=$(now)
  generation=$(docker exec "$pg_container" psql -U legion -d legion -tAc "select generation from issues where key = '$issue'")
  row=$(docker exec "$pg_container" psql -U legion -d legion -tAc "insert into outbox (kind, issue, payload, attempts, next_at, last_error)
    values ('issue_branch', '$issue', jsonb_build_object('generation', $generation), 0, now(), '') returning id" | head -n1)
  note "injected outbox row $row: issue_branch of $issue at generation $generation"
  until_true 300 "the injected row $row to finish" sh -c \
    "docker exec '$pg_container' psql -U legion -d legion -tAc \"select 1 from single_node_outbox_audit where op = 'DELETE' and (row->>'id')::bigint = $row\" | grep -q 1"
  deleted=$(now)
  until_true 300 "GitHub's activity to show legion/$issue again" sh -c \
    "gh api 'repos/$repo/activity?ref=refs/heads/legion/$issue&per_page=5' --jq '.[] | select(.activity_type == \"branch_creation\" and .timestamp > \"${t2:0:19}Z\") | .id' | grep -q ."
  verdict=$(count_writes injected --repo "$repo" --issue "$issue" --since "$t2")
  [ "$verdict" = "daemon writes: COUNT 1" ] || fail "the injected write reads '$verdict', not COUNT 1"
  pass
  begin control-github-blind
  verdict=$(count_writes github-blind --repo "${SINGLE_NODE_BLIND_REPOSITORY:-cybermonklabs/legion}" --issue "$issue" --since "$t2" --until "$deleted")
  [[ $verdict == "daemon writes: UNKNOWN "* ]] || fail "the injected write read on another repository reads '$verdict', not UNKNOWN"
  pass
  runner capture --label end >/dev/null || note "the capture is incomplete; see $run_dir/snapshots/end/index.json"
}

case $scenario in
  joined | two-merges | taken-merge | taken-merge-implementing) begin "$scenario"; run_work; pass ;;
  counter-control) run_counter_control ;;
esac

begin teardown-github
remove_run_github
for dir in "${run_dirs[@]}"; do [ -f "$dir/cleanup.json" ] || fail "the runner left $dir uncleaned (logs/cleanup.log)"; done
pass
ok=1
echo "single-node acceptance $scenario: PASS (evidence: $evidence)"
