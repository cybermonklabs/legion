#!/usr/bin/env bash





















































































































set -Eeuo pipefail

usage() {
  echo "usage: claude-backend-tmux.sh [--kit DIR] [--case restart|stop [--control]], see scripts/e2e/docs/claude-backend-tmux.md" >&2
  exit 2
}
launcher_case='' control='' kit='' case_quiet=600
for ((i = 1; i <= $#; i++)); do
  case ${!i} in
    --control) control=yes ;;
    --case | --kit)
      name=${!i#--} i=$((i + 1))
      [ "$i" -le $# ] || usage
      if [ "$name" = kit ]; then kit=${!i}; else launcher_case=${!i}; fi
      ;;
    *) usage ;;
  esac
done
case $launcher_case:$control in : | restart: | restart:yes | stop: | stop:yes) ;; *) usage ;; esac
[ -z "$kit" ] || kit=$(cd "$kit" && pwd)

case ${BASH_SOURCE[0]} in */*) e2e_script_dir=${BASH_SOURCE[0]%/*} ;; *) e2e_script_dir=. ;; esac
# shellcheck source-path=SCRIPTDIR source=lib/subreaper.sh
. "$e2e_script_dir/lib/subreaper.sh"



role_issue=${LEGION_ISSUE:-}
# shellcheck source-path=SCRIPTDIR source=lib/tmux-deployment.sh
. "$e2e_script_dir/lib/tmux-deployment.sh"
drop_role_environment

root=$(cd "$(dirname "$0")/../.." && pwd)
secrets=$(mktemp -d -p /dev/shm legion-e2ecc.$$.XXXXXXXX)
work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2ecc.$$.XXXXXXXX")
evidence=${CLAUDE_E2E_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2ecc-evidence.XXXXXXXX")}
if ! reason=$(bash "$root/scripts/e2e/lib/model-gateway-unserved.sh" --fresh "$evidence"); then
  echo "FAIL setup: $reason" >&2
  rmdir "$work" "$secrets"
  exit 1
fi
mkdir -p "$evidence/logs" "$evidence/transcripts"
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"





export LEGION_E2E_RUN=$work
ok=
check=setup
TZ=UTC printf -v check_started '%(%FT%TZ)T' -1
project="CC$(( ($$ + $(date +%s)) % 100000000 ))"
project=${project:0:10}
ptoken=${project,,}
profile="legion-e2ecc-$$-$(date +%s)"
state="$work/state"
omp_home="$work/omp-home"
profile_agent="$omp_home/.omp/profiles/$profile/agent"
repo="sjawhar/legion-smoke"
deployment_tag="legion-e2ecc"
deployment_label="the Claude Code test deployment (scripts/e2e/claude-backend-tmux.sh)"
claude_model=claude-sonnet-5
pg_url=
testpg_dir=
nats_pid=
rig_postgres=
rig_nats=



claude_code_pin=/opt/legion/claude-code
daemon_pid=
dispatch_pid=
listener_pid=
daemon_keeper_pid=
watcher_pid=
port_daemon=
port_listener=


listener_host=127.0.0.1
port_dispatch=
port_nats=
dispatch_base=
dispatch_actor=
proof_human_user=smoke



rig_path=$PATH
proof_human_bin=



github_route=
airlock_bundle="$work/airlock-bundle.pem"
issue=
pr_number=
smoke_file=
stall_offset=
timeout_hook=

begin() { check=$1; TZ=UTC printf -v check_started '%(%FT%TZ)T' -1; printf '== %s\n' "$check"; }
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
# shellcheck source-path=SCRIPTDIR source=lib/claude-transcript.sh
. "$root/scripts/e2e/lib/claude-transcript.sh"
# shellcheck source-path=SCRIPTDIR source=lib/launcher-cases.sh
. "$root/scripts/e2e/lib/launcher-cases.sh"
# shellcheck source-path=SCRIPTDIR source=lib/model-endpoint.sh
. "$root/scripts/e2e/lib/model-endpoint.sh"
# shellcheck source-path=SCRIPTDIR source=../../packages/envoy/scripts/lib/nats-host.sh
. "$root/packages/envoy/scripts/lib/nats-host.sh"
# shellcheck source-path=SCRIPTDIR source=lib/nats-server.sh
. "$root/scripts/e2e/lib/nats-server.sh"

unset DISPATCH_TOKEN



collect_transcripts() {
  local f
  [ ! -d "$profile_agent/sessions" ] || cp -a "$profile_agent/sessions/." "$evidence/transcripts/" 2>/dev/null || true
  for f in "$state"/claude/*/projects/*/*.jsonl; do
    [ -e "$f" ] || continue
    mkdir -p "$evidence/transcripts/claude"
    cp -a "$f" "$evidence/transcripts/claude/" 2>/dev/null || true
  done
}

remove_run_branch() {
  [ -n "$proof_human" ] && [ -n "$issue" ] || return 0
  close_run_pull_requests >&2 || printf "some of this run's pull requests may still be open on %s (above)\n" "$repo" >&2
  [ "$(smoke_branch_state "legion/$issue" 2>/dev/null)" = present ] || return 0
  if timeout 60 gh api -X DELETE "repos/$repo/git/refs/heads/legion/$issue" >/dev/null 2>&1; then
    printf 'deleted %s branch legion/%s\n' "$repo" "$issue" >&2
  else
    printf 'could not delete %s branch legion/%s\n' "$repo" "$issue" >&2
  fi
}

cleanup() {
  local status=$? p swept=0
  set +e


  trap 'printf "cleanup warning: line %s exited %s\n" "$LINENO" "$?" >&2' ERR





  rm -f "$secrets/claude-model-key" "$secrets/claude-key-header" "$secrets/agent-model-key" "$secrets/agent-key-header"
  rm -rf "$work/model-gateway-key" || true



  rm -rf "$secrets/app-key" || true
  stop_tree "$watcher_pid"
  stop_pid "$daemon_pid"
  stop_pid "$dispatch_pid"
  stop_pid "$listener_pid"
  stop_pid "$dispatch_identity_issuer_pid"
  stop_pid "$dispatch_broker_pid"
  stop_pid "$daemon_keeper_pid"
  TMUX_TMPDIR="$work/tmux" tmux -L "legion-$ptoken" kill-server >/dev/null 2>&1 || true


  stop_rig_services


  stop_marked_processes "$work" || {
    swept=$?
    echo "the run's sweep of its own processes failed (stop_marked_processes exited $swept), so a process of the run may still be running" >&2
  }
  release_nats_host
  collect_transcripts
  remove_run_branch
  rm -rf "$secrets" || true
  if [ -n "${ok:-}" ]; then
    rm -rf "$work" || true
  else
    printf "the run's scratch workspace is %s\n" "$work" >&2
  fi
  printf "the run's evidence is %s\n" "$evidence" >&2
  [ -n "${ok:-}" ] || [[ $status =~ ^(129|130|143)$ ]] || [ ! -d "$evidence/model-gateway" ] ||
    bash "$root/scripts/e2e/lib/model-gateway-unserved.sh" --notes "$evidence/model-gateway" "$check_started" "$check" >&2 || true


  app_key_left "$secrets/app-key" || exit 1

  if [ "$swept" != 0 ]; then
    [ -z "${ok:-}" ] || echo "claude backend e2e: FAIL (check process-sweep)" >&2
    exit "$((status == 0 ? 1 : status))"
  fi
  return 0
}
trap cleanup EXIT
trap 'printf "FAIL %s: line %s exited %s: %s\n" "$check" "$LINENO" "$?" "$BASH_COMMAND" >&2' ERR
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM











resolve_claude_code() {
  local dir=$work/claude-code platform want printed got
  if command -v claude >/dev/null; then
    claude_bin=$(command -v claude)
    return 0
  fi
  case $(uname -m) in
    x86_64) platform=linux-x64 ;;
    aarch64) platform=linux-arm64 ;;
    *) fail "no claude is on PATH, and Claude Code has no Linux package for this machine, $(uname -m): the run installs linux-x64 on x86_64 and linux-arm64 on aarch64" ;;
  esac
  want=$(jq -er '.dependencies["@anthropic-ai/claude-code"] | strings' "$claude_code_pin/package.json") ||
    fail "no claude is on PATH, and $claude_code_pin/package.json pins no @anthropic-ai/claude-code to install"
  mkdir -p "$dir" "$work/npm-cache"
  cp -- "$claude_code_pin/package.json" "$claude_code_pin/package-lock.json" "$dir/" ||
    fail "could not copy $claude_code_pin/package.json and package-lock.json into $dir"
  (cd "$dir" && npm ci --ignore-scripts --omit=dev --no-audit --no-fund --cache "$work/npm-cache") >"$evidence/logs/claude-code-install.log" 2>&1 ||
    fail "npm ci of the Claude Code $claude_code_pin/package-lock.json pins into $dir failed; see $evidence/logs/claude-code-install.log"
  rm -rf -- "$work/npm-cache"
  claude_bin=$dir/node_modules/@anthropic-ai/claude-code-$platform/claude
  printed=$("$claude_bin" --version 2>&1) || fail "the installed Claude Code $claude_bin --version failed: $printed"
  read -r got _ <<<"$printed"
  [ "$got" = "$want" ] ||
    fail "the installed Claude Code $claude_bin --version printed '$printed', and $claude_code_pin/package.json pins $want"
}





write_legion_config() {
  local -a pane_env=()
  [ -z "$model_base_url" ] || pane_env+=("ANTHROPIC_BASE_URL=$model_base_url")
  [ -z "$launcher_case" ] || pane_env+=("ANTHROPIC_MODEL=$claude_model")
  [ "$github_route" != proxy ] || pane_env+=("GIT_SSL_CAINFO=$airlock_bundle")
  {
    scratch_legion_config
    printf 'worker_backends:\n  implementer: claude\n'
    [ -z "$launcher_case" ] || launcher_case_config
    cat "$work/github-apps.yaml"
    scratch_pane_env "${pane_env[@]}"
  } >"$work/legion.yaml"
}




write_claude_route() {
  local dir
  dir=$state/claude/$(claim_token "$issue" implementer)
  (umask 077 && mkdir -p "$dir" &&
    printf '#!/bin/sh\nexec cat %s\n' "$secrets/claude-model-key" >"$work/claude-key-command" &&
    jq -n --arg helper "$work/claude-key-command" --arg model "$claude_model" '{apiKeyHelper: $helper, model: $model}' >"$dir/settings.json")
  chmod 0700 "$work/claude-key-command"
  note "the implementer's Claude Code directory $dir names $claude_model and the run's key command"
}











agent_descendant() {
  local shim agent
  local -a args=()
  shim=$(pane_shim "$1") || { printf '%s\n' "$shim"; return 1; }
  if child_running "$shim" "$work/legion" >/dev/null; then
    agent=$(claude_pid "$1") || { printf '%s\n' "$agent"; return 1; }
  elif process_args "$shim" args && [ "${args[2]-}" = launcher ]; then
    agent=$(launcher_agent "$shim") || { printf '%s\n' "$agent"; return 1; }
  else
    agent=$(launched "$shim" "$omp_exe") || { printf '%s\n' "$agent"; return 1; }
  fi
  pane_shim "$1" >/dev/null || {
    printf 'pane incarnation %s ended while its tree was read\n' "$1"
    return 1
  }
  printf '%s\n' "$agent"
}


implementer_claim() {
  "$work/legion" claims list --json --config "$work/legion.yaml" --operator-token-file "$work/operator-token" |
    jq -ce --arg token "$(claim_token "$issue" implementer)" '.claims[] | select(.token == $token)'
}

parent_pid() {
  local stat
  stat=$(cat "/proc/$1/stat") || return 1
  read -r -a stat <<<"${stat##*) }"
  printf '%s\n' "${stat[1]}"
}





claude_pid() {
  local shim bridge child
  shim=$(pane_shim "$1") || { printf '%s\n' "$shim"; return 1; }
  bridge=$(child_running "$shim" "$work/legion") || {
    printf 'the shim %s of pane incarnation %s: %s\n' "$shim" "$1" "$bridge"
    return 1
  }
  child=$(child_of "$bridge") || {
    printf 'the bridge %s of pane incarnation %s: %s\n' "$bridge" "$1" "$child"
    return 1
  }
  claude_ready "$child" || {
    printf 'the child %s of the bridge %s does not run Claude Code yet: it runs %s\n' "$child" "$bridge" "$(readlink "/proc/$child/exe" 2>/dev/null || echo nothing)"
    return 1
  }
  bridged "$child" || {
    printf 'process %s, the child of %s, is no claude of the run'\''s legion claude-bridge\n' "$child" "$bridge"
    return 1
  }
  pane_shim "$1" >/dev/null || {
    printf 'pane incarnation %s ended while its tree was read\n' "$1"
    return 1
  }
  printf '%s\n' "$child"
}




claude_ready() { [ "$(readlink "/proc/$1/exe" 2>/dev/null || :)" = "$claude_exe" ]; }

claude_argv() { tr '\0' '\n' <"/proc/$1/cmdline"; }


ancestry() {
  local pid=$1 line
  local -a args
  while [ -n "$pid" ] && [ "$pid" != 0 ] && [ "$pid" != 1 ]; do
    args=()
    process_args "$pid" args || true
    line=${args[*]-}
    line=${line//$'\n'/ }
    printf '     %s %s\n' "$pid" "${line:0:160}"
    pid=$(parent_pid "$pid") || break
  done
}





bridged() {
  local parent legion
  local -a args
  parent=$(parent_pid "$1") || return 1
  process_args "$parent" args || return 1
  legion=$(realpath -e -- "$work/legion") || return 1
  [ "$(readlink "/proc/$parent/exe")" = "$legion" ] &&
    [ "${args[1]-}" = claude-bridge ] && [ "${args[2]-}" = -- ] && [ "${args[3]-}" = "$claude_bin" ]
}

argv_has_pair() { awk -v flag="$2" -v value="$3" 'prev == flag && $0 == value { found = 1 } { prev = $0 } END { exit !found }' <<<"$1"; }


transcript_since() { tail -c "+$(($1 + 1))" -- "$transcript"; }








background_pair_started() {
  transcript_since "$1" | jq -R -s -e --arg bash "$2" --arg agent "$3" '
    [split("\n")[] | fromjson? | objects | select(.message.content | type == "array") | .message.content[]] as $blocks
    | any($blocks[]; .type == "tool_use" and .name == "Bash" and .input.run_in_background == true
        and ((.input.command // "") | contains($bash)))
      and any($blocks[]; .type == "tool_use" and (.name == "Agent" or .name == "Task")
        and ((.input | tostring) | contains($agent)))' >/dev/null
}




unprompted_turn() { implementer_claim | jq -e '.inTurn == true and .pending == null' >/dev/null; }




phase_task_reached() {
  transcript_since "$1" | jq -R -s -e '
    any(split("\n")[] | fromjson? | objects | select(.type == "user") | .message.content
      | if type == "string" then . else [.[]? | select(.type == "text") | .text] | join("\n") end;
      startswith("Working copy: ") and contains("Phase: implementing."))' >/dev/null
}



implementer_at_rest() { implementer_claim | jq -e '.state == "running" and .inTurn == false and .pending == null' >/dev/null; }











implementer_start_read() {
  jq -R -s -e -r --arg msg "workflow: a step used a read of its agent's calls" --arg claim "$token" '
    [split("\n")[] | fromjson? | objects | select(.msg == $msg and .side == "start" and .kind == "step" and .claim == $claim)]
    | last | select(. != null) | "read at \(.readAt), generation \(.generation), for the step started at \(.startedAt)"' \
    "$evidence/logs/daemon.log"
}












write_step_models_agents() {
  local dir=$1 claims token role file harness model omp_model agents='{}'
  mkdir -p "$dir"
  claims=$(claims_list) || fail "legion claims list failed, so no agents file was written"
  cp -- "$profile_agent/config.yml" "$dir/omp-config.yml" ||
    fail "could not keep a copy of the Oh My Pi profile's settings $profile_agent/config.yml in $dir"
  omp_model=$("$bun_bin" -e 'const model = Bun.YAML.parse(await Bun.file(process.argv.at(-1)).text())?.modelRoles?.default; if (typeof model !== "string" || model === "") process.exit(1); console.log(model);' "$dir/omp-config.yml") ||
    fail "the Oh My Pi profile's settings $profile_agent/config.yml give no modelRoles.default"
  while IFS=$'\t' read -r token role file; do
    if [ "$role" = implementer ]; then
      harness=claude
      cp -- "$state/claude/$token/settings.json" "$dir/settings-$token.json" ||
        fail "could not keep a copy of the implementer's Claude Code settings $state/claude/$token/settings.json in $dir"
      model=$(jq -er '.model | strings' "$dir/settings-$token.json") ||
        fail "the implementer's Claude Code settings $state/claude/$token/settings.json name no model"
      model=anthropic/$model
    else
      harness=omp
      model=$omp_model
    fi
    cp -- "$file" "$dir/transcript-$token.jsonl" || fail "could not copy the $role claim $token's transcript $file into $dir"
    agents=$(jq -c --arg token "$token" --arg harness "$harness" --arg transcript "transcript-$token.jsonl" --arg model "$model" \
      '. + {($token): {harness: $harness, transcript: $transcript, setModel: $model}}' <<<"$agents")
  done < <(jq -r '.claims[] | select((.sessionFile // "") != "") | [.token, .role, .sessionFile] | @tsv' <<<"$claims")
  jq -e 'any(.[]; .harness == "claude")' <<<"$agents" >/dev/null ||
    fail "legion claims list records no implementer claim with a session file: $(jq -c '[.claims[] | {token, role, sessionFile}]' <<<"$claims")"
  jq . <<<"$agents" >"$dir/agents.json"
  note "the agents file $dir/agents.json: $(jq -r 'to_entries | map("\(.key) \(.value.harness) \(.value.setModel)") | join(", ")' <<<"$agents")"
}




















read_step_models() {
  local dir=$1 reader=$work/step-models-reader plain=$evidence/step-models-check.txt
  local lower=$evidence/step-models-check-lower-one.txt file line plain_status=0 lower_status=0
  local -a reading
  mkdir -p "$reader/bin" "$reader/home"
  chmod 0700 "$reader"
  printf '#!/bin/sh\nexec bun %s "$@"\n' "$(single_quoted "$root/packages/envoy-client/bin/dispatch.ts")" >"$reader/bin/dispatch"
  chmod 0700 "$reader/bin/dispatch"
  reading=(PATH="$reader/bin:$realbin:$rig_path" HOME="$reader/home" TMPDIR="$reader"
    XDG_CONFIG_HOME="$reader/config" XDG_STATE_HOME="$reader/state" XDG_CACHE_HOME="$reader/cache"
    ENVOY_CONFIG_FILE="$reader/envoy.json" DISPATCH_STATE_DIR="$reader/dispatch-state" DISPATCH_HOST=omp
    DISPATCH_SESSION_ID="ses_step_models_$ptoken" DISPATCH_URL="$dispatch_base" DISPATCH_TOKEN_FILE="$work/dispatch-token"
    LEGION_E2E_RUN="$LEGION_E2E_RUN")
  local -a check_args=(--issue "$issue" --daemon-log "$evidence/logs/daemon.log" --agents "$dir/agents.json")
  timeout 600 env -i "${reading[@]}" bash "$root/scripts/e2e/step-models-check.sh" \
    "${check_args[@]}" >"$plain" 2>&1 || plain_status=$?
  timeout 600 env -i "${reading[@]}" bash "$root/scripts/e2e/step-models-check.sh" \
    "${check_args[@]}" --lower-one >"$lower" 2>&1 || lower_status=$?
  for file in "$plain" "$lower"; do
    while IFS= read -r line; do note "${file##*/}: $line"; done <"$file"
  done
  note "step-models-check.sh exited $plain_status, its last two lines $(tail -n 2 "$plain" | tr '\n' ';' | sed 's/;$//') (c-real over every harness of the agents file; the run holds the harness claude alone to it), and with --lower-one exited $lower_status, its last two lines $(tail -n 2 "$lower" | tr '\n' ';' | sed 's/;$//')"
  grep -q '^PASS: c-real: harness claude: ' "$plain" ||
    fail "step-models-check.sh printed no 'PASS: c-real: harness claude: …' line (exit $plain_status; $plain)"
  grep -q '^FAIL: c-real: harness claude: ' "$lower" ||
    fail "step-models-check.sh --lower-one, its negative control, printed no 'FAIL: c-real: harness claude: …' line (exit $lower_status; $lower)"
}

begin prerequisites

[ "${#role_environment_dropped[@]}" = 0 ] ||
  note "the caller's environment: the run dropped ${#role_environment_dropped[@]} variables its processes would otherwise inherit: ${role_environment_dropped[*]}"

read_role_apps
model_route=${LEGION_E2E_MODEL_ROUTE:-}
case "$model_route" in
gateway | key-file) ;;
*) fail "LEGION_E2E_MODEL_ROUTE must be gateway or key-file, not '$model_route'" ;;
esac

model_base_url=${LEGION_E2E_MODEL_BASE_URL:-}
if [ -n "$model_base_url" ] && why=$(model_base_url_refusal "$model_base_url") && [ -n "$why" ]; then
  fail "LEGION_E2E_MODEL_BASE_URL $why: name the model endpoint's base URL, or leave it unset for Anthropic's own"
fi




key_file_var=LEGION_E2E_CLAUDE_KEY_FILE
key_file=${LEGION_E2E_CLAUDE_KEY_FILE:-}
if [ -z "$key_file" ] && [ "$model_route" = key-file ]; then
  key_file_var=LEGION_E2E_ANTHROPIC_KEY_FILE
  key_file=${LEGION_E2E_ANTHROPIC_KEY_FILE:-}
  [ -n "$key_file" ] ||
    fail "LEGION_E2E_CLAUDE_KEY_FILE and LEGION_E2E_ANTHROPIC_KEY_FILE are both unset: under LEGION_E2E_MODEL_ROUTE=key-file one file holding the Anthropic API key serves the Claude Code implementer and the Oh My Pi agents"
fi
[ -n "$key_file" ] ||
  fail "LEGION_E2E_CLAUDE_KEY_FILE is unset: name a file holding the Anthropic API key the Claude Code implementer reaches its model with"
[ -f "$key_file" ] && [ -r "$key_file" ] || fail "$key_file_var names $key_file, which is not a readable file"
agent_key_file=$key_file
if [ "$model_route" = key-file ]; then
  agent_key_file=${LEGION_E2E_ANTHROPIC_KEY_FILE:-$key_file}
  [ -f "$agent_key_file" ] && [ -r "$agent_key_file" ] ||
    fail "LEGION_E2E_ANTHROPIC_KEY_FILE names $agent_key_file, which is not a readable file"
fi
choose_rig_backend
refuse_leftovers legion-e2ecc
for tool in go jq curl python3 tmux bun mise gh jj; do command -v "$tool" >/dev/null || fail "$tool is required"; done


require_postgres
command -v claude >/dev/null || command -v npm >/dev/null ||
  fail "neither claude nor npm is on PATH: with no claude the run installs the Claude Code $claude_code_pin pins with npm ci"
command -v agent-secrets >/dev/null || fail "agent-secrets, the secrets broker's client every role's token_command runs, is required"
[ "$model_route" != gateway ] || command -v hawk-token >/dev/null || fail "hawk-token is required under LEGION_E2E_MODEL_ROUTE=gateway"
(umask 077 && tr -d '[:space:]' <"$key_file" >"$secrets/claude-model-key")
[ -s "$secrets/claude-model-key" ] || fail "$key_file_var ($key_file) holds no key"


model_key_preflight "$model_base_url" "$secrets/claude-model-key" "$secrets/claude-key-header" "$key_file_var ($key_file)"
note "the Claude Code implementer's key from $key_file: ${model_base_url:-Anthropic} accepts it"

if [ -n "$model_base_url" ] && [ "$agent_key_file" != "$key_file" ]; then
  (umask 077 && tr -d '[:space:]' <"$agent_key_file" >"$secrets/agent-model-key")
  [ -s "$secrets/agent-model-key" ] || fail "LEGION_E2E_ANTHROPIC_KEY_FILE ($agent_key_file) holds no key"
  model_key_preflight "$model_base_url" "$secrets/agent-model-key" "$secrets/agent-key-header" "LEGION_E2E_ANTHROPIC_KEY_FILE ($agent_key_file)"
  rm -f "$secrets/agent-model-key"
  note "the Oh My Pi agents' key from $agent_key_file: $model_base_url accepts it"
fi






github_apps_client_preamble=$dispatch_broker_client_preamble
write_role_apps






bun_bin=$(pinned_bun "the run builds claude-envoy with packages/claude-envoy/scripts/build.ts, whose bundler output depends on the exact Bun build (LEGION-568)") || exit 1
read_app_logins










realbin=$(real_bin_path "$work/realbin" gh jj tmux)
ln -sfn "$bun_bin" "$realbin/bun"
route_proof_human_gh
require_proof_human
note_github_route
gh repo view "$repo" --json name >/dev/null || fail "the driver's gh, the proof human's, cannot read $repo"


resolve_claude_code




claude_exe=$(native_program "$claude_bin") || claude_exe=$(first_native claude) ||
  fail "Claude Code: $claude_bin is a wrapper, and $claude_exe"
note "Claude Code: $claude_bin ($("$claude_bin" --version)); bun: $bun_bin"
make_state_dir
mkdir -p "$work/xdg" "$work/tmux"
chmod 0700 "$work/xdg" "$work/tmux"
make_omp_home "$omp_home"
case "$model_route" in
gateway)
  key_command=$(bash "$root/scripts/e2e/lib/install-model-gateway.sh" --profile "$profile" --home "$omp_home" --dest "$evidence/model-gateway" --cache-dir "$secrets/model-gateway-cache") ||
    fail "the Oh My Pi agents' model route through the Hawk model gateway could not be installed (the reason is above)"
  ;;
key-file)
  key_command=$(bash "$root/scripts/e2e/lib/install-key-file-model-route.sh" --profile "$profile" --home "$omp_home" --dest "$evidence/model-gateway" \
    --key-dir "$work/model-gateway-key" --key-file "$agent_key_file" --base-url "${model_base_url:-$anthropic_base_url}") ||
    fail "the Oh My Pi agents' model route through the key file could not be installed (the reason is above)"
  ;;
esac
note "the Oh My Pi agents' model route ($model_route): keyed by $key_command$([ "$model_route" = key-file ] && printf ', from %s, calling %s' "$agent_key_file" "${model_base_url:-$anthropic_base_url}")"
export XDG_STATE_HOME="$work/xdg"
export TMUX_TMPDIR="$work/tmux"
pass

begin rig
(umask 077 && head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n' >"$work/envoy-token" &&
  printf 'Authorization: Bearer %s\n' "$(cat "$work/envoy-token")" >"$work/envoy-auth-header" &&
  head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n' >"$work/dispatch-token" &&
  printf 'Authorization: Bearer %s\n' "$(cat "$work/dispatch-token")" >"$work/dispatch-auth-header" &&
  printf 'X-Dispatch-User: %s\n' "$proof_human_user" >"$work/dispatch-human-header" &&
  head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n' >"$work/operator-token")
chmod 0600 "$work"/*token "$work"/*-header
if [ -n "$kit" ]; then
  take_kit "$kit"
else
  bash "$root/scripts/e2e/lib/claude-backend-kit.sh" "$work" || fail "the run's Go programs did not build (above)"
  built=$(bash "$root/scripts/e2e/lib/built-from.sh" "$root" "$work/legion" "$work/legiond" "$work/envoy-listener" "$work/envoy-dispatch") || fail "lib/built-from.sh could not say what the run built"
  while IFS= read -r line; do note "$line"; done <<<"$built"
fi
start_postgres
start_nats
note "Postgres: $rig_postgres; NATS: $rig_nats, on $nats_host:$port_nats"


provision_fixture_buckets "$work/fixturebuckets" "nats://$nats_host:$port_nats"

(cd "$root" && "$realbin/bun" install --frozen-lockfile --ignore-scripts >/dev/null)
dispatch_identity_start
dispatch_broker_start
start_listener
# shellcheck disable=SC2119 # the Claude Code proof's Dispatch takes no setting of its own
start_dispatch
dispatch_human POST /api/v2/projects "$(jq -cn --arg key "$project" --arg name "Claude backend proof $project" '{key:$key,name:$name}')" >/dev/null
dispatch_human PATCH "/api/v2/projects/$project" "$(jq -cn --arg repo "$repo" '{default_repository:$repo}')" >/dev/null


"$realbin/bun" "$root/packages/claude-envoy/scripts/build.ts" --out "$work/claude-envoy" >/dev/null



plugin_omp=()
[ -z "${LEGION_OMP_PATH:-}" ] || plugin_omp=(--omp-path "$LEGION_OMP_PATH")
envoy_manifest=$(bash "$root/scripts/e2e/lib/install-plugin-profile.sh" --package pi-envoy --profile "$profile" --home "$omp_home" --dest "$work/pi-envoy" "${plugin_omp[@]}")
manifest=$(bash "$root/scripts/e2e/lib/install-plugin-profile.sh" --package pi-legion --profile "$profile" --home "$omp_home" --dest "$work/pi-legion" "${plugin_omp[@]}")
pin=$(<"$root/.omp-pin")
resolve_omp



omp_exe=$(omp_program "$pin") || fail "the Oh My Pi the daemon would run for $pin is not one the kernel runs: $omp_exe"
cat >"$work/instructions.md" <<'EOF'
# Claude Code backend proof instructions

This is a throwaway workflow proof. A tree's root architect starts its tree from the task its
start carries and the daemon's `catch-up` notice, as its role says: it writes the spec in the
issue's own primary document, then waits. The design gate is off, so the spec needs no approval,
and Dispatch reads approvals itself, so there is nothing to register. It gives Legion no plan: it calls
no `register_plan`, so the issue runs the project's default steps, which this proof walks from its
planner on. Apart from that, do not act until a human Dispatch message targeted
at your own session gives the next exact proof operation; it arrives in your session as a message to
you. Any other notice is not an instruction. Follow your instruction precisely, use the Go-daemon
Legion tools and handoffs, and do not create work outside the issue's smoke branch.

The task that starts your phase (its first line `Working copy: …`, then on the next line
`Continue … Phase: <phase>.`) is such a notice too: in this proof it
is never your instruction. Answer it with one line of plain prose saying you are standing by for
the proof's instruction, call no tool, and do not do the phase's work or call `handoff_complete`
until a Dispatch message from the proof asks you to. A reminder that your phase is still open is
answered the same way, with one line and no tool, until that message comes.
EOF

launcher_env=()
if [ -n "$launcher_case" ]; then
  launcher_case_instructions
  launcher_programs
fi

daemon_start=(LEGION_CLAUDE_PATH="$claude_bin" LEGION_CLAUDE_PLUGIN_DIR="$work/claude-envoy" "${launcher_env[@]}")
start_daemon "${daemon_start[@]}"
note "project $project, profile $profile, plugins $(jq -r '.name + "@" + .version' "$envoy_manifest") and $(jq -r '.name + "@" + .version' "$manifest"), NATS/Dispatch/daemon ports $port_nats/$port_dispatch/$port_daemon"




set -m
pane_watcher </dev/null &
watcher_pid=$!
set +m
pass

if [ -n "$launcher_case" ]; then
  run_launcher_case
  ok=1
  echo "claude backend e2e: PASS (case $launcher_case${control:+, its control})"
  exit 0
fi

begin admission
issue=$(new_issue "Claude Code implementer proof")
write_claude_route
set_status "$issue" todo
until_true 180 "$issue to be admitted" sh -c \
  "'$work/legion' state --json --config '$work/legion.yaml' | jq -e --arg issue '$issue' '.admission.active == [\$issue]' >/dev/null"
pass

begin architect-starts-the-tree
architect_takes_catch_up "$issue" "the proof's"
wait_for_phase "$issue" planning
wait_for_worker "$issue" planner
note "the design gate is off: planning started with no approval"
pass

begin planner-handoff
send_agent "$issue" planner "Claude backend proof planning operation: call the legion tool's handoff_complete with a concise summary and, as its report, the required plan handoff for the one-file smoke change. Do not start another role."
wait_for_phase "$issue" implementing
assert_handoff_record "$issue" planner planning 0
pass

begin claude-implementer-registers
wait_for_worker "$issue" implementer
token=$(claim_token "$issue" implementer)
claim=$(implementer_claim) || fail "no implementer claim $token in legion claims list"
session=$(jq -r .session <<<"$claim")
transcript=$(jq -r .sessionFile <<<"$claim")
pane=$(jq -r .locator.tmux.pane <<<"$claim")
generation=$(jq -r .generation <<<"$claim")
case "$transcript" in
  "$state/claude/$token/projects/"*"/$session.jsonl") ;;
  *) fail "the implementer registered session file $transcript, want $state/claude/$token/projects/<cwd>/$session.jsonl" ;;
esac
[ -s "$transcript" ] || fail "the implementer's transcript $transcript is missing or empty"
pane_incarnation=$(claim_incarnation "$issue" implementer)
cc=$(claude_pid "$pane_incarnation") || fail "the implementer pane (incarnation $pane_incarnation) runs no Claude Code: $cc"
argv=$(claude_argv "$cc")
argv_has_pair "$argv" --session-id "$session" || fail "the implementer's claude was not started with --session-id $session: $(tr '\n' ' ' <<<"$argv" | cut -c1-300)"
bridged "$cc" || fail "the implementer's claude (pid $cc) is not a child of legion claude-bridge; the pane's processes above it:"$'\n'"$(ancestry "$cc")"
note "implementer claim $token: generation $generation, pane $pane, Claude Code session $session, transcript $transcript; its claude's argv is $(wc -c <"/proc/$cc/cmdline") bytes"
pass

















begin stop-hook-reminds-the-open-phase








until_true 120 "the first step's task to reach the implementer's Claude Code session" phase_task_reached 0
until_true 300 "the implementer's start turn to end" implementer_at_rest
stall_offset=$(stat -c %s "$transcript")
send_agent "$issue" implementer "Claude backend proof stall operation: reply with one line of plain prose saying you are standing by for your implementation instruction, and end your turn there. Change nothing, do not call the legion tool in this turn, and call no other tool either. Legion will then remind you that your phase is not complete: answer that reminder with one more line of plain prose saying the proof will instruct you next, under these same rules — no legion tool and no other tool."
timeout_hook=report_stall_entries
until_true 600 "the implementer's turn to end with its phase open and the reminder to reach it as Stop hook feedback" \
  reminded_or_completed "$stall_offset"
stop_hook_reminded "$stall_offset" ||
  fail "the implementer completed its phase (handoff $(implementer_handoff)) before the proof's stall instruction left it a turn ending with the phase open: it did the work of the task that started its phase, against the proof's instructions, so there was no open phase for the Stop hook to remind"
until_true 300 "the blocked turn to be continued in the same session" reminded_turn_continued "$stall_offset"
timeout_hook=
until_true 300 "the reminded implementer's turn to end" issue_worker_at_rest "$issue" implementer
note "the implementer ended a turn with implementing still open: Claude Code carried its Stop hook's block back as Stop hook feedback naming \"$stall_reminder_needle\", and took one more turn on it"
pass

begin claude-implementer-handoff
marker="claude-proof-marker-$ptoken-$RANDOM$RANDOM"
send_agent "$issue" implementer "Claude backend proof implementation operation ($marker): make the smallest one-file change this issue's spec describes in your $repo workspace, commit it on legion/$issue, push the branch to origin, open a pull request from legion/$issue to the repository's default branch, then call the legion tool's handoff_complete with a concise summary and, as its report, the required implementation handoff. Do not merge."
assert_implementer_handoff 900
until_true 300 "the implementer's turn to end" issue_worker_at_rest "$issue" implementer
note "handoff_complete through mcp__legion__legion carried the implementer's report, which the daemon wrote as its Dispatch handoff record under its Claude Code session $session, and its pushed commit $commit on $repo, which changes nothing under .legion/, with one pull request open on legion/$issue"
pass










begin claude-background-tasks
cc=$(claude_pid "$(claim_incarnation "$issue" implementer)") || fail "the implementer pane runs no Claude Code: $cc"
declare -A background_env=()



read_environ "$cc" background_env ||
  fail "the implementer's Claude Code (pid $cc) environment was not read; its reason is the line above"
[ -z "${background_env[CLAUDE_CODE_DISABLE_BACKGROUND_TASKS]+set}" ] ||
  fail "the implementer's Claude Code (pid $cc) carries CLAUDE_CODE_DISABLE_BACKGROUND_TASKS=${background_env[CLAUDE_CODE_DISABLE_BACKGROUND_TASKS]}, want it unset: the runtime sets it no more, and an operator that wants it off sets it itself"
[ "${background_env[CLAUDE_CODE_DISABLE_CRON]-}" = 1 ] ||
  fail "the implementer's Claude Code (pid $cc) has CLAUDE_CODE_DISABLE_CRON=${background_env[CLAUDE_CODE_DISABLE_CRON]-<unset>}, want 1: scheduled prompts stay off"
note "the implementer's Claude Code (pid $cc) sets no CLAUDE_CODE_DISABLE_BACKGROUND_TASKS and keeps CLAUDE_CODE_DISABLE_CRON=1"
bash_marker="claude-background-bash-$ptoken-$RANDOM$RANDOM"
agent_marker="claude-background-agent-$ptoken-$RANDOM$RANDOM"
background_file="$work/claude-background-$ptoken.txt"
rm -f -- "$background_file"
background_offset=$(stat -c %s "$transcript")
send_agent "$issue" implementer "Claude backend proof background operation: start two pieces of work that outlive this turn and then end the turn at once. (1) With the Bash tool and run_in_background true, run exactly: /usr/bin/sleep 90 && printf '%s\\n' $bash_marker > $background_file && echo $bash_marker. (2) With your subagent tool, whichever of Task and Agent this build gives you, and run_in_background true, dispatch a subagent whose whole instruction is: sleep 90 seconds, then answer with the single word $agent_marker. Then end your turn with one line of plain prose saying both are running. Do not wait for either result in this turn, change no file of the repository, and call the legion tool in no turn of this operation. When the bash job's result reaches you, reply with one line BASH-RESULT $bash_marker and nothing else; when the subagent's result reaches you, reply with one line AGENT-RESULT $agent_marker and nothing else. Write neither of those two lines before the result it names has reached you."
until_true 600 "the implementer to start the background bash job and the background subagent" \
  background_pair_started "$background_offset" "$bash_marker" "$agent_marker"
until_true 300 "the implementer's turn to end while that work runs on" issue_worker_at_rest "$issue" implementer
[ ! -e "$background_file" ] ||
  fail "$background_file exists while the turn that started the job has only just ended: the job must still be sleeping, or it proves nothing of a result that outlives its turn"
turn_ended_offset=$(stat -c %s "$transcript")
note "the implementer started a background Bash job and a background subagent and ended its turn with both still running; $background_file is not written yet"


until_true 600 "a turn the daemon handed no task, which the first background result started" unprompted_turn
note "the daemon has the implementer working on no delivery of its own: the turn a background result started, reported by the bridge as agent_start…agent_end"
until_true 900 "the bash job's result to reach the implementer in a turn of its own" \
  resumed_reply_names "$turn_ended_offset" "BASH-RESULT $bash_marker"
until_true 900 "the subagent's result to reach the implementer in a turn of its own" \
  resumed_reply_names "$turn_ended_offset" "AGENT-RESULT $agent_marker"
[ -s "$background_file" ] || fail "the background bash job never wrote $background_file"
grep -Fq -- "$bash_marker" "$background_file" ||
  fail "$background_file does not carry $bash_marker: $(head -c 200 -- "$background_file")"
until_true 300 "the implementer's last background turn to end" issue_worker_at_rest "$issue" implementer
note "both results reached the implementer in turns of their own, after the turn that started them had ended, and the bash job wrote $background_file"
pass

begin kill-resumes-the-same-claude-session
size=$(stat -c %s "$transcript")
prefix=$(head -c "$size" "$transcript" | sha256sum)
turns=$(jq -R -s '[split("\n")[] | fromjson? | objects | select(.type == "user" or .type == "assistant")] | length' "$transcript")
tmux -L "legion-$ptoken" kill-pane -t "$pane"
until_true 300 "the implementer to relaunch after its pane was killed" sh -c \
  "'$work/legion' claims list --json --config '$work/legion.yaml' --operator-token-file '$work/operator-token' |
    jq -e --arg token '$token' --argjson gen '$generation' '.claims[] | select(.token == \$token) | .generation > \$gen' >/dev/null"
until_true 300 "the relaunched implementer to register" issue_worker_live "$issue" implementer "$pane"
claim=$(implementer_claim)
[ "$(jq -r .session <<<"$claim")" = "$session" ] || fail "the relaunch registered session $(jq -r .session <<<"$claim"), want $session"
[ "$(jq -r .sessionFile <<<"$claim")" = "$transcript" ] || fail "the relaunch registered session file $(jq -r .sessionFile <<<"$claim"), want $transcript"
cc=$(claude_pid "$(claim_incarnation "$issue" implementer)") || fail "the relaunched implementer pane runs no Claude Code: $cc"
argv=$(claude_argv "$cc")
argv_has_pair "$argv" --resume "$session" || fail "the relaunched claude was not started with --resume $session: $(tr '\n' ' ' <<<"$argv" | cut -c1-300)"
[ "$(head -c "$size" "$transcript" | sha256sum)" = "$prefix" ] || fail "the transcript's first $size bytes changed across the relaunch"
send_agent "$issue" implementer "Claude backend proof after a relaunch: reply with one line of plain prose that quotes the proof marker your implementation instruction in this session carried. Change nothing and call no tool."
until_true 600 "the resumed implementer to quote its first instruction's marker" resumed_reply_names "$size" "$marker"
note "killed pane $pane (generation $generation): generation $(jq -r .generation <<<"$claim") runs claude --resume $session; the transcript kept its $turns earlier turns ($size bytes unchanged) and the resumed session quoted $marker"
pass












begin claude-implementer-second-step
wait_for_worker "$issue" tester
pr_number=$(timeout 60 gh pr list -R "$repo" --state open --head "legion/$issue" --json number --jq '.[0].number // empty') ||
  fail "could not list the open pull requests on $repo branch legion/$issue"
[ -n "$pr_number" ] || fail "$repo has no pull request open on legion/$issue for the tester to fail"
smoke_file=$(timeout 60 gh api --paginate "repos/$repo/pulls/$pr_number/files" --jq '.[].filename') ||
  fail "could not list the files $repo#$pr_number changes"
if [ -z "$smoke_file" ] || [ "$(wc -l <<<"$smoke_file")" != 1 ]; then
  fail "$repo#$pr_number changes the files '$(tr '\n' ' ' <<<"$smoke_file")', want the spec's one file"
fi
correction="claude-proof-correction-$ptoken-$RANDOM$RANDOM"
task_offset=$(stat -c %s "$transcript")
send_agent "$issue" tester "Claude backend proof test operation: inspect the implementer's one-file change to $smoke_file on pull request #$pr_number, then fail it with one correction. Call the legion tool's handoff_complete with verdict fail, no return_to, and, as its report, the required test handoff with verdict fail, naming as its one correction: append the line \`$correction\` to the end of $smoke_file, below the lines already there, and change nothing else. The spec permits one more line in that file, so this correction is in scope. Change no file yourself, and do not start another role."
wait_for_phase "$issue" implementing 1200
assert_handoff_record "$issue" tester testing 0
verdict=$(db_value "select verdict from phases where issue = '$issue' and role = 'tester'")
[ "$verdict" = fail ] || fail "the tester's completion moved $issue back to implementing with the verdict '$verdict', want fail"
until_true 120 "the daemon's read of the implementer's calls at its second step's start, its Claude Code live" implementer_start_read
start_read=$(implementer_start_read)


until_true 120 "the second step's task to reach the implementer's Claude Code session" phase_task_reached "$task_offset"
until_true 300 "the implementer's answer to that task to end" implementer_at_rest








send_agent "$issue" implementer "Claude backend proof correction operation: the tester failed your change and names one correction: append the line \`$correction\` to the end of $smoke_file in your $repo workspace, below the lines already there, and change nothing else. Commit it on legion/$issue, push the branch to origin, which updates the existing pull request #$pr_number, then call the legion tool's handoff_complete with a concise summary and, as its report, the required implementation handoff: a push alone does not complete the phase. Do not merge. Once handoff_complete answers, call no other tool, and end your turn with a plain-prose reply of about 800 words that says what the correction changed, how you checked it, and what the legion tool answered."


wait_for_phase "$issue" testing 1200
assert_handoff_record "$issue" implementer implementing 0
second_commit=$(implementer_handoff)
[ -n "$second_commit" ] && [ "$second_commit" != "$commit" ] ||
  fail "the implementer's second completion reported the commit '$second_commit', want a new one past its first, $commit"
tip=$(timeout 60 gh api "repos/$repo/git/ref/heads/legion/$issue" --jq .object.sha) ||
  fail "could not read the tip of $repo branch legion/$issue"
[ "$tip" = "$second_commit" ] ||
  fail "$repo branch legion/$issue is at $tip, want the commit the implementer's second completion reported, $second_commit"
last_line=$(timeout 60 gh api "repos/$repo/contents/$smoke_file?ref=$tip" --jq .content | base64 -d | tail -n 1) ||
  fail "could not read $smoke_file at $tip on $repo"
[ "$last_line" = "$correction" ] ||
  fail "$smoke_file at $tip, the tip of $repo branch legion/$issue, ends with the line '$last_line', want the tester's correction $correction"
until_true 300 "the implementer's turn to end" issue_worker_at_rest "$issue" implementer
note "the tester's verdict $verdict sent $issue back to implementing at review round 0; the daemon's start read of the implementer's second step: $start_read; the implementer pushed the correction to $repo#$pr_number as $second_commit, the tip of legion/$issue, whose $smoke_file now ends with $correction"
pass

begin every-launch-endpoint-checked
timeout_hook=report_unchecked_launches
until_true 60 "every launched pane to be endpoint-checked" no_unchecked_launches
note "$(wc -l <"$evidence/pane-endpoints-checked.txt") launched panes endpoint-checked before registration"
pass

begin step-models-c-real
timeout_hook=
write_step_models_agents "$evidence/step-models"
read_step_models "$evidence/step-models"
pass

ok=1
echo "claude backend e2e: PASS"
