# shellcheck shell=bash disable=SC2154,SC2034 # the variables named below are the caller's to set or read

















pg_url=
testpg_dir=
nats_pid=
rig_postgres=
rig_nats=
daemon_pid=
dispatch_pid=
listener_pid=
github_listener_pid=
daemon_keeper_pid=
watcher_pid=
relay_pid=
dispatch_github_pid=
dispatch_github_pem=
dispatch_github_base=
ci_copies=
port_daemon=
port_listener=
port_github_listener=
port_dispatch=
port_nats=
dispatch_base=
dispatch_actor=
proof_human_user=smoke
rig_path=$PATH
proof_human_bin=
github_route=
airlock_bundle="$work/airlock-bundle.pem"
timeout_hook=
model_base_url=

declare -A outcome=()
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
# shellcheck source-path=SCRIPTDIR source=lib/model-endpoint.sh
. "$root/scripts/e2e/lib/model-endpoint.sh"
# shellcheck source-path=SCRIPTDIR source=../../packages/envoy/scripts/lib/nats-host.sh
. "$root/packages/envoy/scripts/lib/nats-host.sh"
# shellcheck source-path=SCRIPTDIR source=lib/nats-server.sh
. "$root/scripts/e2e/lib/nats-server.sh"
# shellcheck source-path=SCRIPTDIR source=lib/pinned-listener.sh
. "$root/scripts/e2e/lib/pinned-listener.sh"

unset DISPATCH_TOKEN

collect_transcripts() {
  [ ! -d "$profile_agent/sessions" ] || cp -a "$profile_agent/sessions/." "$evidence/transcripts/" 2>/dev/null || true
}



run_branches() {
  gh_bounded api --paginate "repos/$repo/git/matching-refs/heads/legion/$project-" --jq '.[].ref | ltrimstr("refs/heads/")'
}




remove_run_branches() {
  local branch branches
  [ -n "$proof_human" ] && [ -s "$evidence/issues.txt" ] || return 0
  close_run_pull_requests >&2 || printf "some of this run's pull requests may still be open on %s (above)\n" "$repo" >&2
  branches=$(run_branches) || {
    printf "could not list this run's branches on %s, so they may remain: %s\n" "$repo" "$(gh_said $?)" >&2
    return 0
  }
  for branch in $branches; do
    if gh_bounded api -X DELETE "repos/$repo/git/refs/heads/$branch" >/dev/null; then
      printf 'deleted %s branch %s\n' "$repo" "$branch" >&2
    else
      printf 'could not delete %s branch %s: %s\n' "$repo" "$branch" "$(gh_said $?)" >&2
    fi
  done
}

cleanup() {
  local status=$? swept=0
  set +e


  trap 'printf "cleanup warning: line %s exited %s\n" "$LINENO" "$?" >&2' ERR

  rm -f "$secrets/agent-model-key" "$secrets/agent-key-header"
  rm -rf "$work/model-gateway-key" "$secrets/app-key" || true
  stop_tree "$watcher_pid"
  stop_tree "$relay_pid"
  retire_airlock_guard
  stop_pid "$daemon_pid"
  stop_pid "$dispatch_pid"
  stop_pid "$dispatch_github_pid"
  stop_pid "$github_listener_pid"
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
  remove_run_branches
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
    [ -z "${ok:-}" ] || echo "$proof_name e2e: FAIL (process-sweep)" >&2
    exit "$((status == 0 ? 1 : status))"
  fi
  return 0
}
trap cleanup EXIT
on_err() { printf 'FAIL %s: line %s exited %s: %s\n' "$check" "$1" "$2" "$3" >&2; }
trap 'on_err "$LINENO" "$?" "$BASH_COMMAND"' ERR
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM








write_legion_config() {
  local said line reason=
  local refusal='^legion config check: projects\[[0-9]+\]\.review_on_github: comment is refused by this release: (.+)$'
  if [ "$github_route" != proxy ]; then
    write_legion_yaml '{}'
    return
  fi
  write_legion_yaml '{review_on_github: comment}'
  said=$(timeout -k 5 60 "$work/legion" config check --config "$work/legion.yaml" 2>&1) && return
  while IFS= read -r line; do
    if [[ $line =~ $refusal ]]; then reason=${line#*comment is refused by this release: }; fi
  done <<<"$said"
  [ -n "$reason" ] || return 0
  note "the release under test refuses review_on_github: comment ($reason), so its project runs without the key; on the proxy route GitHub refuses the implement App's approval of its own pull request, so no review of this release's plans can pass here"
  write_legion_yaml '{}'
}

write_legion_yaml() {
  cat >"$work/legion.yaml" <<EOF
project: $project
port: $port_daemon
postgres_dsn: $(pg_dsn legion)
state_dir: $state
operator_token_file: $work/operator-token
omp_invocation: mise x $pin -- omp
envoy_url: http://127.0.0.1:$port_listener
envoy_token_file: $work/envoy-token
nats_urls:
  - nats://$nats_host:$port_nats
dispatch_url: http://127.0.0.1:$port_dispatch
dispatch_token_broker: true
dispatch_token_file: $work/dispatch-token
projects:
  $project: $1
gates:
  design: off
admission_cap: 6
linger_hours: $linger_hours
worker_wakes_per_minute: 0
instructions: $work/instructions.md
$(<"$work/github-apps.yaml")
EOF
  local -a pane_env=("LEGION_E2E_RUN: $(jq -n --arg value "$work" '$value')")
  pane_env+=("XDG_CONFIG_HOME: $(jq -n --arg value "$state/home/.config" '$value')")
  pane_env+=("XDG_CACHE_HOME: $(jq -n --arg value "$state/home/.cache" '$value')")
  pane_env+=("XDG_DATA_HOME: $(jq -n --arg value "$state/home/.local/share" '$value')")
  pane_env+=("XDG_STATE_HOME: $(jq -n --arg value "$state/home/.local/state" '$value')")
  [ "$github_route" != proxy ] || pane_env+=("GIT_SSL_CAINFO: $(jq -n --arg value "$airlock_bundle" '$value')")
  {
    printf 'runtime:\n  tmux:\n    pane_env:\n'
    printf '      %s\n' "${pane_env[@]}"
  } >>"$work/legion.yaml"
}

start_proof_dispatch() {
  DISPATCH_APP_CLIENT_ID=single-node-fixture DISPATCH_APP_PEM_B64="$dispatch_github_pem" DISPATCH_GITHUB_API_BASE="$dispatch_github_base" \
    start_dispatch "DISPATCH_PARENT_STATUS_RULE_PROJECTS=$project" DISPATCH_CREATE_HELD_PLAN_FIELDS=on
}




agent_descendant() {
  local shim agent
  shim=$(pane_shim "$1") || { printf '%s\n' "$shim"; return 1; }
  agent=$(launched "$shim" "$omp_exe") || { printf '%s\n' "$agent"; return 1; }
  pane_shim "$1" >/dev/null || {
    printf 'pane incarnation %s ended while its tree was read\n' "$1"
    return 1
  }
  printf '%s\n' "$agent"
}































read_proxy_transport() {
  case "${LEGION_E2E_PROXY_TRANSPORT:-airlock}" in
  airlock) ;;
  release)
    [ "$github_route" = proxy ] || fail "LEGION_E2E_PROXY_TRANSPORT=release needs the proxy route; the key route's Dispatch reads with the implement App's read release already"
    [ -z "${HTTPS_PROXY:-}${https_proxy:-}${ALL_PROXY:-}${all_proxy:-}" ] ||
      fail "LEGION_E2E_PROXY_TRANSPORT=release needs direct access to GitHub with no HTTPS proxy"
    ;;
  *) fail "LEGION_E2E_PROXY_TRANSPORT must be airlock or release" ;;
  esac
}

start_dispatch_github() {
  local port pattern='single-node Dispatch GitHub adapter on 127\.0\.0\.1:' adapter=$root/scripts/e2e/lib/single-node-dispatch-github.ts
  local -a run=("$bun_bin" "$adapter" "$repo" "${implement_app_secret}_READ" "$work/dispatch-app-public.pem")
  if [ "$github_route" = proxy ] && [ "${LEGION_E2E_PROXY_TRANSPORT:-airlock}" = airlock ]; then
    run=(agent-secrets "$app_proxy_read_profile" --target "$repo" --ttl "$(airlock_ttl)"
      --reason "$deployment_label's Dispatch reads $repo as the implement App through the airlock proxy" --
      "$bun_bin" "$adapter" --airlock "$repo" "$app_proxy_read_profile" "$work/dispatch-app-public.pem")
  fi
  dispatch_github_pem=$(openssl genpkey -quiet -algorithm RSA -pkeyopt rsa_keygen_bits:2048 | base64 -w0) ||
    fail "could not make the throwaway key of Dispatch's App"
  printf '%s' "$dispatch_github_pem" | base64 -d | openssl pkey -pubout -out "$work/dispatch-app-public.pem" ||
    fail "could not read the public half of the throwaway key of Dispatch's App"
  start_process dispatch_github "${run[@]}"
  await_start dispatch_github "$dispatch_github_pid" 60 "Dispatch's read-only GitHub adapter to report its port" \
    report_port "$evidence/logs/dispatch_github.log" "$pattern"
  port=$(report_port "$evidence/logs/dispatch_github.log" "$pattern") ||
    fail "Dispatch's read-only GitHub adapter reported no port; see $evidence/logs/dispatch_github.log"
  dispatch_github_base=http://127.0.0.1:$port
}

proof_fixture_buckets() {
  local help
  local -a flags=()
  help=$("$work/fixturebuckets" -h 2>&1) || :
  if [[ $help == *-ci-evidence* ]]; then
    flags=(-ci-evidence)
    ci_copies=on
  else
    ci_copies=
    note "the release's fixturebuckets makes no CI copy or receipt stream (-ci-evidence), so its listener copies no CI delivery to Dispatch"
  fi
  provision_fixture_buckets "$work/fixturebuckets" "nats://$nats_host:$port_nats" "$evidence/logs/fixturebuckets.log" "${flags[@]}"
}

start_github_listener() {
  if [ -n "$ci_copies" ]; then
    ENVOY_WEBHOOKS=github ENVOY_GITHUB_WEBHOOK_SECRET="$(<"$work/github-webhook-secret")" \
      ENVOY_REVIEWER_APP_ID="${review_app_id:-$implement_app_id}" ENVOY_GITHUB_CI_COPIES=on \
      start_envoy_listener github_listener "$work/github-listener"
  else
    ENVOY_WEBHOOKS=github ENVOY_GITHUB_WEBHOOK_SECRET="$(<"$work/github-webhook-secret")" \
      ENVOY_REVIEWER_APP_ID="${review_app_id:-$implement_app_id}" \
      start_envoy_listener github_listener "$work/github-listener"
  fi
  await_start github_listener "$github_listener_pid" 60 "the release's listener to report itself healthy" \
    bash -c 'curl -fsS --max-time 2 "$1/healthz" | grep -qF "\"status\":\"healthy\""' _ "http://127.0.0.1:$port_github_listener"
}

start_proof_relay() {
  set -m
  (
    status=0
    "$bun_bin" "$root/scripts/e2e/lib/github-relay.ts" --repo "$repo" --prefix "legion/$project-" \
      --listener "http://127.0.0.1:$port_github_listener" --secret-file "$work/github-webhook-secret" --log "$evidence/relay.jsonl" || status=$?
    printf 'the GitHub relay stopped (exit %s): %s\n' "$status" "$(tail -n 1 "$evidence/relay.jsonl" 2>/dev/null)" \
      >>"$evidence/pane-endpoint-violation.txt"
  ) </dev/null >>"$evidence/logs/relay.log" 2>&1 &
  relay_pid=$!
  set +m
}




dispatch_events() {
  local key=$1 after=0 page all='[]' count
  while :; do
    page=$(dispatch_get "issues/$key/events?after=$after&limit=200") || return 1
    all=$(jq -c --argjson page "$page" '. + $page' <<<"$all")
    count=$(jq 'length' <<<"$page")
    [ "$count" -ge 200 ] || break
    after=$(jq '.[-1].seq' <<<"$page")
  done
  printf '%s\n' "$all"
}



status_changes() {
  jq -c '[.[] | select(.type == "issue.closed" or (.type == "issue.updated" and ((.payload.changed // []) | index("status"))))
    | {seq, at: .created_at, status: .payload.status, actor: .actor}]'
}

daemon_actor() { printf 'legion-daemon:%s' "$project"; }

keep() {
  mkdir -p "$evidence/checks/$1"
  tee "$evidence/checks/$1/$2"
}


fact() {
  mkdir -p "$work/facts"
  if [ $# -ge 2 ]; then printf '%s\n' "$2" >"$work/facts/$1"; elif [ -f "$work/facts/$1" ]; then cat "$work/facts/$1"; fi
}


runs_of() {
  jq -c --arg task "$2" --arg role "$3" --arg kind "${4:-step}" \
    '[.tasks[] | select(.task == $task) | .steps[] | select(.role == $role and .kind == $kind)]' <<<"$1"
}

plan_workflow() {
  local answer status
  answer=$(curl -sS --max-time 20 -w '\n%{http_code}' -H "@$work/dispatch-auth-header" "$(dispatch_url)/api/v2/issues/$1/workflow") || return 1
  status=${answer##*$'\n'} answer=${answer%$'\n'*}
  if [ "$status" = 200 ]; then
    printf '%s\n' "$answer"
  elif [ "$status" = 404 ] && dispatch_get_v2 "issues/$1" >/dev/null; then
    printf '{"plan":null,"workflow_read":"absent"}\n'
  else
    printf 'GET /api/v2/issues/%s/workflow answered %s: %s\n' "$1" "$status" "$answer" >&2
    return 1
  fi
}



plan_tasks() {
  jq -c --argjson workflow "$2" '
    ($workflow.plan // null) as $plan
    | if $plan == null or $plan.artifact_id == null then
        [.tasks[] | select((.task | startswith("generated/") | not) and .document != null) | .task] as $documented
        | if $documented == [] then []
          else error("the workflow read gives no plan document, and the steps read gives a document to \($documented | tojson)") end
      else
        ($plan.tasks | if type == "array" then map(.id) else error("the workflow read gives no task list of its plan") end) as $ids
        | {artifact_id: $plan.artifact_id, version: $plan.version} as $document
        | [.tasks[] | select((.task | startswith("generated/") | not) and .document != null
            and {artifact_id: .document.artifact_id, version: .document.version} == $document)] as $held
        | if ($document.artifact_id | type) == "string" and ($ids | unique | length) == ($ids | length)
            and ($held | map(.task) | unique | length) == ($held | length) and ($held | map(.task) | sort) == ($ids | sort) then $held
          else error("the workflow read gives the plan \($document | tojson) the tasks \($ids | tojson), and the steps read gives that document to \($held | map(.task) | tojson)") end
      end' <<<"$1"
}


document_blocks() {
  local documents document answer all='[]'
  documents=$(jq -c '[.tasks[].document | select(. != null) | {artifact_id, version}] | unique | .[]' <<<"$1") || return 1
  while IFS= read -r document; do
    [ -n "$document" ] || continue
    answer=$(dispatch_get "artifacts/$(jq -r .artifact_id <<<"$document")/versions/$(jq -r .version <<<"$document")?blocks=true&task-identities=true") || return 1
    all=$(jq -c --argjson all "$all" --argjson document "$document" '
      if (.blocks | type) == "array" then $all + [$document + {blocks: [.blocks[] | {id, block_id, type, attributes}]}]
      else error("Dispatch answered no blocks of \($document)") end' <<<"$answer") || return 1
  done <<<"$documents"
  printf '%s\n' "$all"
}


merges_of() {
  local documents
  documents=$(document_blocks "$1") || return 1
  jq -c --argjson documents "$documents" '
    ([$documents[].blocks[] | select(.type == "plan_task" and (.block_id // "") != "") | {key: .block_id, value: .id}] | from_entries) as $ids
    | [.tasks[] | .task as $key | .steps[] | select(.kind == "merge" and .result == "passed")
      | (($key | capture("^generated/merger/[0-9]+/(?<serves>.+)$") | .serves) // null) as $serves
      | {task: (if $serves == null then $key else ($ids[$serves] // $key) end), key: $key, started_at, ended_at, repo, pull_request}]' <<<"$1"
}


task_pull() {
  local steps merges
  steps=$(dispatch_steps "$1") || return 1
  merges=$(merges_of "$steps") || return 1
  jq -r --arg task "$2" --arg repo "${repo:?}" --argjson merges "$merges" '
    def here: (.repo // "" | ascii_downcase) == ($repo | ascii_downcase);
    ([$merges[] | select(.task == $task and here) | .pull_request]
      + ([.tasks[] | select(.task == $task) | .steps[] | select(here) | .pull_request] | reverse))
    | map(select(. != null)) | first // empty' <<<"$steps"
}


worker_began() {
  local session file first second stamps=''
  session=$(jq -r '.session // empty' <<<"$1")
  [[ $session =~ ^[A-Za-z0-9-]+$ ]] || { printf 'the run names no session: %s\n' "$1"; return 1; }
  for file in "$profile_agent"/sessions/*/*_"$session".jsonl; do
    [ -f "$file" ] || continue
    first='' second=''
    { IFS= read -r first && IFS= read -r second; } <"$file" || :
    stamps+=$(jq -rn --arg first "$first" --arg second "$second" '
      def line: try fromjson catch null;
      def slot: type == "object" and .type == "title" and .v == 1 and (.title | type) == "string"
        and (.updatedAt | type) == "string" and (.pad | type) == "string"
        and ((has("source") | not) or .source == "auto" or .source == "user");
      ($first | line) as $line
      | if ($line | slot) then $second | line else $line end
      | select(type == "object" and .type == "session" and (.timestamp | type) == "string") | .timestamp' 2>/dev/null)$'\n'
  done
  jq -c --arg stamps "$stamps" "$jq_time"'
    [$stamps | split("\n")[] | select(. != "")] as $stamps
    | if ($stamps | length) == 0 then error("no Oh My Pi session file of session \(.session) gives when its worker began")
      else . + {began: ([.started_at, ($stamps | min_by(t))] | max_by(t))} end' <<<"$1" 2>&1
}





plan_refusal() {
  claim_session_text "$1" architect 2>/dev/null |
    jq -R -c 'fromjson? | objects | select(.type == "message" and .message.role == "toolResult") | .message.content[]? | .text? // empty | select(test("PLAN_REFUSED"))' 2>/dev/null |
    sort -u || true
}


compare_holds() {
  local status
  status=$(timeout "$gh_seconds" gh api "repos/$repo/compare/$1...$2" --jq .status) || return 1
  [ "$status" = identical ] || [ "$status" = ahead ]
}


pull() {
  timeout "$gh_seconds" gh api "repos/$repo/pulls/$1" --jq '{number, state, merged, merged_at, base: .base.ref, head: .head.ref, head_sha: .head.sha, merge_commit_sha}'
}






jq_time='def t: (capture("^(?<s>[0-9T:-]+)(?<f>\\.[0-9]+)?Z$") // error("not a time this proof reads: \(.)")) | ((.s + "Z") | fromdateiso8601) + (("0" + (.f // "")) | tonumber);'




scenario() {
  local name=$1 need status
  local -a needs=()
  shift
  while [ "$1" != -- ]; do needs+=("$1") && shift; done
  shift
  for need in "${needs[@]}"; do
    if [ "${outcome[$need]:-}" != ok ]; then
      printf 'UNKNOWN %s: it needs %s, which did not pass\n' "$name" "$need"
      outcome[$name]=unknown
      return 0
    fi
  done
  begin "$name"



  set +e
  trap - ERR
  (
    trap 'on_err "$LINENO" "$?" "$BASH_COMMAND"' ERR
    set -e
    "$@"
  )
  status=$?
  trap 'on_err "$LINENO" "$?" "$BASH_COMMAND"' ERR
  set -e
  if [ "$status" = 0 ]; then
    pass
    outcome[$name]=ok
  else
    outcome[$name]=fail
  fi


  [ ! -s "$evidence/pane-endpoint-violation.txt" ] ||
    fail "a guard ended the run: $(<"$evidence/pane-endpoint-violation.txt")"
}




rest() {
  sleep 5
  return 1
}





architect_sessions() {
  local events claims
  events=$(dispatch_events "$1") || return 1
  claims=$(claims_list) || return 1
  {
    jq -r '.[] | select(.type == "issue.claimed" and ((.payload.claim.actor.origin.session_title // "") | startswith("Legion architect"))) | .actor.id' <<<"$events"
    jq -r --arg issue "$1" '.claims[] | select(.issue == $issue and .role == "architect" and (.session // "") != "") | .session' <<<"$claims"
  } | sort -u
}





architect_live_or_rest() { architect_is_live "$1" || rest; }
architect_ready() { until_true 1800 "the live architect of $1 to register" architect_live_or_rest "$1"; }





plan_refusals() {
  local sessions events
  sessions=$(architect_sessions "$1" | jq -R . | jq -s -c .) || return 1
  events=$(dispatch_events "$1") || return 1
  jq -c --argjson sessions "$sessions" '[.[] | select(.type == "comment.created" and (.actor.id as $id | $sessions | index($id))
    and ((.payload.body // "") | test("^\\s*\\**Plan refused:"; "i"))) | {seq, at: .created_at, body: .payload.body}]' <<<"$events"
}
issue_done() { dispatch_get "issues/$1" | jq -e '.status == "done"' >/dev/null || rest; }



every_launch_endpoint_checked() {
  [ -n "$(jq -R -r 'fromjson? | objects | select(.msg == "supervise: launched") | .incarnation' "$evidence/logs/daemon.log")" ] ||
    fail "the daemon's log names no launch, so the watcher's record proves nothing"
  timeout_hook=report_unchecked_launches
  until_true 60 "every launched pane to be endpoint-checked" no_unchecked_launches
  note "$(wc -l <"$evidence/pane-endpoints-checked.txt") launched panes endpoint-checked before registration"
}



proof_prerequisites() {
  begin prerequisites
  [ "${#role_environment_dropped[@]}" = 0 ] ||
    note "the caller's environment: the run dropped ${#role_environment_dropped[@]} variables its processes would otherwise inherit: ${role_environment_dropped[*]}"
  read_role_apps
  read_proxy_transport
  command -v openssl >/dev/null || fail "openssl is required: the run makes a throwaway key for its Dispatch's GitHub App"
  model_route=${LEGION_E2E_MODEL_ROUTE:-}
  case "$model_route" in
  gateway | key-file) ;;
  *) fail "LEGION_E2E_MODEL_ROUTE must be gateway or key-file, not '$model_route'" ;;
  esac
  model_base_url=${LEGION_E2E_MODEL_BASE_URL:-}
  if [ -n "$model_base_url" ] && why=$(model_base_url_refusal "$model_base_url") && [ -n "$why" ]; then
    fail "LEGION_E2E_MODEL_BASE_URL $why: name the model endpoint's base URL, or leave it unset for Anthropic's own"
  fi
  agent_key_file=
  if [ "$model_route" = key-file ]; then
    agent_key_file=${LEGION_E2E_ANTHROPIC_KEY_FILE:-}
    [ -n "$agent_key_file" ] ||
      fail "LEGION_E2E_ANTHROPIC_KEY_FILE is unset: under LEGION_E2E_MODEL_ROUTE=key-file it names the file holding the key the Oh My Pi agents reach their model with"
    [ -f "$agent_key_file" ] && [ -r "$agent_key_file" ] ||
      fail "LEGION_E2E_ANTHROPIC_KEY_FILE names $agent_key_file, which is not a readable file"
  fi



  [ -d "$release" ] || fail "$release_variable names $release, which is no directory"
  release=$(cd "$release" && pwd -P)
  release_commit=$(git -C "$release" rev-parse --verify HEAD 2>/dev/null) ||
    fail "$release_variable names $release, which is no git checkout: make one of the release with \`git worktree add --detach <dir> <tag or commit>\`"
  [ -z "$(git -C "$release" status --porcelain --untracked-files=no)" ] ||
    fail "the release tree $release has changes to its tracked files, so a build of it is not its commit $release_commit's"
  release_tags=$(git -C "$release" tag --points-at HEAD | tr '\n' ' ')
  for file in .omp-pin scripts/e2e/lib/install-plugin-profile.sh packages/daemon/cmd/legion packages/envoy/cmd/dispatch packages/envoy/cmd/listener; do
    [ -e "$release/$file" ] || fail "the release tree $release holds no $file, which the run builds or runs"
  done
  note "the release under test: $release at $release_commit${release_tags:+ (tags ${release_tags% })}; the harness: $root at $(git -C "$root" rev-parse HEAD)"
  choose_rig_backend
  refuse_leftovers "$deployment_tag"
  for tool in go jq curl python3 tmux bun mise gh jj git; do command -v "$tool" >/dev/null || fail "$tool is required"; done
  require_postgres
  command -v agent-secrets >/dev/null || fail "agent-secrets, the secrets broker's client every role's token_command runs, is required"
  [ "$model_route" != gateway ] || command -v hawk-token >/dev/null || fail "hawk-token is required under LEGION_E2E_MODEL_ROUTE=gateway"
  if [ "$model_route" = key-file ]; then
    (umask 077 && tr -d '[:space:]' <"$agent_key_file" >"$secrets/agent-model-key")
    [ -s "$secrets/agent-model-key" ] || fail "LEGION_E2E_ANTHROPIC_KEY_FILE ($agent_key_file) holds no key"
    model_key_preflight "$model_base_url" "$secrets/agent-model-key" "$secrets/agent-key-header" "LEGION_E2E_ANTHROPIC_KEY_FILE ($agent_key_file)"
    rm -f "$secrets/agent-model-key"
    note "the Oh My Pi agents' key from $agent_key_file: ${model_base_url:-Anthropic} accepts it"
  fi
  github_apps_client_preamble=$dispatch_broker_client_preamble
  write_role_apps
  bun_bin=$(pinned_bun "the run starts this checkout's fake secrets broker, packages/dispatch/e2e/fake-broker.ts, on it") || exit 1
  read_app_logins
  realbin=$(real_bin_path "$work/realbin" gh jj tmux bun)
  route_proof_human_gh
  require_proof_human
  note_github_route
  gh_bounded repo view "$repo" --json name >/dev/null || fail "the driver's gh, the proof human's, cannot read $repo: $(gh_said $?)"


  tmux_socket="$work/tmux/tmux-$(id -u)/legion-$ptoken"
  [ "${#tmux_socket}" -le 107 ] ||
    fail "the daemon's tmux socket $tmux_socket is ${#tmux_socket} bytes, past the 107 a socket path holds: run with a shorter TMPDIR"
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
    model_args=()
    [ -z "${LEGION_E2E_MODEL:-}" ] || model_args=(--model "$LEGION_E2E_MODEL")
    key_command=$(bash "$root/scripts/e2e/lib/install-key-file-model-route.sh" --profile "$profile" --home "$omp_home" --dest "$evidence/model-gateway" \
      --key-dir "$work/model-gateway-key" --key-file "$agent_key_file" --base-url "${model_base_url:-$anthropic_base_url}" "${model_args[@]}") ||
      fail "the Oh My Pi agents' model route through the key file could not be installed (the reason is above)"
    ;;
  esac
  note "the Oh My Pi agents' model route ($model_route): keyed by $key_command$([ "$model_route" = key-file ] && printf ', from %s, calling %s' "$agent_key_file" "${model_base_url:-$anthropic_base_url}")"
  export XDG_STATE_HOME="$work/xdg"
  export TMUX_TMPDIR="$work/tmux"
  pass
}




proof_rig() {
  begin rig
  (umask 077 && head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n' >"$work/envoy-token" &&
    printf 'Authorization: Bearer %s\n' "$(cat "$work/envoy-token")" >"$work/envoy-auth-header" &&
    head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n' >"$work/dispatch-token" &&
    printf 'Authorization: Bearer %s\n' "$(cat "$work/dispatch-token")" >"$work/dispatch-auth-header" &&
    printf 'X-Dispatch-User: %s\n' "$proof_human_user" >"$work/dispatch-human-header" &&
    head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n' >"$work/operator-token")
  chmod 0600 "$work"/*token "$work"/*-header




  (cd "$release/packages/daemon" && env -u GOWORK go build -o "$work/legion" ./cmd/legion) >>"$evidence/logs/build.log" 2>&1 ||
    fail "the release's legion did not build; see $evidence/logs/build.log"
  local -a legion_bins=("$work/legion")

  if [ -d "$release/packages/daemon/cmd/legiond" ]; then
    (cd "$release/packages/daemon" && env -u GOWORK go build -o "$work/legiond" ./cmd/legiond) >>"$evidence/logs/build.log" 2>&1 ||
      fail "the release's legiond did not build; see $evidence/logs/build.log"
    legion_bins+=("$work/legiond")
  fi
  (cd "$release/packages/envoy" && env -u GOWORK go build -o "$work/github-listener" ./cmd/listener &&
    env -u GOWORK go build -tags testhooks -o "$work/envoy-dispatch" ./cmd/dispatch &&
    env -u GOWORK go build $(nats_server_stamp .) -o "$work/fixturebuckets" ./internal/testnats/cmd/fixturebuckets) >>"$evidence/logs/build.log" 2>&1 ||
    fail "the release's listener, Dispatch or fixturebuckets did not build; see $evidence/logs/build.log"
  built=$(bash "$root/scripts/e2e/lib/built-from.sh" "$release" "${legion_bins[@]}" "$work/github-listener" "$work/envoy-dispatch") ||
    fail "lib/built-from.sh could not say what the run built from $release"
  while IFS= read -r line; do note "$line"; done <<<"$built"
  printf '%s\n' "release tree: $release" "release commit: $release_commit" "release tags: ${release_tags% }" "$built" >"$evidence/release.txt"
  listener_from=$(live_rig_pinned_listener "$work" "$evidence/logs/build-listener.log") ||
    fail "the pinned Envoy listener did not build; see $evidence/logs/build-listener.log"
  note "the agents' Envoy listener: packages/envoy of $(live_rig_pin PinnedRelease) ($listener_from)"
  start_postgres
  start_nats
  note "Postgres: $rig_postgres; NATS: $rig_nats, on $nats_host:$port_nats"
  proof_fixture_buckets


  (cd "$root" && bun install --frozen-lockfile --ignore-scripts >/dev/null)
  [ "$release" = "$root" ] || (cd "$release" && bun install --frozen-lockfile --ignore-scripts >/dev/null)
  dispatch_identity_start
  dispatch_broker_start


  (umask 077 && head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n' >"$work/github-webhook-secret")
  start_listener
  start_github_listener
  start_dispatch_github




  start_dispatch
  dispatch_human POST /api/v2/projects "$(jq -cn --arg key "$project" --arg name "${proof_name^} proof $project" '{key:$key,name:$name}')" >/dev/null
  dispatch_human PATCH "/api/v2/projects/$project" "$(jq -cn --arg repo "$repo" '{default_repository:$repo}')" >/dev/null
  stop_pid "$dispatch_pid"
  start_proof_dispatch
  pin=$(<"$release/.omp-pin")
  plugin_omp=()
  [ -z "${LEGION_OMP_PATH:-}" ] || plugin_omp=(--omp-path "$LEGION_OMP_PATH")
  resolve_omp

  envoy_manifest=$(
    bash "$release/scripts/e2e/lib/install-plugin-profile.sh" --package pi-envoy --profile "$profile" --home "$omp_home" --dest "$work/pi-envoy" "${plugin_omp[@]}"
  )
  manifest=$(
    bash "$release/scripts/e2e/lib/install-plugin-profile.sh" --package pi-legion --profile "$profile" --home "$omp_home" --dest "$work/pi-legion" "${plugin_omp[@]}"
  )
  omp_exe=$(omp_program "$pin") || fail "the Oh My Pi the daemon would run for $pin is not one the kernel runs: $omp_exe"
  write_instructions
  # shellcheck disable=SC2119 # a proof on this rig gives its daemon no setting of its own
  start_daemon
  note "project $project, profile $profile, plugins $(jq -r '.name + "@" + .version' "$envoy_manifest") and $(jq -r '.name + "@" + .version' "$manifest"), NATS/Dispatch/daemon ports $port_nats/$port_dispatch/$port_daemon"
  set -m
  pane_watcher </dev/null &
  watcher_pid=$!
  set +m
  start_proof_relay
  [ "$github_route" != proxy ] || guard_airlock_grant
  pass
}



proof_verdict() {
  local name
  local -a not_passed=()
  check=verdict
  for name in "${!outcome[@]}"; do
    [ "${outcome[$name]}" = ok ] || not_passed+=("$name:${outcome[$name]}")
  done
  printf '%s\n' "${!outcome[@]}" | sort | while read -r name; do printf '%s %s\n' "$name" "${outcome[$name]}"; done >"$evidence/outcomes.txt"
  if [ "${#not_passed[@]}" != 0 ]; then
    echo "$proof_name e2e: FAIL ($(printf '%s\n' "${not_passed[@]}" | sort | tr '\n' ' ' | sed 's/ $//'))"
    exit 1
  fi
  ok=1
  echo "$proof_name e2e: PASS"
}

# tree_close_judge STATE CHANGES ROOT DAEMON HOURS judges the daemon's state STATE right after the
# root ROOT closed: its tree runs no more (treeRuns false, ROOT out of admission's trees), and it
# lingers for HOURS, the rig's linger_hours, from the last done of ROOT that the daemon's session
# DAEMON wrote in ROOT's status changes CHANGES. The daemon starts the linger when it reads that done
# back, so the linger may start up to 300 s after the done's time in Dispatch, and never before it.
# It prints why the close fails, or nothing.
tree_close_judge() {
  jq -rn --argjson state "$1" --argjson changes "$2" --arg root "$3" --arg daemon "$4" --argjson hours "$5" \
    --argjson slack 300 "$jq_time"'
    ($state.issues[$root]) as $issue
    | ([$changes[] | select(.status == "done" and .actor.id == $daemon)] | last) as $done
    | ($state.admission.trees // []) as $trees
    | if $issue == null then "the daemon'\''s state holds no record of \($root)"
      elif ($issue.treeRuns // false) or ($trees | index($root)) != null then
        "\($root)'\''s tree still runs after its done: treeRuns \($issue.treeRuns // false), admission trees \($trees | tojson)"
      elif $done == null then "\($root)'\''s status changes hold no done that the daemon (\($daemon)) wrote"
      elif ($issue.lingerUntil // null) == null then
        "the daemon'\''s record of \($root) holds no lingerUntil, though a closed root'\''s tree lingers for linger_hours (\($hours)) from its done at \($done.at)"
      elif ((($issue.lingerUntil | t) - $hours * 3600 - ($done.at | t)) * 1000000 | round) as $gap | $gap < 0 or $gap > $slack * 1000000 then
        "\($root)'\''s tree lingers until \($issue.lingerUntil), which is not \($hours) hours (linger_hours) from its done at \($done.at), up to \($slack) s later"
      else empty end'
}
