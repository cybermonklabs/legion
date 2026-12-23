# shellcheck shell=bash disable=SC2154,SC2034 # the variables named below are the caller's to set or read
# The scratch Legion deployment a stage proof on tmux runs its daemon in, which claude-backend-tmux.sh
# and multi-task-release.sh share: its Postgres and NATS, the Oh My Pi its panes run, the proof
# human's gh, Legion's role Apps on the key route or the proxy route, the listener and Dispatch, the
# runtime seam lib/workflow.sh reads a pane through, and the watcher that checks every pane's
# endpoints before it registers.
#
# Sourced, never run, first thing, so drop_role_environment can run before anything else: the file
# defines functions alone. They call lib/rig.sh, lib/process-tree.sh (through lib/rig.sh),
# lib/dispatch-identity.sh, lib/dispatch-broker.sh, lib/workflow.sh (which sources
# lib/github-apps.sh), packages/envoy/scripts/lib/nats-host.sh and lib/nats-server.sh, which the
# caller sources before it calls them. The caller sets
#   root, work, evidence, state, repo, ptoken, pin
#   deployment_tag    the run's name in its scratch names: the Postgres user (with `_` for `-`) and
#                     the listener's machine id
#   deployment_label  what the run is, in the reason each broker grant of the proof human names
#   role_issue        the Legion issue a role runs the script for, read before drop_role_environment
#                     drops LEGION_ISSUE, or empty
#   pg_container, nats_container   the container names, used where docker is on PATH
#   rig_path          the PATH the services and the daemon are given (route_proof_human_gh)
#   timeout_hook      lib/rig.sh's hook, which assert_claim_endpoints sets around its wait
# and reads these, which the functions here set: pg_url, port_pg, testpg_dir, rig_postgres,
# port_nats, nats_pid, rig_nats, proof_human_bin, github_route, port_listener, listener_pid,
# port_dispatch, dispatch_pid, dispatch_base, and omp_exe, which the caller sets once the plugins are
# installed. The caller defines note and fail, and agent_descendant INCARNATION, the pane's agent,
# which pane_watcher and assert_claim_endpoints read (an Oh My Pi pane's is
# `launched "$shim" "$omp_exe"` below the shim pane_shim names).

# ---- the caller's own environment, which no process of the run inherits ------------------------
# drop_role_environment takes out of this shell, before anything else runs, what of its caller's own
# environment every process the run starts would otherwise inherit, the daemon and its panes among
# them. In every run it drops the caller's Oh My Pi session and profile (PI_*, OMP_*, OMPCODE) and its
# NATS settings (NATS_*). An operator's own session carries its session file (PI_SESSION_FILE), its
# config overlays (PI_CONFIG_FILES) and its session id, which a pane would take for its own, and
# NATS_AUTH=broker, with which a pane's plugin asks the secrets broker for a NATS credential its
# machine identity cannot prove, and exits at its claim's boot; the run gives the daemon, the
# listener and the panes its own NATS. When LEGION_ROLE says
# the script runs inside a role's process, as in an issue pod, it also drops the role's production
# Envoy and Dispatch (ENVOY_*, DISPATCH_*); its GitHub routing (GH_CONFIG_DIR, GH_TOKEN, GH_HOST, and
# GIT_CONFIG_COUNT with its GIT_CONFIG_KEY_<n> and GIT_CONFIG_VALUE_<n>), whose credential helper
# hands out the role's own App tokens; and its Legion role (LEGION_*), all but the run's own inputs
# (LEGION_E2E_*, LEGION_OMP_PATH). A role's Oh My Pi session store (OMP_SESSION_SQL_DSN_FILE) holds
# every agent's conversation of the deployment and its agent directory (PI_CODING_AGENT_DIR) is the
# role's live one. Everything else stays: HOME, PATH, TMPDIR, the XDG and mise directories, the
# secrets broker's client (AGENT_SECRETS_*), which the run's agent-secrets calls need, proxies and CA
# files, and the Go and Bun caches; and with LEGION_ROLE unset, as in an operator's own session on a
# devbox, its GitHub routing, since the devbox's proof human is that session's gh
# (require_proof_human), and its Envoy and Dispatch variables: on the proxy route the daemon's token
# command's nested agent-secrets run trades in the broker session they name, the same as the
# daemon's own proxy run, and without them the airlock swaps no placeholder of the nested run, so
# every git fetch of the daemon's is refused. The daemon gives no pane
# another agent's session variables, and the watcher holds every pane's Dispatch and listener to the
# rig. role_environment_dropped holds the names it dropped, which prerequisites notes, never their
# values; the names are read from the exported environment, so a variable a later release adds goes
# too.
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

# ---- the rig's Postgres and NATS, and the Oh My Pi it runs ---------------------------------------
# start_postgres and start_nats start the rig's Postgres and NATS and stop_rig_services stops them
# (lib/workflow.sh's db_value reads the daemon's database); each picks its way by whether docker is
# on PATH. With docker they are containers. With none, as in a Legion issue pod, Postgres is a
# private cluster of the pod's legion-testpg in $work and NATS the nats-server packages/envoy pins.
# Either way start_postgres sets pg_url, from which write_legion_config and start_dispatch build
# their DSNs.
start_postgres() {
  if command -v docker >/dev/null; then
    # The password reaches the container through a file of the run's own that only its user reads
    # (--env-file), not through docker's arguments, which every user of the machine can read until
    # the container starts.
    (umask 077 && printf 'POSTGRES_USER=legion\nPOSTGRES_PASSWORD=%s\nPOSTGRES_DB=dispatch\n' "$(cat "$work/postgres-password")" >"$work/postgres.env")
    docker run -d --name "$pg_container" --cpus 2 --memory 2g --mount type=tmpfs,destination=/var/lib/postgresql \
      --env-file "$work/postgres.env" \
      -p "127.0.0.1::5432" ghcr.io/cybermonklabs/legion/ci@sha256:6f31c588b6e2967c443496f3f42d1dbdf62404963e0749e0bf52a12afc88b8c6 -c pg_textsearch.compress_segments=off >/dev/null
    port_pg=$(docker port "$pg_container" 5432/tcp | sed -n '1s/.*://p')
    [ -n "$port_pg" ] || fail "docker assigned Postgres no host port"
    until_true 60 "Postgres to accept TCP connections" docker exec "$pg_container" pg_isready -h 127.0.0.1 -p 5432 -U legion -d dispatch
    docker exec "$pg_container" createdb -U legion legion
    pg_url="postgres://legion:$(cat "$work/postgres-password")@127.0.0.1:$port_pg"
    rig_postgres="container $pg_container"
    return 0
  fi
  # legion-testpg serves exactly the port its DSN names and takes no socket the run could hold, so
  # this port alone is picked free and let go of (lib/rig.sh's start_held says why every other one is
  # held), right before the server binds it. The cluster's superuser is the OS user, which its
  # pg_hba.conf rejects over TCP, so the DSN names a user of its own; and it carries no password,
  # since legion-testpg refuses a DSN with one. The data directory is the run's, never the pod's
  # (the default with LEGION_TESTPG_DIR unset), so the teardown stops this cluster and no other.
  testpg_dir=$work/testpg
  port_pg=$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])') ||
    fail "python3 could not pick a loopback port for legion-testpg's cluster"
  pg_url="postgres://${deployment_tag//-/_}@127.0.0.1:$port_pg"
  # shellcheck disable=SC2094 # legion-testpg writes this log in place; nothing here reads it
  LEGION_TESTPG_DIR="$testpg_dir" LEGION_TESTPG_LOG="$evidence/logs/postgres.log" LEGION_TEST_PG_DSN="$pg_url/legion?sslmode=disable" \
    legion-testpg ensure >>"$evidence/logs/postgres.log" 2>&1 ||
    fail "legion-testpg could not serve the run's Postgres from $testpg_dir; see $evidence/logs/postgres.log"
  psql -X -w -tAq "$pg_url/legion?sslmode=disable" -c 'create database dispatch' >>"$evidence/logs/postgres.log" 2>&1 ||
    fail "could not create the dispatch database on legion-testpg's cluster; see $evidence/logs/postgres.log"
  rig_postgres="legion-testpg's cluster in $testpg_dir as ${deployment_tag//-/_}"
}

start_nats() {
  local nats_version
  claim_nats_host "$work" || fail "no loopback address could be claimed for NATS (above)"
  if command -v docker >/dev/null; then
    # shellcheck source-path=SCRIPTDIR source=nats-image.sh
    . "$root/scripts/e2e/lib/nats-image.sh"
    docker run -d --name "$nats_container" --cpus 1 --memory 512m -p "$nats_host::4222" "$nats_image" -js >/dev/null
    port_nats=$(docker port "$nats_container" 4222/tcp | sed -n '1s/.*://p')
    [ -n "$port_nats" ] || fail "docker assigned NATS no host port"
    until_true 60 "NATS to be ready" sh -c "docker logs '$nats_container' 2>&1 | grep -q 'Server is ready'"
    rig_nats="container $nats_container ($nats_image)"
    return 0
  fi
  # The release packages/envoy/go.mod pins, which Envoy and Dispatch are built and tested against
  # and which lib/nats-image.sh's image carries, built into $work. Its port is the kernel's
  # own pick (-p -1), read back from the line the server logs once it listens (lib/rig.sh's
  # report_port).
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
  if command -v docker >/dev/null; then
    docker rm -f -v "$pg_container" "$nats_container" >/dev/null 2>&1 || true
    return 0
  fi
  # Only with the run's own directory named: with LEGION_TESTPG_DIR unset, legion-testpg stops the
  # pod's own server. The stop is pg_ctl's fast one, waited for.
  if [ -n "$testpg_dir" ]; then
    LEGION_TESTPG_DIR="$testpg_dir" legion-testpg stop >>"$evidence/logs/postgres.log" 2>&1 ||
      printf "legion-testpg could not stop the run's Postgres in %s; see %s\n" "$testpg_dir" "$evidence/logs/postgres.log" >&2
  fi
  stop_tree "$nats_pid" || true
}

# resolve_omp readies the Oh My Pi every Oh My Pi pane runs. The daemon starts from this shell's
# environment, where a set LEGION_OMP_PATH outranks legion.yaml's `mise x $pin -- omp`
# (ResolveInvocation, packages/daemon/internal/omplaunch), so with it set the run installs nothing
# and notes that binary and the first line of its --version: a Legion issue pod sets it to the
# pod's own Oh My Pi and has no build of $pin installed, so an install there downloads a second
# copy no pane runs, or fails the run where the download does. With it unset or empty, mise
# installs $pin's build when it has none.
resolve_omp() {
  local version
  if [ -n "${LEGION_OMP_PATH:-}" ]; then
    version=$("$LEGION_OMP_PATH" --version) || fail "LEGION_OMP_PATH=$LEGION_OMP_PATH: its --version failed"
    note "Oh My Pi: LEGION_OMP_PATH=$LEGION_OMP_PATH (${version%%$'\n'*}), in place of $pin, which the run does not install"
    return 0
  fi
  mise where "$pin" >/dev/null 2>&1 || mise install "$pin" >&2
}

# ---- the proof human's gh ------------------------------------------------------------------------
# single_quoted VALUE prints VALUE as one single-quoted word of a POSIX shell, each ' in it as '\''.
single_quoted() { local q="'"; printf "'%s'" "${1//$q/$q\\$q$q}"; }

# route_proof_human_gh makes the driver's own gh the proof human where the caller's is not, as in a
# Legion issue pod: there gh acts as the pod's own role App, and no operator session routes it to
# the proof human's App. LEGION_E2E_PROOF_HUMAN_SECRET names a broker proxy profile of that App,
# for agent-secrets' `NAME --target owner/repo -- command` form: agent-secrets puts a placeholder,
# never a token, in the variable named NAME and points its command's HTTPS_PROXY and CA variables at
# the broker's proxy, which puts the App's token in place of the placeholder on calls for $repo
# alone. The function writes a 0700 directory under $work holding an executable gh that runs the
# real gh (first_native, past a pod's /opt/legion/bin/gh, a wrapper script that refuses GH_TOKEN)
# under that form, with GH_TOKEN the placeholder and a 0700 GH_CONFIG_DIR of its own under $work,
# and puts the directory first on this shell's PATH: every gh the driver and its libraries run,
# under timeout too, is then the proof human, and require_proof_human, unchanged, holds it to that.
# Every process under agent-secrets carries the proxy, and the daemon, its panes, the listener and
# Dispatch keep credentials of their own, so none of them may find this gh: rig_path keeps the PATH
# from before, which start_daemon, start_listener and start_dispatch give their service. Each value
# the gh bakes in is single-quoted, and a profile name the check below refuses is never printed: a
# value pasted into the wrong variable may be a secret. With the variable unset or empty the
# driver's gh is the caller's, as on a devbox, where it is the operator's own session's.
route_proof_human_gh() {
  local name=${LEGION_E2E_PROOF_HUMAN_SECRET:-} dir=$work/proof-human agent_secrets real_gh reason run_gh
  [ -n "$name" ] || return 0
  # The profile's name is the variable agent-secrets sets and the gh below reads as "$NAME", so it
  # is a shell variable's name: a leading digit would read a positional parameter instead.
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

# ---- Legion's role Apps: the key route and the proxy route ---------------------------------------
# read_role_apps chooses how the run's roles reach GitHub (github_route) and reads that route's App
# inputs with lib/github-apps.sh's require_app_inputs. With LEGION_E2E_REVIEW_APP_KEY_COMMAND set it
# takes the key route and reads both roles: a key command set to an empty value is the key route's,
# which refuses it by name, since an empty input is a command that printed nothing and not a
# choice. With it unset it takes the proxy route and reads the implement role alone, since
# both roles act as that App there. An input that only the key route reads is refused by name on the
# proxy route, its value unprinted, rather than read by nothing: LEGION_E2E_REVIEW_APP_ID names a
# second App, LEGION_E2E_IMPLEMENT_APP_SECRET a broker secret no token command of the route asks
# for, and LEGION_E2E_REVIEW_APP_SECRET is retired.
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

# write_role_apps writes $work/github-apps.yaml, the github_apps block of the route read_role_apps
# chose (lib/github-apps.sh, write_github_apps): on the key route the two Apps, the review App's key
# resolved here into $work/app-key, which cleanup removes; on the proxy route the implement App
# alone, with a token command whose placeholder is narrowed to $repo, and one_app_for_both_roles,
# which gives the review role that App and has check_github_apps prove it inside a proxy run.
write_role_apps() {
  case $github_route in
    key) write_github_apps --key-dir "$work/app-key" implement review ;;
    proxy) write_github_apps --proxy "$repo" implement review ;;
    *) fail "write_role_apps: read_role_apps has chosen no GitHub route" ;;
  esac
}

# note_github_route notes, in one line, the App and the credential of each role and of the proof
# human, once read_app_logins has read the Apps' logins from GitHub and require_proof_human the
# proof human's: on the proxy route the implement App for both roles, through the broker profiles
# of a write and of a read-only request, each narrowed to $repo; on the key route each role's own
# App, the implement App through the broker's release of its github-app secret and the review App
# through its key; and the proof human through the broker proxy profile LEGION_E2E_PROOF_HUMAN_SECRET
# names, narrowed to $repo (route_proof_human_gh), or through the operator's own session's gh.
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

# ---- the scratch services ------------------------------------------------------------------------
# Each serves on a port the kernel chose, held from that choice until it serves on it (lib/rig.sh's
# start_held); the daemon's by a keeper, so legion.yaml can name it before the daemon starts. Each
# runs on rig_path, set by its env, so no service, and no pane of the daemon's, finds the driver's
# proof-human gh (route_proof_human_gh).
start_listener() {
  local token
  token=$(cat "$work/envoy-token")
  ENVOY_API_TOKEN="$token" ENVOY_LISTEN_HOST=127.0.0.1 \
    ENVOY_MACHINE_ID="$deployment_tag-$$" NATS_URLS="nats://$nats_host:$port_nats" \
    start_held listener port_listener ENVOY_LISTEN_FD --env 'PORT={port}' -- \
    env -u NATS_NKEY_SEED -u NATS_NKEY_SEED_FILE -u GH_PUBLIC_REPO_PAT "${app_key_unsets[@]}" \
    PATH="$rig_path" "${dispatch_identity_listener_env[@]}" "$work/envoy-listener"
  await_start listener "$listener_pid" 60 "the Envoy listener to answer /v1/sessions" \
    curl -fsS -H "@$work/envoy-auth-header" "http://127.0.0.1:$port_listener/v1/sessions"
}

# start_dispatch [VAR=VALUE…] starts the scratch Dispatch, each VAR=VALUE a setting of the run's own
# added to the server's environment.
start_dispatch() {
  local dispatch_token envoy_token
  dispatch_token=$(cat "$work/dispatch-token")
  envoy_token=$(cat "$work/envoy-token")
  mkdir -p "$work/dispatch-home"
  chmod 0700 "$work/dispatch-home"
  # HOME and XDG_CONFIG_HOME are the scratch home, so the server reads no envoy.json of the
  # operator's. They are the server's alone, set by its env, not the held-port helper's that runs it.
  DATABASE_URL="$pg_url/dispatch?sslmode=disable" \
    DISPATCH_AGENT_TOKEN="$dispatch_token" ENVOY_TOKEN="$envoy_token" \
    DISPATCH_IDENTITY=header:X-Dispatch-User DISPATCH_IDENTITY_HEADER_TRUSTED=1 \
    DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_NATIVE_REMOVAL_STEP=off NATS_URLS="nats://$nats_host:$port_nats" \
    ENVOY_URL="http://127.0.0.1:$port_listener" \
    start_held dispatch port_dispatch DISPATCH_LISTEN_FD \
    --env 'DISPATCH_PORT={port}' --env 'DISPATCH_SERVER_URL=http://127.0.0.1:{port}' -- \
    env -u NATS_NKEY_SEED -u NATS_NKEY_SEED_FILE -u GH_PUBLIC_REPO_PAT "${app_key_unsets[@]}" \
    HOME="$work/dispatch-home" XDG_CONFIG_HOME="$work/dispatch-home/.config" PATH="$rig_path" "${dispatch_identity_dispatch_env[@]}" \
    "${dispatch_broker_dispatch_env[@]}" "$@" \
    "$work/envoy-dispatch"
  await_start dispatch "$dispatch_pid" 60 "the scratch Dispatch server" \
    curl -fsS "http://127.0.0.1:$port_dispatch/api/v1"
  dispatch_base="http://127.0.0.1:$port_dispatch"
}

# start_daemon [VAR=VALUE…] writes legion.yaml with the caller's write_legion_config and runs the
# Go daemon built at $work/legion, each VAR=VALUE a setting of the caller's own added to the daemon's
# environment (the Claude Code proof's Claude Code launch). Its port is kept, so each poll of it
# carries a timeout: until the daemon serves, a request waits unanswered.
# On the proxy route the daemon starts inside one run of `agent-secrets GITHUB_WRITE --target
# $repo`, which puts the write profile's placeholder in GITHUB_WRITE, and its proxy's address
# (HTTPS_PROXY, with the grant's proxy password in it), NO_PROXY (loopback and the cluster's own
# names, so the rig's services and an in-cluster model gateway are reached directly) and its trust
# variables (SSL_CERT_FILE, GIT_SSL_CAINFO, NODE_EXTRA_CA_CERTS and the rest, one bundle) in the
# environment the daemon and every process it starts inherit, its token commands' nested runs and
# its panes among them. agent-secrets execs its command in its own process, as env and the sh after
# it do, so the pid start_kept records is the daemon's, and the kept socket's descriptor reaches
# it. A placeholder stops working when its run's grant ends. The broker hands a run the session's
# live grant of the same profile, target and lifetime, with that grant's own end, so the run asks
# one of eight lifetimes just under six hours, by the hour it starts in: a grant of the same lifetime
# made eight hours before has ended, and the lib's other runs ask other lifetimes, so the grant the
# run holds was made this hour and has at least 4 h 59 min left. airlock_grant_end says when it
# ends, which the multi-task proof's guard ends its daemon and panes before. The sh copies the run's
# bundle to airlock_bundle, the fixed path legion.yaml's pane_env names, right before it execs the
# daemon, since the bundle's path is known only inside the run, after legion.yaml is written, and
# writes the run's grant to $work/airlock-grant: agent-secrets names the directory of a run's bundle
# for its grant (<grant id>.<hash>, the hash after the last dot), the one place a run learns which
# grant it holds. The listener and Dispatch run outside any such run.
start_daemon() {
  # The broker's trade environment is the daemon's alone: env sets it right before legion start,
  # inside the proxy run below, so neither agent-secrets run sees the fake broker.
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
  # HOME, OMP_PROFILE, PATH and the caller's settings are the daemon's alone, set by its env, not
  # the held-port helper's that runs it. PATH is the launcher directory, then the real binaries,
  # then rig_path, so it holds no proof-human gh (route_proof_human_gh).
  start_kept daemon daemon_keeper LEGION_LISTEN_FD -- \
    env -u NATS_NKEY_SEED -u NATS_NKEY_SEED_FILE -u NATS_DAEMON_NKEY_SEED -u NATS_DAEMON_NKEY_SEED_FILE \
    -u GH_PUBLIC_REPO_PAT "${app_key_unsets[@]}" -u ANTHROPIC_API_KEY \
    HOME="$omp_home" OMP_PROFILE="$profile" PATH="$(legion_path "$state" "$realbin:$rig_path")" \
    LEGION_BUN_PATH="$realbin/bun" "$@" \
    "${daemon[@]}"
  await_start daemon "$daemon_pid" 180 "the Go daemon to answer /healthz" \
    curl -fsS --max-time 5 "http://127.0.0.1:$port_daemon/healthz"
}

# airlock_grant_end prints, as seconds since the epoch, when the grant of the daemon's proxy run
# (start_daemon) ends, from this session's live grants as the broker lists them, or prints why it
# cannot and fails.
airlock_grant_end() {
  local grant ends
  grant=$(<"$work/airlock-grant") || { echo "the daemon's airlock run wrote no grant to $work/airlock-grant"; return 1; }
  [[ $grant =~ ^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$ ]] ||
    { echo "the daemon's airlock run's bundle directory names no grant id ($grant)"; return 1; }
  ends=$(agent-secrets self --json | jq -er --arg grant "$grant" '.grants[] | select(.grant_id == $grant) | .expires_at') ||
    { echo "the daemon's airlock grant $grant is not among this session's live grants (agent-secrets self)"; return 1; }
  date -d "$ends" +%s || { echo "the daemon's airlock grant $grant ends at $ends, which date cannot read"; return 1; }
}

# ---- the runtime seam: a pane's session file and its issue's workspace live on this host --------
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

# ---- the production guards -------------------------------------------------------------------
# process_args (lib/process-tree.sh) reads a pane's command line whole, with no pipe, since it holds
# the pane's whole system prompt (past 64 KB, with newlines).
# read_environ PID NAME reads PID's environment once into the associative array NAME from the
# NUL-delimited /proc/PID/environ, the first value of a repeated name winning, as getenv's does. A
# read that fails, or an empty environment (the process has exited), prints why and fails: the
# environment was not read, which is never the same as a clean one.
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
# pane_shim INCARNATION prints the pid of the pane's `legion worker-shim`, which is the pane's own
# process: the claim locator's incarnation `<pid>:<start ticks>` (incarnation_pid), since the
# pane's shell execs the shim (shimShellCommand, packages/daemon/internal/runtime/tmux/prompt.go)
# rather than running it as a child. It holds that pid to the recorded start before and after it
# reads what the process runs, and takes it as the shim only when the kernel records it running
# the run's legion (/proc/<pid>/exe) and its first argument is `worker-shim`, never by argv[0]. It
# prints why and fails otherwise, a pane whose shell has not yet exec'd the shim among them.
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
# claim_incarnation ISSUE ROLE prints the pane's recorded incarnation `<pid>:<start ticks>`,
# only while that process still runs. Readers keep the whole identity through their traversal.
claim_incarnation() {
  local inc
  inc=$(daemon_state | jq -er --arg issue "$1" --arg role "$2" \
    '(if $role == "architect" then .issues[$issue].architect else .issues[$issue].workers[$role].claim end).locator.incarnation') || return 1
  incarnation_pid "$inc" >/dev/null || return 1
  printf '%s\n' "$inc"
}
# endpoint_mismatch AGENT_PID checks the agent's environment, read once (read_environ), and
# prints what it found: the first rig endpoint the agent does not carry, or a model credential
# variable it must not carry, and returns 0; nothing, and returns 1, when the environment is clean;
# why it could not be read, and returns 2, when it was not checked. Every agent's key is a key
# command's, never its environment's. Beside ANTHROPIC_API_KEY, Oh My Pi reads
# ANTHROPIC_OAUTH_TOKEN and ANTHROPIC_FOUNDRY_API_KEY, and Claude Code ANTHROPIC_AUTH_TOKEN and
# CLAUDE_CODE_OAUTH_TOKEN.
endpoint_mismatch() {
  local agent=$1 name want
  local -A env=()
  read_environ "$agent" env || return 2
  for name in DISPATCH_URL DISPATCH_TOKEN_FILE ENVOY_URL ENVOY_NATS_URL; do
    case "$name" in
      DISPATCH_URL) want="http://127.0.0.1:$port_dispatch" ;;
      DISPATCH_TOKEN_FILE) want="$state/secrets/dispatch-token" ;;
      ENVOY_URL) want="http://127.0.0.1:$port_listener" ;;
      ENVOY_NATS_URL) want="nats://$nats_host:$port_nats" ;;
    esac
    if [ -z "${env[$name]+set}" ] || [ "${env[$name]}" != "$want" ]; then
      printf '%s=%s, want %s\n' "$name" "${env[$name]-<unset>}" "$want"
      return 0
    fi
  done
  for name in ANTHROPIC_API_KEY ANTHROPIC_AUTH_TOKEN ANTHROPIC_OAUTH_TOKEN ANTHROPIC_FOUNDRY_API_KEY CLAUDE_CODE_OAUTH_TOKEN; do
    if [ -n "${env[$name]+set}" ]; then
      printf '%s set, want unset\n' "$name"
      return 0
    fi
  done
  return 1
}
# pane_agent_read INCARNATION sets pane_agent to the pane's agent (agent_descendant), and where the
# pane's tree does not give one, appends why to $evidence/agent-reads-refused.txt, which
# report_agent_reads_refused prints when the wait below runs out.
pane_agent_read() {
  pane_agent=$(agent_descendant "$1") && return 0
  printf '%s pane %s: %s\n' "$(date -u +%FT%T.%3NZ)" "$1" "$pane_agent" >>"$evidence/agent-reads-refused.txt"
  return 1
}
report_agent_reads_refused() {
  note "the last reads of the pane's agent that found none: $(tail -n 3 "$evidence/agent-reads-refused.txt" 2>/dev/null | tr '\n' ';')"
}
# assert_claim_endpoints ISSUE ROLE reads the agent of ROLE's pane and fails where its environment
# names an endpoint outside the rig (endpoint_mismatch). A read of the pane's tree that finds no
# agent is read again for up to 30 s: in an issue pod the read found none about 3 s after the pane
# watcher had checked that same pane's agent, as the implementer's first turn began.
# Each refused read is kept in the evidence, and a wait that runs out names the last ones.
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
# pane_watcher checks every pane the daemon launches as soon as its agent process exists, before it
# registers and before any turn; a mismatch kills the private tmux server, and the next bounded wait
# aborts naming the pane. An agent whose environment could not be read is not checked: the watcher
# records why in $evidence/pane-endpoints-unchecked.txt, once per incarnation, and reads it again at
# its next poll, so an incarnation never read stays out of pane-endpoints-checked.txt and
# every-launch-endpoint-checked fails naming it.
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
  for inc in $(jq -R -r 'fromjson? | select(.msg == "supervise: launched") | .incarnation' "$evidence/logs/daemon.log"); do
    grep -qF "$inc " "$evidence/pane-endpoints-checked.txt" || printf '%s\n' "$inc"
  done
}
no_unchecked_launches() { [ -z "$(unchecked_launches)" ]; }
# report_unchecked_launches notes each launched incarnation the watcher never checked, with why when
# it recorded a reason: every-launch-endpoint-checked's timeout hook.
report_unchecked_launches() {
  local inc why
  for inc in $(unchecked_launches); do
    why=$(grep -m1 -F "$inc " "$evidence/pane-endpoints-unchecked.txt" 2>/dev/null) || why=
    note "incarnation $inc was never endpoint-checked${why:+: ${why#*not checked: }}"
  done
}

