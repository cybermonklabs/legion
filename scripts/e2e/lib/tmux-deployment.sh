# shellcheck shell=bash disable=SC2154,SC2034 # the variables named below are the caller's to set or read

case ${BASH_SOURCE[0]} in */*) tmux_deployment_dir=${BASH_SOURCE[0]%/*} ;; *) tmux_deployment_dir=. ;; esac
# shellcheck source-path=SCRIPTDIR source=rig-services.sh
. "$tmux_deployment_dir/rig-services.sh"
unset tmux_deployment_dir

drop_role_environment() {
  local name role=${LEGION_ROLE+set}
  role_environment_dropped=()
  for name in $(compgen -e); do
    case $name in
      LEGION_E2E_* | LEGION_OMP_PATH) ;;
      PI_* | OMP_* | OMPCODE | NATS_*) role_environment_dropped+=("$name") ;;
      ENVOY_* | DISPATCH_* | LEGION_*) [ -z "$role" ] || role_environment_dropped+=("$name") ;;
      GH_CONFIG_DIR | GH_TOKEN | GH_HOST | GIT_CONFIG_COUNT | GIT_CONFIG_KEY_* | GIT_CONFIG_VALUE_*) [ -z "$role" ] || role_environment_dropped+=("$name") ;;
    esac
  done
  [ "${#role_environment_dropped[@]}" = 0 ] || unset "${role_environment_dropped[@]}"
}

require_postgres() {
  local LC_ALL=C
  # Each reader of the DSN decodes its query differently, and legion-testpg decodes %2F alone, so no
  # encoding of another character reaches all of them.
  [[ $work =~ ^/[A-Za-z0-9/._-]+$ ]] ||
    fail "the run's directory $work cannot be part of a PostgreSQL URL: set TMPDIR to an absolute path of letters, digits, / . _ and - alone"
  command -v psql >/dev/null || fail "psql is required: it creates the dispatch database on the run's cluster and reads the daemon's database there"
  "$root/packages/daemon/docker/legion-testpg" check >/dev/null ||
    fail "legion-testpg check found no PostgreSQL to start the run's private cluster with (above): a Legion pod has one under /usr/lib/postgresql; elsewhere, set PGBIN to a PostgreSQL 18 bin directory with pgvector and pg_textsearch, such as the directory of the Bazel-fetched //bazel/postgres:bin_postgres"
}

# legion-testpg checks no password, so over TCP any account of the machine could write the databases
# a run's verdict is read from. The cluster listens on a socket alone, in a directory only this user
# can enter: legion-testpg would make that directory with the caller's umask.
start_postgres() {
  testpg_dir=$work/testpg
  mkdir -m 0700 "$testpg_dir" || fail "could not make $testpg_dir for the run's Postgres"
  pg_url="postgres://${deployment_tag//-/_}@"
  pg_query="host=$testpg_dir/sockets&port=5432"
  # shellcheck disable=SC2094 # legion-testpg writes this log in place; nothing here reads it
  LEGION_TESTPG_DIR="$testpg_dir" LEGION_TESTPG_LOG="$evidence/logs/postgres.log" LEGION_TEST_PG_DSN="$(pg_dsn legion)" \
    "$root/packages/daemon/docker/legion-testpg" ensure >>"$evidence/logs/postgres.log" 2>&1 ||
    fail "legion-testpg could not serve the run's Postgres from $testpg_dir; see $evidence/logs/postgres.log"
  psql -X -w -tAq "$(pg_dsn legion)" -c 'create database dispatch' >>"$evidence/logs/postgres.log" 2>&1 ||
    fail "could not create the dispatch database on the run's cluster; see $evidence/logs/postgres.log"
  rig_postgres="legion-testpg's cluster as ${deployment_tag//-/_}, on the socket in $testpg_dir/sockets alone"
}

start_nats() {
  local nats_version
  claim_nats_host "$work" || fail "no loopback address could be claimed for NATS (above)"
  nats_version=$(GOWORK=off go -C "$root/packages/envoy" list -m -f '{{.Version}}' github.com/nats-io/nats-server/v2) ||
    fail "go list could not read the nats-server version packages/envoy/go.mod pins"
  [ -n "$nats_version" ] || fail "go list read no nats-server version from packages/envoy/go.mod"
  build_nats_server "$root/packages/envoy" "$nats_version" "$work/nats-server" ||
    fail "nats-server $nats_version, the version packages/envoy pins, did not build (above)"
  mkdir -p "$work/nats-store"
  start_process nats "$work/nats-server" -js -a "$nats_host" -p -1 -sd "$work/nats-store"
  await_start nats "$nats_pid" 60 "NATS (nats-server $nats_version) to be ready" grep -q 'Server is ready' "$evidence/logs/nats.log"
  port_nats=$(report_port "$evidence/logs/nats.log" 'Listening for client connections on [^ ]*:') ||
    fail "the nats-server logged no client port; see $evidence/logs/nats.log"
  rig_nats="nats-server $nats_version, the version packages/envoy pins"
}

stop_rig_services() {
  if [ -n "$testpg_dir" ]; then
    LEGION_TESTPG_DIR="$testpg_dir" "$root/packages/daemon/docker/legion-testpg" stop >>"$evidence/logs/postgres.log" 2>&1 ||
      printf "legion-testpg could not stop the run's Postgres in %s; see %s\n" "$testpg_dir" "$evidence/logs/postgres.log" >&2
  fi
  stop_tree "$nats_pid" || true
}

resolve_omp() {
  local version
  if [ -n "${LEGION_OMP_PATH:-}" ]; then
    version=$("$LEGION_OMP_PATH" --version) || fail "LEGION_OMP_PATH=$LEGION_OMP_PATH: its --version failed"
    note "Oh My Pi: LEGION_OMP_PATH=$LEGION_OMP_PATH (${version%%$'\n'*}), in place of $pin, which the run does not install"
    return 0
  fi
  mise where "$pin" >/dev/null 2>&1 || mise install "$pin" >&2
}

single_quoted() { local q="'"; printf "'%s'" "${1//$q/$q\\$q$q}"; }

route_proof_human_gh() {
  local name=${LEGION_E2E_PROOF_HUMAN_SECRET:-} dir=$work/proof-human agent_secrets real_gh reason run_gh
  [ -n "$name" ] || return 0
  [[ $name =~ ^[A-Za-z_][A-Za-z0-9_]{0,63}$ ]] ||
    fail "LEGION_E2E_PROOF_HUMAN_SECRET is no broker proxy profile name (its value is not printed): name one of letters, digits and underscores, at most 64, not beginning with a digit"
  agent_secrets=$(command -v agent-secrets) ||
    fail "LEGION_E2E_PROOF_HUMAN_SECRET is set, and agent-secrets, the secrets broker's client the driver's gh runs under, is not on PATH"
  real_gh=$(first_native gh) || fail "LEGION_E2E_PROOF_HUMAN_SECRET is set, and the driver's gh has no real gh to run: $real_gh"
  [[ $real_gh != *"'"* ]] || fail "the real gh $real_gh has a single quote in its path, which the driver's gh does not take"
  reason="${role_issue:+$role_issue: }$deployment_label acts as its proof human $proof_human_login on $repo"
  run_gh="GH_CONFIG_DIR=$(single_quoted "$dir/gh-config") GH_TOKEN=\"\$$name\" exec $(single_quoted "$real_gh") \"\$@\""
  (umask 077 && mkdir -p "$dir/bin" "$dir/gh-config")
  printf '#!/bin/sh\nexec %s %s --target %s --ttl 2h --reason %s -- sh -c %s sh "$@"\n' "$(single_quoted "$agent_secrets")" \
    "$(single_quoted "$name")" "$(single_quoted "$repo")" "$(single_quoted "$reason")" "$(single_quoted "$run_gh")" >"$dir/bin/gh"
  chmod 0700 "$dir" "$dir/bin" "$dir/gh-config" "$dir/bin/gh"
  proof_human_bin=$dir/bin
  PATH=$proof_human_bin:$PATH
  note "the driver's gh acts through the broker proxy profile $name (LEGION_E2E_PROOF_HUMAN_SECRET), narrowed to $repo, and runs the real gh $real_gh: $proof_human_bin/gh, on the driver's PATH alone"
}

read_role_apps() {
  local name
  if [ -n "${LEGION_E2E_REVIEW_APP_KEY_COMMAND+set}" ]; then
    github_route=key
    require_app_inputs implement review
    return 0
  fi
  github_route=proxy
  for name in LEGION_E2E_REVIEW_APP_ID LEGION_E2E_IMPLEMENT_APP_SECRET LEGION_E2E_REVIEW_APP_SECRET; do
    [ -z "${!name+set}" ] ||
      fail "$name is set, and with no LEGION_E2E_REVIEW_APP_KEY_COMMAND the run takes the proxy route, where both roles act as the implement App through the broker profiles $app_proxy_write_profile and $app_proxy_read_profile and nothing reads $name: unset it, or give the key command for the key route (its value is not printed)"
  done
  require_app_inputs implement
}

write_role_apps() {
  case $github_route in
    key) write_github_apps --key-dir "$secrets/app-key" implement review ;;
    proxy) write_github_apps --proxy "$repo" implement review ;;
    *) fail "write_role_apps: read_role_apps has chosen no GitHub route" ;;
  esac
}

note_github_route() {
  local roles human="through the operator's own session's gh"
  [ -z "$proof_human_bin" ] ||
    human="through the broker proxy profile $LEGION_E2E_PROOF_HUMAN_SECRET (LEGION_E2E_PROOF_HUMAN_SECRET), narrowed to $repo"
  case $github_route in
    proxy) roles="the implement and the review role both act as $implement_app_login (app id $implement_app_id) through the secrets broker's airlock proxy, a write with the placeholder of the profile $app_proxy_write_profile and a read-only request with that of $app_proxy_read_profile, each narrowed to $repo" ;;
    *) roles="the implement role acts as $implement_app_login (app id $implement_app_id) through the broker's release of its github-app secret $implement_app_secret (${implement_app_secret}_READ for a read-only request), the review role as $review_app_login (app id $review_app_id) through its private key from LEGION_E2E_REVIEW_APP_KEY_COMMAND" ;;
  esac
  note "GitHub, on the $github_route route: $roles; the proof human $proof_human acts $human"
}

make_state_dir() {
  (umask 077 && mkdir -p "$state" "$secrets/daemon")
  chmod 0700 "$state"
  ln -s "$secrets/daemon" "$state/secrets"
}

start_listener() {
  local token
  token=$(cat "$work/envoy-token")
  ENVOY_API_TOKEN="$token" ENVOY_LISTEN_HOST=127.0.0.1 \
    ENVOY_MACHINE_ID="$deployment_tag-$$" NATS_URLS="nats://$nats_host:$port_nats" \
    start_held listener port_listener ENVOY_LISTEN_FD --env 'PORT={port}' -- \
    env -u NATS_NKEY_SEED -u NATS_NKEY_SEED_FILE -u GH_PUBLIC_REPO_PAT -u SAMI_GH_PUBLIC_REPO_PAT "${app_key_unsets[@]}" \
    PATH="$rig_path" "${dispatch_identity_listener_env[@]}" "$work/envoy-listener"
  await_start listener "$listener_pid" 60 "the Envoy listener to answer /v1/sessions" \
    curl -fsS -H "@$work/envoy-auth-header" "http://127.0.0.1:$port_listener/v1/sessions"
}

start_dispatch() {
  listener_host=127.0.0.1 start_scratch_dispatch "$work/envoy-dispatch" "$@"
}

start_daemon() {
  local -a daemon=(env "${dispatch_broker_daemon_env[@]}" "$work/legion" start --config "$work/legion.yaml")
  keep_port daemon_keeper port_daemon
  write_legion_config
  if [ "$github_route" = proxy ]; then
    # shellcheck disable=SC2016 # the expansions are the sh's own, inside the proxy run
    daemon=(agent-secrets "$app_proxy_write_profile" --target "$repo" --ttl "$((21599 - $(date +%s) / 3600 % 8))s"
      --reason "${role_issue:+$role_issue: }$deployment_label runs its Legion daemon as the implement App on $repo through the airlock proxy" --
      sh -c '[ -n "${GIT_SSL_CAINFO-}" ] || { echo "the airlock run gave the daemon no GIT_SSL_CAINFO to copy to $1" >&2; exit 1; }
grant=${GIT_SSL_CAINFO%/*} && grant=${grant##*/} && printf "%s\n" "${grant%.*}" >"$2" &&
cp -- "$GIT_SSL_CAINFO" "$1" && shift 2 && exec "$@"' sh "$airlock_bundle" "$work/airlock-grant" "${daemon[@]}")
  fi
  start_kept daemon daemon_keeper LEGION_LISTEN_FD -- \
    env -u NATS_NKEY_SEED -u NATS_NKEY_SEED_FILE -u NATS_DAEMON_NKEY_SEED -u NATS_DAEMON_NKEY_SEED_FILE \
    -u GH_PUBLIC_REPO_PAT -u SAMI_GH_PUBLIC_REPO_PAT "${app_key_unsets[@]}" -u ANTHROPIC_API_KEY \
    HOME="$omp_home" OMP_PROFILE="$profile" PATH="$(legion_path "$state" "$realbin:$rig_path")" \
    LEGION_BUN_PATH="$realbin/bun" "$@" \
    "${daemon[@]}"
  await_start daemon "$daemon_pid" 180 "the Go daemon to answer /healthz" \
    curl -fsS --max-time 5 "http://127.0.0.1:$port_daemon/healthz"
}

airlock_grant_end() {
  local grant ends
  grant=$(<"$work/airlock-grant") || { echo "the daemon's airlock run wrote no grant to $work/airlock-grant"; return 1; }
  [[ $grant =~ ^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$ ]] ||
    { echo "the daemon's airlock run's bundle directory names no grant id ($grant)"; return 1; }
  ends=$(agent-secrets self --json | jq -er --arg grant "$grant" '.grants[] | select(.grant_id == $grant) | .expires_at') ||
    { echo "the daemon's airlock grant $grant is not among this session's live grants (agent-secrets self)"; return 1; }
  date -d "$ends" +%s || { echo "the daemon's airlock grant $grant ends at $ends, which date cannot read"; return 1; }
}

claim_session_file() {
  "$work/legion" claims list --json --config "$work/legion.yaml" --operator-token-file "$work/operator-token" |
    jq -er --arg issue "$1" --arg role "$2" \
      '[.claims[] | select(.issue == $issue and .role == $role and .sessionFile != null and .sessionFile != "")] | last | .sessionFile'
}
claim_session_text() {
  local f
  f=$(claim_session_file "$1" "$2") || return 1
  cat -- "$f"
}
workspace_jj() {
  local issue=$1
  shift
  jj -R "$state/workspaces/$repo/${issue,,}" "$@"
}

read_environ() {
  local -n _env=$2
  local entry
  local -a entries
  if ! { mapfile -d '' -t entries <"/proc/$1/environ"; } 2>/dev/null; then
    printf 'its environment could not be read (/proc/%s/environ)\n' "$1"
    return 1
  fi
  if [ "${#entries[@]}" = 0 ]; then
    printf 'its environment is empty (/proc/%s/environ): it has exited\n' "$1"
    return 1
  fi
  for entry in "${entries[@]}"; do
    [ -n "${_env[${entry%%=*}]+set}" ] || _env[${entry%%=*}]=${entry#*=}
  done
}
pane_shim() {
  local pid legion seen
  local -a args=()
  pid=$(incarnation_pid "$1") || {
    printf 'pane incarnation %s is no longer the process the claim recorded\n' "$1"
    return 1
  }
  legion=$(native_program "$work/legion") || {
    printf '%s\n' "$legion"
    return 1
  }
  seen=$(readlink "/proc/$pid/exe" 2>/dev/null || :)
  if [ "$seen" != "$legion" ] || ! process_args "$pid" args || [ "${args[1]-}" != worker-shim ]; then
    printf 'pane incarnation %s runs %s with first argument %s, not the run'\''s %s worker-shim\n' \
      "$1" "${seen:-nothing}" "${args[1]-none}" "$legion"
    return 1
  fi
  incarnation_pid "$1" || {
    printf 'pane incarnation %s ended while what it runs was read\n' "$1"
    return 1
  }
}
claim_incarnation() {
  local inc
  inc=$(daemon_state | jq -er --arg issue "$1" --arg role "$2" \
    '(if $role == "architect" then .issues[$issue].architect else .issues[$issue].workers[$role].claim end).locator.incarnation') || return 1
  incarnation_pid "$inc" >/dev/null || return 1
  printf '%s\n' "$inc"
}
endpoint_mismatch() {
  local agent=$1 name want
  local -A env=()
  read_environ "$agent" env || return 2
  for name in DISPATCH_URL ENVOY_URL ENVOY_NATS_URL; do
    case "$name" in
      DISPATCH_URL) want="http://127.0.0.1:$port_dispatch" ;;
      ENVOY_URL) want="http://127.0.0.1:$port_listener" ;;
      ENVOY_NATS_URL) want="nats://$nats_host:$port_nats" ;;
    esac
    if [ -z "${env[$name]+set}" ] || [ "${env[$name]}" != "$want" ]; then
      printf '%s=%s, want %s\n' "$name" "${env[$name]-<unset>}" "$want"
      return 0
    fi
  done
  want="$state/secrets/dispatch-token"
  if [ -n "${env[DISPATCH_TOKEN_FILE]+set}" ] && [ "${env[DISPATCH_TOKEN_FILE]}" != "$want" ]; then
    printf 'DISPATCH_TOKEN_FILE=%s, want %s\n' "${env[DISPATCH_TOKEN_FILE]}" "$want"
    return 0
  fi
  case "${env[DISPATCH_TOKEN_BROKER]-}" in
    1)
      if [ -z "${dispatch_broker_url-}" ] || [ "${env[AGENT_SECRETS_URL]-<unset>}" != "$dispatch_broker_url" ]; then
        printf 'DISPATCH_TOKEN_BROKER=1 with AGENT_SECRETS_URL=%s, want the run'\''s secrets broker %s\n' \
          "${env[AGENT_SECRETS_URL]-<unset>}" "${dispatch_broker_url:-<none started>}"
        return 0
      fi
      if [ "${env[AGENT_SECRETS_MACHINE_IDENTITY]-<unset>}" != pane ]; then
        printf 'DISPATCH_TOKEN_BROKER=1 with AGENT_SECRETS_MACHINE_IDENTITY=%s, want pane\n' \
          "${env[AGENT_SECRETS_MACHINE_IDENTITY]-<unset>}"
        return 0
      fi
      ;;
    '')
      if [ -z "${env[DISPATCH_TOKEN_FILE]+set}" ]; then
        printf 'DISPATCH_TOKEN_FILE=<unset> and DISPATCH_TOKEN_BROKER=<unset>, want %s or the run'\''s secrets broker\n' "$want"
        return 0
      fi
      if [ "${env[AGENT_SECRETS_MACHINE_IDENTITY]-}" = token-file ]; then
        printf 'AGENT_SECRETS_MACHINE_IDENTITY=token-file, want the bearer in %s\n' "$want"
        return 0
      fi
      ;;
    *)
      printf 'DISPATCH_TOKEN_BROKER=%s, want 1 or unset\n' "${env[DISPATCH_TOKEN_BROKER]}"
      return 0
      ;;
  esac
  for name in DISPATCH_TOKEN DISPATCH_TOKEN_BROKER_READ DISPATCH_BROKER_TOKEN_FILE DISPATCH_BROKER_DPOP_KEY_FILE \
    ANTHROPIC_API_KEY ANTHROPIC_AUTH_TOKEN ANTHROPIC_OAUTH_TOKEN ANTHROPIC_FOUNDRY_API_KEY CLAUDE_CODE_OAUTH_TOKEN; do
    if [ -n "${env[$name]+set}" ]; then
      printf '%s set, want unset\n' "$name"
      return 0
    fi
  done
  return 1
}
pane_agent_read() {
  pane_agent=$(agent_descendant "$1") && return 0
  printf '%s pane %s: %s\n' "$(date -u +%FT%T.%3NZ)" "$1" "$pane_agent" >>"$evidence/agent-reads-refused.txt"
  return 1
}
report_agent_reads_refused() {
  note "the last reads of the pane's agent that found none: $(tail -n 3 "$evidence/agent-reads-refused.txt" 2>/dev/null | tr '\n' ';')"
}
assert_claim_endpoints() {
  local issue=$1 role=$2 inc agent found status=0 hook
  inc=$(claim_incarnation "$issue" "$role") || fail "$role pane on $issue has no live process locator"
  if ! pane_agent_read "$inc"; then
    hook=$timeout_hook
    timeout_hook=report_agent_reads_refused
    until_true 30 "the agent process of the $role pane on $issue (incarnation $inc), which a read of its tree did not find" pane_agent_read "$inc"
    timeout_hook=$hook
  fi
  agent=$pane_agent
  found=$(endpoint_mismatch "$agent") || status=$?
  case $status in
    0) fail "ABORT: $role pane on $issue (agent pid $agent) has $found" ;;
    2) fail "$role pane on $issue (agent pid $agent) was not checked: $found" ;;
  esac
}
pane_watcher() {
  local claims inc issue role agent found status
  trap - EXIT ERR
  set +e
  while kill -0 "$$" 2>/dev/null; do
    if claims=$("$work/legion" claims list --json --config "$work/legion.yaml" --operator-token-file "$work/operator-token" 2>/dev/null); then
      while IFS=$'\t' read -r inc issue role; do
        grep -qF "$inc " "$evidence/pane-endpoints-checked.txt" 2>/dev/null && continue
        agent=$(agent_descendant "$inc") || continue
        found=$(endpoint_mismatch "$agent")
        status=$?
        case $status in
          0)
            printf '%s pane on %s (incarnation %s, agent pid %s) has %s\n' "$role" "$issue" "$inc" "$agent" "$found" \
              >"$evidence/pane-endpoint-violation.txt"
            TMUX_TMPDIR="$work/tmux" tmux -L "legion-$ptoken" kill-server >/dev/null 2>&1 || true
            return 0
            ;;
          1)
            printf '%s %s %s %s %s\n' "$inc" "$issue" "$role" "$agent" "$(date -u +%FT%T.%3NZ)" >>"$evidence/pane-endpoints-checked.txt"
            ;;
          *)
            grep -qF "$inc " "$evidence/pane-endpoints-unchecked.txt" 2>/dev/null ||
              printf '%s %s %s %s %s not checked: %s\n' "$inc" "$issue" "$role" "$agent" "$(date -u +%FT%T.%3NZ)" "$found" \
                >>"$evidence/pane-endpoints-unchecked.txt"
            ;;
        esac
      done < <(jq -r '.claims[] | select(.locator != null) | [.locator.incarnation, .issue, .role] | @tsv' <<<"$claims")
    fi
    sleep 0.2
  done
}
unchecked_launches() {
  local inc
  for inc in $(jq -R -r 'fromjson? | objects | select(.msg == "supervise: launched") | .incarnation' "$evidence/logs/daemon.log"); do
    grep -qF "$inc " "$evidence/pane-endpoints-checked.txt" || printf '%s\n' "$inc"
  done
}
no_unchecked_launches() { [ -z "$(unchecked_launches)" ]; }
report_unchecked_launches() {
  local inc why
  for inc in $(unchecked_launches); do
    why=$(grep -m1 -F "$inc " "$evidence/pane-endpoints-unchecked.txt" 2>/dev/null) || why=
    note "incarnation $inc was never endpoint-checked${why:+: ${why#*not checked: }}"
  done
}

