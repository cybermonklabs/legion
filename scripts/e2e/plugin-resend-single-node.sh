#!/usr/bin/env bash
# plugin-resend-single-node.sh: the v-silence-sweep check of the Legion plugin's ask for its agent's
# task (dispatch://INFRA-3570, plan task p-plugin-resend) on one machine: Postgres, NATS and the
# Envoy listener of packages/envoy/deploy/compose/single-node.compose.yml, a scratch Dispatch, a
# GitHub stand-in (githubtest/cmd/standin), and two `legion start` builds in turn on one store and
# state directory, under the tmux runtime, whose panes are real Oh My Pi agents on a real model.
#
#   plugin-resend-single-node.sh --b0 TREE --b2 TREE --models FILE --model ID --envoy-image-tag TAG
#       --older VERSION_LEGION:VERSION_ENVOY [--work-root DIR] [--evidence-copy DIR]
#       [--wait-minutes N] [--bin-cache DIR] [--keep]
#
# --b0 is the build without PR 2 (PR 1's head with the staging fault seam), --b2 the build with it
# (PR 2's head with the seam); both `legion` builds carry the tag legion_stagefault. FILE is an Oh
# My Pi models.yml whose providers the agents call, ID the model every role of theirs runs. TAG is
# the listener image's tag (a commit). --older names the released pi-legion and pi-envoy pair (npm)
# one agent runs on: a pair whose contract is below the claim-task entry's number. Every value that
# names a host, an account or a model comes from these arguments, never from this file.
#
# The cases, in order (controls first), are in scripts/e2e/docs/plugin-resend-single-node.md;
# verdicts.txt in the evidence holds one line per case and control.
set -euo pipefail
# shellcheck disable=SC2154 # start_held, start_kept and start_process assign <name>_pid and the ports

me=plugin-resend-single-node
usage() {
  sed -n '8,10p' "$0" | sed 's/^# \{0,1\}//' >&2
  exit 2
}

b0_tree='' b2_tree='' models_file='' model='' envoy_image_tag='' older='' work_root=${TMPDIR:-/tmp} evidence_copy=''
wait_minutes=120 bin_cache='' keep='' tools_tree=''
while [ $# -gt 0 ]; do
  case "$1" in
  --b0) b0_tree=$2 && shift 2 ;;
  --b2) b2_tree=$2 && shift 2 ;;
  --models) models_file=$2 && shift 2 ;;
  --model) model=$2 && shift 2 ;;
  --envoy-image-tag) envoy_image_tag=$2 && shift 2 ;;
  --older) older=$2 && shift 2 ;;
  --work-root) work_root=$2 && shift 2 ;;
  --evidence-copy) evidence_copy=$2 && shift 2 ;;
  --wait-minutes) wait_minutes=$2 && shift 2 ;;
  --bin-cache) bin_cache=$2 && shift 2 ;;
  # The checkout the GitHub stand-in and ghshim are built from: B0's tree unless named.
  --tools-tree) tools_tree=$2 && shift 2 ;;
  --keep) keep=1 && shift ;;
  *) usage ;;
  esac
done
[ -n "$b0_tree" ] && [ -n "$b2_tree" ] && [ -n "$models_file" ] && [ -n "$model" ] && [ -n "$envoy_image_tag" ] && [[ $older == *:* ]] || usage
for dir in "$b0_tree" "$b2_tree"; do [ -d "$dir" ] || { echo "$me: no directory $dir" >&2; exit 2; }; done
[ -r "$models_file" ] || { echo "$me: cannot read $models_file" >&2; exit 2; }
b0_tree=$(cd "$b0_tree" && pwd) b2_tree=$(cd "$b2_tree" && pwd)
older_legion_version=${older%%:*} older_envoy_version=${older#*:}

# The run's own directory; every service, profile, pane and log of the run lives under it.
work=$(mktemp -d -p "$work_root" prs-single-node.XXXXXX)
run_id=$(basename "$work")
evidence=$work/evidence
mkdir -p "$evidence/logs" "$evidence/captures"
export LEGION_E2E_RUN=$work
root=$b0_tree
timeout_hook=
check=setup
begin() {
  check=$1
  printf '== %s (%s)\n' "$check" "$(date -u +%FT%TZ)" | tee -a "$evidence/progress.log"
}
note() { printf '   %s\n' "$*" | tee -a "$evidence/progress.log"; }
fail() {
  printf 'FAIL %s: %s\n' "${check:-setup}" "$*" | tee -a "$evidence/progress.log" >&2
  exit 1
}
# shellcheck source-path=SCRIPTDIR source=lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/omp-home.sh
. "$root/scripts/e2e/lib/omp-home.sh"
# shellcheck source-path=SCRIPTDIR source=lib/dispatch-broker.sh
. "$root/scripts/e2e/lib/dispatch-broker.sh"
# shellcheck source-path=SCRIPTDIR source=lib/nats-image.sh
. "$root/scripts/e2e/lib/nats-image.sh"

# No process of the run reads an Envoy, a Dispatch or a GitHub credential of the caller's: every
# such name is unset in each process the run starts (scrubbed).
# The caller's own NATS and Oh My Pi settings are unset too: a pane inherits the daemon's environment,
# and a caller's NATS_AUTH=broker beside the run's broker identity has each pane's plugin refuse its
# claim boot ("NATS_AUTH is broker, but AGENT_SECRETS_MACHINE_IDENTITY names no identity this
# machine proves") and exit; a caller's OMP_SESSION_ID would name another session.
scrubbed=(env)
while IFS= read -r name; do scrubbed+=(-u "$name"); done < <(compgen -e | grep -E '^(ENVOY|DISPATCH|AGENT_SECRETS|NATS|OMP)_' || true)
scrubbed+=(-u GH_TOKEN -u GITHUB_TOKEN -u GH_PUBLIC_REPO_PAT -u ANTHROPIC_API_KEY)

random_hex() { head -c "$1" /dev/urandom | od -An -tx1 | tr -d ' \n'; }
free_port() { python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()'; }

project=PRS$(random_hex 2 | tr '[:lower:]' '[:upper:]')
ptoken=${project,,}
owner=scratch
repo_name=prs-single-node
repo=$owner/$repo_name
state=$work/state
omp_home=$work/omp-home
pg_container=$run_id-pg
# compose takes lowercase letters, digits, hyphens and underscores alone.
compose_project=prs-sn-$(tr '[:upper:]' '[:lower:]' <<<"${run_id##*.}")
compose_file=$root/packages/envoy/deploy/compose/single-node.compose.yml
mkdir -p "$state" "$work/tmux" "$work/xdg" "$work/bin" "$work/github"
chmod 0700 "$state" "$work/tmux" "$work/xdg"
export TMUX_TMPDIR=$work/tmux XDG_STATE_HOME=$work/xdg

# ---- teardown -----------------------------------------------------------------------------------
down() {
  local status=$? spid
  set +e
  begin teardown
  [ -z "${daemon_pid:-}" ] || stop_pid "$daemon_pid"
  capture_github final
  if [ -S "$work/tmux/tmux-$(id -u)/legion-$ptoken" ]; then
    cp -a "$omp_home/.omp/profiles" "$evidence/profiles-sessions" 2>/dev/null
    spid=$("$realbin/tmux" -L "legion-$ptoken" display-message -p '#{pid}' 2>/dev/null)
    [ -z "$spid" ] || { kill -TERM "$spid" 2>/dev/null; note "ended the daemons' tmux server pid $spid"; }
  fi
  for p in dispatch_pid dispatch_broker_pid dispatch_identity_issuer_pid standin_pid daemon_keeper_pid; do
    [ -z "${!p:-}" ] || stop_pid "${!p}"
  done
  docker compose -p "$compose_project" -f "$compose_file" --env-file "$work/compose.env" down -v >>"$evidence/logs/compose-down.log" 2>&1
  docker rm -f -v "$pg_container" >/dev/null 2>&1
  stop_marked_processes "$work" >/dev/null 2>&1
  rm -f "$work/postgres.env"
  if [ -n "$evidence_copy" ]; then
    mkdir -p "$evidence_copy/$run_id" && cp -a "$evidence/." "$evidence_copy/$run_id/"
  fi
  printf '%s: run %s ended with status %d; evidence %s\n' "$me" "$run_id" "$status" "$evidence" >&2
  [ -n "$keep" ] || rm -rf "$state/workspaces"
  return "$status"
}
trap down EXIT

# ---- builds -------------------------------------------------------------------------------------
# build TREE TAGS PACKAGE_DIR PROGRAM OUT: a go build of PROGRAM in TREE's PACKAGE_DIR, kept in the
# bin cache under TREE's commit so a second run of the same commits builds nothing.
build() {
  local tree=$1 tags=$2 dir=$3 program=$4 out=$5 commit cache
  commit=$(git -C "$tree" rev-parse HEAD)
  cache=${bin_cache:-$work/bin-cache}/$commit${tags:+-$tags}
  mkdir -p "$cache"
  [ -x "$cache/$out" ] || go -C "$tree/$dir" build ${tags:+-tags "$tags"} -o "$cache/$out" "$program" ||
    fail "go build of $program in $tree ($commit) failed"
  printf '%s\n' "$cache/$out"
}

# ---- services -----------------------------------------------------------------------------------
start_postgres() {
  local image=ghcr.io/cybermonklabs/legion/ci@sha256:6f31c588b6e2967c443496f3f42d1dbdf62404963e0749e0bf52a12afc88b8c6
  (umask 077 && printf 'POSTGRES_USER=legion\nPOSTGRES_PASSWORD=%s\nPOSTGRES_DB=dispatch\n' "$(cat "$work/postgres-password")" >"$work/postgres.env")
  # A loaded machine's docker may time out a start: three tries, each from no container.
  local try
  for try in 1 2 3; do
    docker run -d --name "$pg_container" --cpus 2 --memory 3g --mount type=tmpfs,destination=/var/lib/postgresql \
      --env-file "$work/postgres.env" -p "127.0.0.1::5432" "$image" -c pg_textsearch.compress_segments=off -c max_connections=400 \
      >>"$evidence/logs/postgres-start.log" 2>&1 && break
    docker rm -f -v "$pg_container" >/dev/null 2>&1
    [ "$try" -lt 3 ] || fail "the Postgres container did not start; see $evidence/logs/postgres-start.log"
    sleep 30
  done
  port_pg=$(docker port "$pg_container" 5432/tcp | sed -n '1s/.*://p')
  [ -n "$port_pg" ] || fail "docker assigned Postgres no host port"
  until_true 180 "Postgres to accept TCP connections" docker exec "$pg_container" pg_isready -h 127.0.0.1 -p 5432 -U legion -d dispatch
  until_true 60 "the legion database to be made" docker exec "$pg_container" createdb -U legion legion
  pg_url="postgres://legion:$(cat "$work/postgres-password")@127.0.0.1:$port_pg"
  note "Postgres: container $pg_container on 127.0.0.1:$port_pg"
}
db() { docker exec "$pg_container" psql -X -U legion -d legion -tA -F $'\t' -c "$1"; }

start_issuer() {
  local token_file=$work/dispatch-listener-token
  start_process dispatch_identity_issuer "${scrubbed[@]}" "$svc/dev-oidc-issuer" \
    --token "envoy-listener-e2e=system:serviceaccount:e2e:dispatch=$token_file"
  await_start dispatch_identity_issuer "$dispatch_identity_issuer_pid" 60 "dev-oidc-issuer to report its URL" \
    grep -q 'issuer listening url=' "$evidence/logs/dispatch_identity_issuer.log"
  issuer_url=$(sed -n 's/.*issuer listening url=\([^ ]*\).*/\1/p' "$evidence/logs/dispatch_identity_issuer.log" | awk 'NR==1')
  until_true 30 "dev-oidc-issuer to write Dispatch's token" test -s "$token_file"
}

# NATS, its buckets and the Envoy listener from the single-node compose file, as its own compose
# project on ports of the run, the listener at the image tag the run names.
start_envoy_compose() {
  port_nats=$(free_port) port_nats_monitor=$(free_port) port_listener=$(free_port)
  (umask 077 && {
    printf 'ENVOY_IMAGE_TAG=%s\nENVOY_MACHINE_ID=%s\n' "$envoy_image_tag" "$run_id"
    printf 'NATS_PORT=%s\nNATS_MONITOR_PORT=%s\nENVOY_LISTENER_PORT=%s\n' "$port_nats" "$port_nats_monitor" "$port_listener"
    printf 'ENVOY_API_TOKEN=%s\n' "$(cat "$work/envoy-token")"
    printf 'ENVOY_OIDC_ISSUER=%s\nENVOY_OIDC_AUDIENCE=envoy-listener-e2e\nENVOY_DISPATCH_PRINCIPAL=system:serviceaccount:e2e:dispatch\n' "$issuer_url"
  } >"$work/compose.env")
  "${scrubbed[@]}" docker compose -p "$compose_project" -f "$compose_file" --env-file "$work/compose.env" up -d --wait \
    >"$evidence/logs/compose-up.log" 2>&1 || fail "docker compose up of the single-node Envoy failed; see $evidence/logs/compose-up.log"
  until_true 120 "the Envoy listener to answer /v1/sessions" \
    curl -fsS -H "@$work/envoy-auth-header" "http://127.0.0.1:$port_listener/v1/sessions"
  note "NATS and Envoy: compose project $compose_project (listener image tag $envoy_image_tag), NATS 127.0.0.1:$port_nats, listener 127.0.0.1:$port_listener"
}

start_dispatch() {
  mkdir -p "$work/dispatch-home" && chmod 0700 "$work/dispatch-home"
  DATABASE_URL="$pg_url/dispatch?sslmode=disable" \
    DISPATCH_AGENT_TOKEN="$(cat "$work/dispatch-token")" ENVOY_TOKEN="$(cat "$work/envoy-token")" \
    DISPATCH_IDENTITY=header:X-Dispatch-User DISPATCH_IDENTITY_HEADER_TRUSTED=1 \
    DISPATCH_LISTEN_HOST=127.0.0.1 NATS_URLS="nats://127.0.0.1:$port_nats" \
    ENVOY_URL="http://127.0.0.1:$port_listener" \
    start_held dispatch port_dispatch DISPATCH_LISTEN_FD \
    --env 'DISPATCH_PORT={port}' --env 'DISPATCH_SERVER_URL=http://127.0.0.1:{port}' -- \
    env HOME="$work/dispatch-home" XDG_CONFIG_HOME="$work/dispatch-home/.config" \
    ENVOY_ACCOUNT_TOKEN_FILE="$work/dispatch-listener-token" "${dispatch_broker_dispatch_env[@]}" "$svc/envoy-dispatch"
  await_start dispatch "$dispatch_pid" 180 "the scratch Dispatch server" curl -fsS "http://127.0.0.1:$port_dispatch/api/v1"
  dispatch_base=http://127.0.0.1:$port_dispatch
  note "Dispatch: $svc/envoy-dispatch on $dispatch_base"
}
# person METHOD PATH [BODY]: the run's person's own Dispatch call (header identity); each call and
# its answer are kept in logs/person-calls.log.
person() {
  local answer status=0
  answer=$(curl -sS --fail-with-body --max-time 30 -X "$1" -H "@$work/dispatch-human-header" -H 'Content-Type: application/json' \
    ${3:+--data "$3"} "$dispatch_base/api/v1/$2" 2>&1) || status=$?
  printf '%s %s %s status=%s %s\n' "$(date -u +%FT%TZ)" "$1" "$2" "$status" "${answer:0:2000}" >>"$evidence/logs/person-calls.log"
  printf '%s\n' "$answer"
  return "$status"
}

# write_omp_wrapper: the Oh My Pi every daemon launches (LEGION_OMP_PATH), which runs the real one
# with a copy of its standard error kept in logs/omp-stderr/<pid>.log, so an agent that exits
# leaves why. The copy is a tee: the daemon's boot probe reads what Oh My Pi writes there.
write_omp_wrapper() {
  mkdir -p "$evidence/logs/omp-stderr"
  printf '#!/bin/bash\nexec %q "$@" 2> >(tee -a %q/$$.log >&2)\n' "$omp_bin" "$evidence/logs/omp-stderr" >"$work/bin/omp"
  chmod 0755 "$work/bin/omp"
}

# The GitHub stand-in (githubtest/cmd/standin) in a process of its own, which outlives each daemon.
start_standin() {
  "${scrubbed[@]}" TMPDIR="$work/github" STANDIN_DIR="$work/github" STANDIN_OWNER="$owner" STANDIN_REPO="$repo_name" \
    PATH="$realbin:/usr/bin:/bin" bash -c 'exec "$0" -test.v' "$svc/standin" </dev/null >>"$evidence/logs/standin.log" 2>&1 &
  standin_pid=$!
  record_start "$standin_pid" || true
  await_start standin "$standin_pid" 60 "the GitHub stand-in to serve" test -s "$work/github/ready.json"
  github_api=$(jq -r .url "$work/github/ready.json")
  github_bare=$(jq -r .bare "$work/github/ready.json")
  github_git=$(jq -r .git_url "$work/github/ready.json")
  # Every git of the run (the daemon's workspace clones, which take https alone, and each pane's
  # pushes) reads the repository's GitHub addresses as the stand-in's HTTPS git, whose certificate
  # it trusts for that address alone; each pane's gh reaches the stand-in's socket (ghshim).
  git config --file "$omp_home/.gitconfig" user.name "Scratch agent"
  git config --file "$omp_home/.gitconfig" user.email agent@scratch.invalid
  git config --file "$omp_home/.gitconfig" "http.$github_git.sslCAInfo" "$(jq -r .ca "$work/github/ready.json")"
  for from in "https://github.com/$repo.git" "https://github.com/$repo" "git@github.com:$repo.git"; do
    git config --file "$omp_home/.gitconfig" --add "url.$github_git.insteadOf" "$from"
  done
  cp "$svc/ghshim" "$work/bin/ghshim"
  jq -n --arg gh "$realbin/gh" --arg socket "$(jq -r .socket "$work/github/ready.json")" '{gh: $gh, socket: $socket}' >"$work/bin/ghshim.json"
  note "GitHub stand-in: $github_api and $(jq -r .socket "$work/github/ready.json"), repository $repo at $github_bare"
  note "GitHub credentials: each daemon's App tokens are the stand-in's (stagefault.StandInTokens, LEGION_STAGE_GITHUB_API); legion.yaml's github_apps hold placeholder keys no daemon reads, and no token command, app client or agent-secrets call runs anywhere in the run"
}
# capture_github LABEL: the stand-in's request log and the bare repository's branches.
capture_github() {
  [ -n "${github_bare:-}" ] && [ -d "$github_bare" ] || return 0
  cp "$work/github/requests.jsonl" "$evidence/captures/github-requests-$1.jsonl" 2>/dev/null
  git --git-dir "$github_bare" log --all --format='%H %D %s' >"$evidence/captures/github-branches-$1.txt" 2>&1
}

# ---- the daemon -----------------------------------------------------------------------------------
# legion.yaml of both builds: one store, one state directory, one port. worker_silence_minutes is
# the floor (6), so the former silence deadline falls inside the run; B2 still reads the key for
# the controller's silent list. The design gate is off; the issue's plan is registered by the run.
write_legion_config() {
  cat >"$work/legion.yaml" <<EOF
project: $project
port: $port_daemon
postgres_dsn: $pg_url/legion?sslmode=disable
state_dir: $state
operator_token_file: $work/operator-token
envoy_url: http://127.0.0.1:$port_listener
envoy_token_file: $work/envoy-token
nats_urls:
  - nats://127.0.0.1:$port_nats
dispatch_url: $dispatch_base
dispatch_token_broker: true
dispatch_token_file: $work/dispatch-token
projects:
  $project: {}
gates:
  design: off
admission_cap: 6
worker_wakes_per_minute: 0
worker_silence_minutes: $silence_minutes
instructions: $work/instructions.md
github_apps:
  implement:
    app_id: "1"
    private_key: stand-in-implement-key
  review:
    app_id: "2"
    private_key: stand-in-review-key
runtime:
  tmux:
    pane_env:
      LEGION_E2E_RUN: "$work"
      XDG_CONFIG_HOME: "$state/home/.config"
      XDG_CACHE_HOME: "$state/home/.cache"
      XDG_DATA_HOME: "$state/home/.local/share"
      XDG_STATE_HOME: "$state/home/.local/state"
EOF
  cat >"$work/instructions.md" <<'EOF'
# This deployment

A scratch deployment of one test repository. Push your branch with `git push origin <branch>`.
Do only the task you are given. Declare no Legion wait unless your task's own text tells you to.
If no task has reached you yet, do nothing about it: end your turn, and Legion gives you your
task. A message that names no task asks only for the reply it names.
EOF
}

# daemon_start NAME LEGION PROFILE: `legion start` of the build LEGION, its boot gate and its
# launches on the Oh My Pi profile PROFILE, on the run's config, store, state directory and kept port.
daemon_start() {
  local name=$1 legion=$2 profile=$3 pidvar
  # One port for every build, so a pane's daemon address stays right across the swap: each daemon
  # binds it itself once the one before it has stopped.
  [ -n "${port_daemon:-}" ] || port_daemon=$(free_port)
  write_legion_config
  start_process "$name" \
    "${scrubbed[@]}" "${dispatch_broker_daemon_env[@]}" HOME="$omp_home" OMP_PROFILE="$profile" \
    PATH="$(legion_path "$state" "$realbin:/usr/bin:/bin")" LEGION_OMP_PATH="$work/bin/omp" LEGION_TMUX_PATH="$realbin/tmux" \
    LEGION_GH_PATH="$work/bin/ghshim" LEGION_STAGE_FAULTS_FILE="$work/faults.json" \
    LEGION_STAGE_GITHUB_API="$github_api" LEGION_STAGE_GITHUB_OWNER="$owner" \
    "$legion" start --config "$work/legion.yaml"
  pidvar=${name}_pid
  daemon_pid=${!pidvar}
  daemon_log=$evidence/logs/$name.log
  await_start "$name" "$daemon_pid" 600 "the daemon $name to answer /healthz" \
    curl -fsS --max-time 5 "http://127.0.0.1:$port_daemon/healthz"
  note "daemon $name: $legion (profile $profile), pid $daemon_pid, port $port_daemon, log $daemon_log"
}
daemon_stop() {
  note "stopping daemon pid $daemon_pid (TERM); the panes keep running"
  stop_pid "$daemon_pid"
  daemon_pid=
}
legion_cli() { "${scrubbed[@]}" HOME="$omp_home" "$legion_b0" "$@" --config "$work/legion.yaml"; }
claims_json() { legion_cli claims list --json --operator-token-file "$work/operator-token"; }

# ---- Oh My Pi profiles ----------------------------------------------------------------------------
# b0 and b2: each build's own pi-envoy and pi-legion, packed as the release packs them, the profile
# each daemon's boot gate reads and its launches run. noask0 and noask2: b0's and b2's pairs with
# the plugin's ask and reminders taken out (plant_noask), pinned on the control agents. older: the released pair named by
# --older, pinned on the older-plugin agent. Each tree is exported and its dependencies installed
# outside the checkout, so the run writes nothing into it; with --bin-cache the export of a commit
# is kept there and read again by the next run (the packing reads it and writes elsewhere).
# export_tree TREE sets src_dir.
export_tree() {
  local tree=$1 commit
  commit=$(git -C "$tree" rev-parse HEAD)
  src_dir=${bin_cache:-$work}/src-$commit
  [ -f "$src_dir/.installed" ] && return 0
  rm -rf "$src_dir" && mkdir -p "$src_dir"
  git -C "$tree" archive --format=tar HEAD | tar -x -C "$src_dir"
  (cd "$src_dir" && "${scrubbed[@]}" PATH="$realbin:/usr/bin:/bin" TMPDIR="$work/tmp" bun install --frozen-lockfile \
    >"$evidence/logs/bun-install-$commit.log" 2>&1) || fail "bun install in the export of $tree failed; see $evidence/logs/bun-install-$commit.log"
  : >"$src_dir/.installed"
}
install_pair() {
  local profile=$1 src=$2 pkg
  for pkg in pi-envoy pi-legion; do
    "${scrubbed[@]}" PATH="$realbin:/usr/bin:/bin" TMPDIR="$work/tmp" XDG_CONFIG_HOME="$work/xdg/config" \
      XDG_DATA_HOME="$work/xdg/data" XDG_CACHE_HOME="$work/xdg/cache" \
      bash "$src/scripts/e2e/lib/install-plugin-profile.sh" --package "$pkg" --profile "$profile" --home "$omp_home" \
      --dest "$work/plugins/$profile/$pkg" --omp-path "$omp_bin" >>"$evidence/logs/install-$profile.log" 2>&1 ||
      fail "the install of $pkg into profile $profile failed; see $evidence/logs/install-$profile.log"
  done
}
omp_in() {
  local profile=$1
  shift
  (cd "$work/tmp" && "${scrubbed[@]}" HOME="$omp_home" PATH="$realbin:/usr/bin:/bin" OMP_PROFILE="$profile" TMPDIR="$work/tmp" \
    XDG_CONFIG_HOME="$work/xdg/config" XDG_DATA_HOME="$work/xdg/data" XDG_CACHE_HOME="$work/xdg/cache" "$omp_bin" "$@")
}
profile_models() {
  local agent=$omp_home/.omp/profiles/$1/agent role
  mkdir -p "$agent"
  yq '... comments="" | {"providers": .providers}' "$models_file" >"$agent/models.yml"
  {
    printf 'enabledModels:\n  - %s/*\nmodelRoles:\n' "${model%%/*}"
    for role in default smol slow vision plan commit tiny task advisor review oracle deep designer; do printf '  %s: %s\n' "$role" "$model"; done
  } >"$agent/config.yml"
  omp_setup_wizard_off "$agent/config.yml"
}
contract_of() { jq -r '.legion.daemonApiVersion' "$omp_home/.omp/profiles/$1/plugins/node_modules/@sjawhar/pi-legion/package.json"; }
make_profiles() {
  local profile pkg version answer
  mkdir -p "$work/tmp" "$work/npm" "$work/xdg/config" "$work/xdg/data" "$work/xdg/cache"
  HOME_REAL=$HOME make_omp_home "$omp_home" >>"$evidence/logs/omp-home.log" 2>&1 || fail "make_omp_home failed"
  for profile in b0 b2 noask0 noask2 older; do profile_models "$profile"; done
  # The control of both PRs, an agent that never asks: readTaskOf, the plugin's one read of
  # claims/task, answers nothing without asking, and armReminder arms nothing, so the plugin
  # neither asks for its task nor reminds its agent, and its reports name no next reminder (a
  # reported wake would explain the agent's quiet to an old daemon's silence sweep,
  # ReportExplainsQuiet). Such an agent between turns without its task is what the old sweep sent
  # a task to unasked (control B on B0, profile noask0 from B0's tree), and what B2 leaves without
  # one (control A, profile noask2 from B2's tree: each speaks its own daemon's contract).
  # The tree with its installed dependencies is gigabytes of small files: a reflink copy shares
  # their blocks (each write after it is the copy's own), where the filesystem has reflinks.
  export_tree "$b0_tree"
  install_pair b0 "$src_dir"
  cp -a --reflink=auto "$src_dir" "$work/src-noask0"
  plant_noask "$work/src-noask0"
  install_pair noask0 "$work/src-noask0"
  export_tree "$b2_tree"
  install_pair b2 "$src_dir"
  cp -a --reflink=auto "$src_dir" "$work/src-noask2"
  plant_noask "$work/src-noask2"
  install_pair noask2 "$work/src-noask2"
  for pkg in pi-envoy pi-legion; do
    [ "$pkg" = pi-envoy ] && version=$older_envoy_version || version=$older_legion_version
    # npm finds its node beside its own real path, not beside a link to it.
    (cd "$work/npm" && npm_dir=$(dirname "$(readlink -f "$realbin/npm")") &&
      "${scrubbed[@]}" HOME="$work/npm" PATH="$npm_dir:/usr/bin:/bin" "$npm_dir/npm" pack -q "@sjawhar/$pkg@$version" >>"$evidence/logs/npm-pack.log" 2>&1) ||
      fail "npm pack @sjawhar/$pkg@$version failed; see $evidence/logs/npm-pack.log"
    mkdir -p "$work/plugins/older/$pkg"
    tar xzf "$work/npm/sjawhar-$pkg-$version.tgz" -C "$work/plugins/older/$pkg" --strip-components=1
    omp_in older plugin install "$work/plugins/older/$pkg" >>"$evidence/logs/install-older.log" 2>&1 ||
      fail "omp plugin install of $pkg@$version into profile older failed"
  done
  for profile in b0 b2 noask0 noask2 older; do
    note "profile $profile: pi-legion $(jq -r .version "$omp_home/.omp/profiles/$profile/plugins/node_modules/@sjawhar/pi-legion/package.json") contract $(contract_of "$profile")"
  done
  [ "$(contract_of older)" -lt "$(contract_of b0)" ] && [ "$(contract_of older)" -lt "$(contract_of b2)" ] ||
    fail "the older pair's contract $(contract_of older) is not below b0's $(contract_of b0) and b2's $(contract_of b2): PR 2 would not read it as an older plugin"
  # A daemon relaunches a session whose plugin speaks another contract than its own, so at the swap
  # B2 relaunches what B0 launched when the two differ; issue Y, whose agents case A and case B
  # read, is opened on B2 alone for that reason.
  note "B0's plugin speaks contract $(contract_of b0), B2's $(contract_of b2)"
  answer=$(omp_in b0 -p 'Reply with the single word ok' 2>>"$evidence/logs/omp-check.log") || fail "one omp turn under profile b0 failed; see $evidence/logs/omp-check.log"
  note "one omp turn under profile b0 answered: $answer"
}

# plant_noask TREE: the no-ask control in TREE's phase-reminder.ts (make_profiles says what it is).
plant_noask() {
  python3 - "$1/packages/pi-shared/src/phase-reminder.ts" <<'EOF' || fail "the no-ask control could not be planted in $1"
import re, sys
path = sys.argv[1]
text = open(path).read()
plants = [
    (r"(const readTaskOf = async \(claim: ClaimCapability\)[^{]*\{\n)", "    if (claim !== null) return undefined; // the no-ask control\n"),
    (r"(const armReminder = \(lastText: string, delayMs: number\): void => \{\n)", "    if (delayMs >= 0) return; // the no-ask control: no reminder, no wake\n"),
]
for pattern, line in plants:
    head = re.compile(pattern)
    found = head.findall(text)
    if len(found) != 1:
        sys.exit("phase-reminder.ts holds %r %d times, not once" % (pattern, len(found)))
    text = head.sub(lambda m: m.group(1) + line, text)
open(path, "w").write(text)
EOF
}

# ---- the scenario's reads ---------------------------------------------------------------------------
# marker TASK: the words of a task's prompt that name its task, whatever its phase word and whether
# its step has a key (`implementer.` or `implementer:d.`).
marker() { printf 'Task: %s. Step 1 of 1: implementer' "$1"; }
# claim_of ISSUE TASK: the newest claim that works TASK.
claim_of() {
  db "select token from claims where issue='$1' and (session_agent like 'step:%:$2' or start_plan_task='$2') order by updated_at desc nulls last, token desc limit 1" 2>/dev/null ||
    db "select token from claims where issue='$1' and (session_agent like 'step:%:$2' or start_plan_task='$2') order by token desc limit 1"
}
session_of() { db "select coalesce(session,'') from claims where token='$1'"; }
# key_claim ISSUE KEY: the newest claim of ISSUE's agent of KEY (plan.Agent.ID's `key:<key>`), which
# works each task of that key in turn.
key_claim() { db "select token from claims where issue='$1' and session_agent='key:$2' order by token desc limit 1"; }
# user_prompts_of TASK: the entries that bring TASK's prompt as a send of the daemon's (a user
# message), not as the Legion plugin's answer to its ask.
user_prompts_of() {
  grep -rh --include='*.jsonl' -F "$(marker "$1")" "$omp_home/.omp/profiles" 2>/dev/null | grep -c '"role":"user"' || true
}
# lost_delivery TASK: the delivery id the seam lost at the first send of TASK (stagefault.LostLine).
lost_delivery() {
  jq -rR --arg t "$1" 'fromjson? | select(.msg=="stagefault: lost a send of a task on its way to the session" and .plan_task==$t and .send=="first") | .delivery' \
    "$evidence"/logs/daemon_*.log 2>/dev/null | awk 'NR==1'
}
# prompts_of TASK: the entries of every session file of the run that bring TASK's prompt to its
# agent: a user message (a send of the daemon's) or a custom message the Legion plugin put in front
# of the agent (the task its ask was answered, customType legion-phase-reminder).
prompts_of() {
  grep -rh --include='*.jsonl' -F "$(marker "$1")" "$omp_home/.omp/profiles" 2>/dev/null | grep -cE '"role":"user"|"type":"custom_message"' || true
}
files_of() { grep -rl --include='*.jsonl' -F "$(marker "$1")" "$omp_home/.omp/profiles" 2>/dev/null || true; }
# withheld_of ISSUE TASK: the user entries holding the seam's withheld text in the session file of
# the newest claim that works TASK, the turns a dropped send started.
withheld_of() {
  local file
  file=$(db "select session_file from claims where token='$(claim_of "$1" "$2")'" 2>/dev/null)
  [ -n "$file" ] && [ -f "$file" ] || { printf '0'; return; }
  grep -F "$withheld" "$file" | grep -c '"role":"user"' || true
}
snapshot() {
  local label=$1 dir=$evidence/captures/$1 task issue
  mkdir -p "$dir"
  date -u +%FT%TZ >"$dir/at"
  # A read that fails (a column a build's store does not have yet) keeps its error as the file's
  # content and stops nothing: a snapshot records, it decides no step of the run.
  db "select c.token, c.state, c.session, c.session_agent, c.start_plan_task, c.plugin_contract, d.delivery_id, d.plan_task, d.queued_at, d.delivered_at, d.confirmed_at, d.wait_id from claims c left join pending_task_deliveries d on d.claim_token=c.token where c.issue in ('${issue_x:-}','${issue_y:-}','${issue_z:-}','${issue_w:-}') order by c.token" \
    >"$dir/claims.tsv" 2>&1 || true
  claims_json >"$dir/claims.json" 2>&1 || true
  # The daemon's record of each step: an open run is a step the daemon still holds its agent to,
  # the attempt (starts) its task is, and any wait an agent declared.
  db "select issue, task, kind, place, starts, claim, run, started_at, declared_wait from step_starts where issue in ('${issue_x:-}','${issue_y:-}','${issue_z:-}','${issue_w:-}') order by issue, task, kind, place" \
    >"$dir/steps.tsv" 2>&1 || true
  # The plugin floor a held task needs (PR 2's column; an error before B2 has migrated the store).
  db "select claim_token, delivery_id, plan_task, plugin_contract_floor from pending_task_deliveries order by claim_token" \
    >"$dir/floors.tsv" 2>&1 || true
  # One line per task: the prompts holding its task's text (the daemon's sends and the plugin's
  # answers), those of them that are the daemon's own sends, the turns of its claim's session that
  # read the withheld text instead, and the session files holding its task's text.
  for task in x-silent x-wrong z-old w1 w2 d1 d2 n1 n2; do
    issue=${issue_y:-}
    [[ $task == x-* ]] && issue=${issue_x:-}
    [[ $task == z-* ]] && issue=${issue_z:-}
    [[ $task == w* ]] && issue=${issue_w:-}
    printf '%s\t%s\t%s\t%s\t%s\n' "$task" "$(prompts_of "$task")" "$(user_prompts_of "$task")" "$(withheld_of "$issue" "$task")" "$(files_of "$task" | tr '\n' ' ')"
  done >"$dir/prompts.tsv"
  cp "$work/faults.json" "$dir/faults.json"
  note "snapshot $label: $dir"
}
# Each daemon's service name is a shell name (start_process sets <name>_pid), so its log is
# logs/daemon_<build>.log.
log_lines() { grep -hF "$1" "$evidence"/logs/daemon_*.log 2>/dev/null || true; }

# ---- the issue and its plan -----------------------------------------------------------------------
# create_issue TITLE PLAN: the issue with its spec and its plan document, admitted (todo); it sets
# opened_key, opened_plan and opened_spec. register_plan_and_gate then has its architect register
# the plan and the spec's gate on the run's word (no other party may register a plan); the gate
# opens at once under the design gate off, and the plan's tasks start.
create_issue() {
  local title=$1 plan=$2 answer
  opened_key=$(person POST issues "$(jq -cn --arg p "$project" --arg t "$title" --arg s "# $title"$'\n\nA single-node check. The plan names the work.' \
    '{project:$p,title:$t,labels:["legion"],spec:$s,force:true}')" | jq -er .key) || fail "Dispatch made no issue"
  # A need names its block by the issue's own plan.md (task_block's @KEY@).
  plan=${plan//@KEY@/$opened_key}
  printf '%s\n' "$plan" >"$evidence/captures/plan-$opened_key.md"
  answer=$(person POST "issues/$opened_key/artifacts" "$(jq -cn --arg c "$plan" '{name:"plan.md",content:$c}')" 2>&1) || true
  printf '%s\n' "$answer" >"$evidence/captures/plan-upload-$opened_key.json"
  opened_plan=$(jq -er '.artifact.id' <<<"$answer") || fail "Dispatch took no plan of $opened_key: $answer"
  opened_spec=$(person GET "issues/$opened_key" | jq -er .primary_artifact_id) || fail "$opened_key has no primary document"
  person PATCH "issues/$opened_key" '{"status":"todo"}' >/dev/null
}
register_plan_and_gate() {
  local key=$opened_key session answer body try
  until_true 900 "the architect of $key to be live" sh -c "'$legion_b0' state --json --config '$work/legion.yaml' 2>/dev/null | jq -e --arg i '$key' '.issues[\$i].architect.session // empty' >/dev/null"
  body="Call the legion tool twice, in this order, and nothing else: first {\"op\":\"register_plan\",\"issue\":\"$key\",\"artifactId\":\"$opened_plan\",\"version\":1}, then {\"op\":\"register_gate\",\"issue\":\"$key\",\"artifactId\":\"$opened_spec\",\"version\":1}. If register_plan is refused, do not call register_gate: reply with the refusal and end your turn. Do not edit the plan. Then end your turn."
  # A live claim's session may reach Dispatch's roster a little after the daemon records it: the
  # message is tried for up to ten minutes, each refusal kept in logs/person-calls.log.
  for try in $(seq 20); do
    session=$(legion_cli state --json | jq -er --arg i "$key" '.issues[$i].architect.session')
    answer=$(person POST "issues/$key/messages" "$(jq -cn --arg s "$session" --arg b "$body" '{body:$b,target:("session:"+$s),delivery:"steer"}')") && break
    [ "$try" -lt 20 ] || fail "Dispatch did not take the message to $key's architect (session $session): $answer"
    sleep 30
  done
  note "issue $key: plan $opened_plan, spec $opened_spec, architect session $session"
}
# task_block ID TEXT [NEEDS...]: a plan_task block; each need is a block of the issue's own plan.md,
# by reference. A block with no needs is one implementer step. A block with needs is the plan's
# join: one reviewer step, which attests the work of each task it needs (a plan whose implementer
# no step attests is refused) and never starts here, since no task it needs completes. Command
# substitution strips a block's trailing newlines, so plan_of puts the blank line between blocks.
task_block() {
  local id=$1 text=$2 need refs='' steps=implementer
  shift 2
  for need in "$@"; do refs+="${refs:+ }dispatch://@KEY@/artifact/plan-md#b-$need"; done
  [ -z "$refs" ] || steps=reviewer
  printf ':::plan_task{#%s%s steps="%s"}\n%s\n:::\n' "$id" "${refs:+ needs=\"$refs\"}" "$steps" "$text"
}
# task_block_keyed ID STEPS TEXT [NEEDS...]: a plan_task block whose step words are STEPS, such as
# `implementer:d`, whose key makes one agent of every task that names it (plan.Agent).
task_block_keyed() {
  local id=$1 steps=$2 text=$3 need refs=''
  shift 3
  for need in "$@"; do refs+="${refs:+ }dispatch://@KEY@/artifact/plan-md#b-$need"; done
  printf ':::plan_task{#%s%s steps="%s"}\n%s\n:::\n' "$id" "${refs:+ needs=\"$refs\"}" "$steps" "$text"
}
# plan_of BLOCK...: a plan.md of the blocks, a blank line between each two.
plan_of() {
  local block text="# Plan"
  for block in "$@"; do text+=$'\n\n'"$block"; done
  printf '%s\n' "$text"
}
launched() { [ -n "$(claim_of "$1" "$2")" ] && [ -n "$(session_of "$(claim_of "$1" "$2")")" ]; }
# launched_key ISSUE KEY: ISSUE's agent of KEY has a claim with a session (a keyed claim records its
# agent, `key:<key>`, and no start plan task).
launched_key() { [ -n "$(key_claim "$1" "$2")" ] && [ -n "$(session_of "$(key_claim "$1" "$2")")" ]; }
write_faults() { jq -n "$1" >"$work/faults.json.tmp" && mv "$work/faults.json.tmp" "$work/faults.json"; note "faults: $(jq -c . "$work/faults.json")"; }

verdict() {
  printf '%-10s %-6s %s\n' "$1" "$2" "$3" | tee -a "$evidence/verdicts.txt"
}

# ---- the run ---------------------------------------------------------------------------------------
begin setup
(umask 077 && random_hex 24 >"$work/envoy-token" && printf 'Authorization: Bearer %s\n' "$(cat "$work/envoy-token")" >"$work/envoy-auth-header" &&
  random_hex 24 >"$work/dispatch-token" && printf 'X-Dispatch-User: person\n' >"$work/dispatch-human-header" &&
  random_hex 24 >"$work/operator-token" && random_hex 24 >"$work/postgres-password")
realbin=$(real_bin_path "$work/realbin" gh jj tmux bun npm node yq jq)
# git is no mise tool here: the system's own, the program itself.
[ -x /usr/bin/git ] && ln -sf /usr/bin/git "$realbin/git" || fail "no /usr/bin/git"
omp_bin=$(realpath -e "$(mise where "$(<"$b0_tree/.omp-pin")")/bin/omp") || fail "mise has no Oh My Pi $(<"$b0_tree/.omp-pin")"
svc=$work/svc
mkdir -p "$svc"
cp "$(build "$b0_tree" testhooks packages/envoy ./cmd/dispatch envoy-dispatch)" "$svc/envoy-dispatch"
cp "$(build "$b0_tree" "" packages/envoy ./cmd/dev-oidc-issuer dev-oidc-issuer)" "$svc/dev-oidc-issuer"
cp "$(build "${tools_tree:-$b0_tree}" "" packages/daemon ./internal/githubtest/cmd/standin standin)" "$svc/standin"
cp "$(build "${tools_tree:-$b0_tree}" "" packages/daemon ./internal/githubtest/cmd/ghshim ghshim)" "$svc/ghshim"
# Both daemons carry the seam (legion_stagefault) and the e2e build of their tree, as the PR heads'
# own staging builds are made.
legion_b0=$(build "$b0_tree" e2e,legion_stagefault packages/daemon ./cmd/legion legion)
legion_b2=$(build "$b2_tree" e2e,legion_stagefault packages/daemon ./cmd/legion legion)
b0_commit=$(git -C "$b0_tree" rev-parse HEAD) b2_commit=$(git -C "$b2_tree" rev-parse HEAD)
note "B0 $b0_commit ($legion_b0), B2 $b2_commit ($legion_b2), Oh My Pi $omp_bin, run $run_id, project $project"
# The text the seam sends in place of a dropped first task (stagefault.WithheldPrompt), from each
# build's own seam, which must agree: the evidence shows the agent read this and not its task.
withheld=$(sed -n 's/^const WithheldPrompt = "\(.*\)"$/\1/p' "$b0_tree/packages/daemon/internal/stagefault/stagefault.go")
[ -n "$withheld" ] || fail "B0's seam holds no WithheldPrompt: it drops a send to nowhere, which the daemon re-sends and fails"
[ "$withheld" = "$(sed -n 's/^const WithheldPrompt = "\(.*\)"$/\1/p' "$b2_tree/packages/daemon/internal/stagefault/stagefault.go")" ] ||
  fail "B2's seam withholds a first task with other text than B0's, or not at all"
printf '%s\n' "$withheld" >"$evidence/withheld-prompt.txt"
note "a dropped first task reaches its session as: $withheld"
silence_minutes=6
write_faults '{}'
start_postgres
start_issuer
start_envoy_compose
(cd "$b0_tree" && bun install --frozen-lockfile --ignore-scripts >"$evidence/logs/bun-install-broker.log" 2>&1) || true
dispatch_broker_start
start_dispatch
person POST projects "$(jq -cn --arg k "$project" '{key:$k,name:("single-node "+$k)}')" >/dev/null
person PUT "projects/$project/default-repository" "$(jq -cn --arg r "$repo" '{repo:$r}')" >/dev/null
make_profiles
start_standin
write_omp_wrapper

# Controls first. Issue X on B0, whose silence sweep runs at worker_silence_minutes (6):
#   x-wrong   the faults file drops x-ghost's first task, a task no plan has: x-wrong's first task
#             reaches its agent (the wrong-target control of the seam).
#   x-silent  first task withheld, on the noask0 profile, whose plugin neither asks for its task nor
#             reminds its agent nor reports a next reminder: it falls silent, and B0's sweep sends
#             it its task unsolicited once worker_silence_minutes pass, so case B's
#             no-unsolicited-delivery assertion fails on B0. (A plugin that reminds is never silent
#             to the sweep: a reminder runs a turn, and a reported wake explains the quiet,
#             workflow.ReportExplainsQuiet. Rehearsal 5 saw it: the older pair with its timers a day
#             out reported its wake, and B0 sent x-silent nothing for 26 minutes.)
begin control-b0
daemon_start daemon_b0 "$legion_b0" b0
plan_x=$(plan_of "$(task_block x-wrong 'Reply with one line that says TASK-RECEIVED x-wrong, and call no tool.')" \
  "$(task_block x-silent 'Reply with one line that says TASK-RECEIVED x-silent, and call no tool.')" "$(task_block x-join 'Join.' x-wrong x-silent)")
create_issue "single-node controls" "$plan_x"
issue_x=$opened_key
pin_silent="{issue:\"$issue_x\",plan_task:\"x-silent\",pi_legion:\"noask0\",pi_envoy:\"noask0\",contract:$(contract_of noask0),omp_profile:\"noask0\"}"
write_faults "{drop_first_task:[{issue:\"$issue_x\",plan_task:\"x-ghost\"},{issue:\"$issue_x\",plan_task:\"x-silent\"}],plugin_pins:[$pin_silent]}"
register_plan_and_gate
for task in x-wrong x-silent; do until_true 1200 "$task's claim to have a session" launched "$issue_x" "$task"; done
snapshot x-launched
x_launch=$SECONDS
until [ "$(prompts_of x-silent)" -ge 1 ] || [ $((SECONDS - x_launch)) -ge $(((silence_minutes + 20) * 60)) ]; do sleep 15; done
snapshot x-after-silence

# Issue Z on B0 (the older-plugin case), then B0 again (its control), then the swap to B2:
#   z-old     first task dropped, pinned to the older pair (case C). B2's boot step gives an older
#             plugin's worker its task as a start row, which needs the issue's admission slot, so
#             z-old stands in an issue of its own that no other agent's wait releases.
begin open-z
daemon_stop
silence_minutes=30
daemon_start daemon_b0_z "$legion_b0" b0
plan_z=$(plan_of "$(task_block z-old 'Reply with one line that says TASK-RECEIVED z-old, and call no tool.')" "$(task_block z-join 'Join.' z-old)")
create_issue "single-node older plugin" "$plan_z"
issue_z=$opened_key
note "issue $issue_z holds z-old, the older-plugin agent, alone: B2's boot step gives an older plugin's worker its task as a start row, which needs the issue's admission slot, so a worker of an issue released for another agent's wait waits for that slot by design; Z holds its slot"
pin_old="{issue:\"$issue_z\",plan_task:\"z-old\",pi_legion:\"@sjawhar/pi-legion@$older_legion_version\",pi_envoy:\"@sjawhar/pi-envoy@$older_envoy_version\",contract:$(contract_of older),omp_profile:\"older\"}"
write_faults "{drop_first_task:[{issue:\"$issue_x\",plan_task:\"x-silent\"},{issue:\"$issue_z\",plan_task:\"z-old\"}],plugin_pins:[$pin_silent,$pin_old]}"
register_plan_and_gate
until_true 1200 "z-old's claim to have a session" launched "$issue_z" z-old
sleep 60
snapshot z-launched

# Case C's control: B0 again, with no boot step for an older plugin's session.
begin control-c
daemon_stop
daemon_start daemon_b0_restart "$legion_b0" b0
sleep 120
snapshot c-control-b0-restart

# The swap: B2 on the same store, state directory and port; the panes keep running, and B2
# relaunches each one whose plugin speaks another contract than its own. z-old is no longer pinned
# or dropped, so B2's boot step may give it its task.
begin swap-b2
old_claim=$(claim_of "$issue_z" z-old) old_session=$(session_of "$old_claim")
write_faults "{drop_first_task:[{issue:\"$issue_x\",plan_task:\"x-silent\"}],plugin_pins:[]}"
daemon_stop
silence_minutes=6
daemon_start daemon_b2 "$legion_b2" b2
snapshot b2-booted
# Case C's outcome: z-old's task from B2's boot step, within 20 minutes of the swap (a miss is the
# verdict's, not the run's end).
z_swap=$SECONDS
until [ "$(prompts_of z-old)" -ge 1 ] || [ $((SECONDS - z_swap)) -ge 1200 ]; do sleep 20; done
snapshot b2-booted-z

# Issues W and Y (v125 of v-silence-sweep), opened on B2 alone, so their agents are B2's launches
# and no swap touches them. An agent of a key (plan.Agent's `key:<key>`) works its key's tasks in
# turn on one claim and one session: its first work comes in its start prompt, and its next work is
# what the plan its architect registered assigns it, which the daemon sends that claim once the
# first is complete (handoff_complete).
#   W: w1 then w2 (key w). w2 declares a wait of --wait-minutes (case B: no repeat before its time).
#   Y: d1 then d2 (key d); n1 then n2 (key n, on noask2: never asks). Every send of d2 and of n2 is
#      lost on its way to the session (lose_task), so each agent sits between turns without its next
#      work while the daemon holds the request outstanding. d's plugin asks (case A: answered the
#      stored request, D3); n's never does (control A).
# W is an issue of its own: a declared wait gives its issue's admission slot back, and a step start
# waits for a slot, so Y's next requests stand apart from w's wait.
begin open-wy
first_work() {
  printf '%s' "Your first work: in your working copy, add the file $1.txt holding the single line $1, commit it, and push your branch to origin. Open a pull request of your branch onto main with exactly: gh api -X POST repos/$repo/pulls -f head=<your branch> -f base=main -f title=$1 -f body=$1. Then call the legion tool with op handoff_complete, summary \"$1 done\", and report, a JSON string, {\"head\": \"<the full id of the commit you pushed>\", \"note\": \"$1\"}. Then end your turn."
}
plan_w=$(plan_of "$(task_block_keyed w1 implementer:w "$(first_work w1)")" \
  "$(task_block_keyed w2 implementer:w "Your next work: call the legion tool with {\"op\":\"declare_wait\",\"waiting_on\":\"single-node wait check\",\"wake_at\":\"<the output of: date -u -d '+$wait_minutes minutes' +%Y-%m-%dT%H:%M:%SZ>\"}. Then end your turn." w1)" \
  "$(task_block w-check 'Check.' w1 w2)")
create_issue "single-node wait" "$plan_w"
issue_w=$opened_key
register_plan_and_gate
plan_y=$(plan_of "$(task_block_keyed d1 implementer:d "$(first_work d1)")" \
  "$(task_block_keyed d2 implementer:d 'Your next work: reply with one line that says TASK-RECEIVED d2, and call no tool.' d1)" \
  "$(task_block_keyed n1 implementer:n "$(first_work n1)")" \
  "$(task_block_keyed n2 implementer:n 'Your next work: reply with one line that says TASK-RECEIVED n2, and call no tool.' n1)" \
  "$(task_block y-check 'Check.' d1 d2 n1 n2)")
create_issue "single-node plugin ask" "$plan_y"
issue_y=$opened_key
# n's claim is an agent of a key, which names no plan task at its launch: the pin names its agent.
pin_noask="{issue:\"$issue_y\",agent:\"key:n\",pi_legion:\"noask2\",pi_envoy:\"noask2\",contract:$(contract_of noask2),omp_profile:\"noask2\"}"
write_faults "{drop_first_task:[{issue:\"$issue_x\",plan_task:\"x-silent\"}],lose_task:[{issue:\"$issue_y\",plan_task:\"d2\"},{issue:\"$issue_y\",plan_task:\"n2\"}],plugin_pins:[$pin_noask]}"
register_plan_and_gate
until_true 1200 "w's claim to have a session" launched_key "$issue_w" w
for key in d n; do until_true 1200 "$key's claim to have a session" launched_key "$issue_y" "$key"; done
y_launch_at=$(date -u +%s)
w_claim=$(key_claim "$issue_w" w) d_claim=$(key_claim "$issue_y" d) n_claim=$(key_claim "$issue_y" n)
d_session=$(session_of "$d_claim")
note "agents: w $w_claim, d $d_claim (session $d_session), n $n_claim"
# Each next request lost at its first send: the agent between turns without its new work, the
# request outstanding (claims.tsv: the delivery pending, unconfirmed; steps.tsv: the step open).
until [ -n "$(lost_delivery d2)" ] || [ $(($(date -u +%s) - y_launch_at)) -ge 2400 ]; do sleep 15; done
d_lost=$(lost_delivery d2)
snapshot d2-lost
note "d2's next request $d_lost lost at its first send; d holds it outstanding (captures/d2-lost)"
until_true 2400 "w2 to declare its wait" sh -c "grep -hF '\"wait: declared\"' '$evidence'/logs/daemon_*.log | grep -qF '$w_claim'"
w_declared_at=$(date -u +%s)
snapshot w-declared
until [ "$(prompts_of d2)" -ge 1 ] || [ $(($(date -u +%s) - y_launch_at)) -ge 3600 ]; do sleep 20; done
snapshot d2-asked
wake_text=$(db "select declared_wait->>'wakeAt' from step_starts where claim='$w_claim' and declared_wait is not null limit 1" 2>/dev/null || true)
wake_at=$(date -u -d "$wake_text" +%s 2>/dev/null || echo $((w_declared_at + wait_minutes * 60)))
note "w's wait wakes at $(date -u -d "@$wake_at" +%FT%TZ) ($wake_text)"
# Case B is judged on the record a minute before the time w's wait named: what reached it after
# that time is no repeat before it.
until [ "$(date -u +%s)" -ge $((wake_at - 60)) ]; do sleep 30; done
snapshot before-wake
until [ "$(date -u +%s)" -ge $((wake_at + 60)) ]; do sleep 30; done
snapshot wait-end

# ---- verdicts ---------------------------------------------------------------------------------------
begin verdicts
# Each verdict reads the record; a read that fails costs its own verdict, never the ones after it.
set +e
: >"$evidence/verdicts.txt"
grep -hF 'api: answered a claim' "$evidence"/logs/daemon_*.log >"$evidence/captures/receipts.jsonl" || true
grep -hF 'stagefault:' "$evidence"/logs/daemon_*.log >"$evidence/captures/stagefault.jsonl" || true
grep -hiF 'silent' "$evidence"/logs/daemon_*.log >"$evidence/captures/silence-lines.jsonl" || true
receipts_of() { grep -F "\"$1\"" "$evidence/captures/receipts.jsonl" | grep -c '"delivery"' || true; }
# snapshot_prompts LABEL TASK: TASK's prompt count in snapshot LABEL.
snapshot_prompts() { awk -F'\t' -v t="$2" '$1==t{print $2}' "$evidence/captures/$1/prompts.tsv"; }
x_silent=$(claim_of "$issue_x" x-silent)
[ "$(prompts_of x-wrong)" -ge 1 ] && ! grep -qF '"x-wrong"' "$evidence/captures/stagefault.jsonl" &&
  verdict wrong-tgt PASS "a drop of x-ghost hit no other task: x-wrong's first task reached its agent ($(files_of x-wrong | awk 'NR==1'))" ||
  verdict wrong-tgt FAIL "x-wrong's prompt count $(prompts_of x-wrong); seam lines naming x-wrong: $(grep -cF '"x-wrong"' "$evidence/captures/stagefault.jsonl")"
# Control B is judged on B0's window alone (the x-after-silence snapshot, B0's own receipts):
# after the swap B2 relaunches x-silent onto the current plugin, which asks.
x_silent_b0_receipts=$(grep -hF "\"claim\":\"$x_silent\"" "$evidence"/logs/daemon_b0.log | grep -cF 'answered a claim' || true)
if [ "$(snapshot_prompts x-after-silence x-silent)" -ge 1 ] && [ "$x_silent_b0_receipts" -eq 0 ]; then
  verdict control-B FAILS "as required: on B0 the agent that never asks ($x_silent) got its task unsolicited (sweep: $(grep -hF '"issue":"'"$issue_x"'"' "$evidence"/logs/daemon_b0.log | grep -F 'found silent' | awk 'NR==1')), so no-unsolicited-delivery fails"
else
  verdict control-B HOLDS "B0 sent x-silent no task in the window (prompts $(snapshot_prompts x-after-silence x-silent), B0 receipts $x_silent_b0_receipts): the control did not fail"
fi
# Case A: d's first answer from the daemon is D3 under the delivery id the seam lost (the stored
# request, its attempt), d2's text reached the same session only by the plugin (no send of the
# daemon's reached it), and no launch of d's claim came between. The daemon re-sends the lost
# request about every 30 s, and the seam loses each of them (stagefault's LostLine names every
# send and its delivery id): the record holds every send of the daemon's lost and the one arrival
# a custom message of the plugin's (legion-phase-reminder) at the answer's time, so the arrival is
# the answer's, not a re-send getting through. captures/case-a-arrival.txt holds those lines.
d_now=$(session_of "$d_claim")
d_answer=$(jq -cR --arg c "$d_claim" 'fromjson? | select(.msg=="api: answered a claim'"'"'s ask for its task" and .claim==$c and .rule!="D6")' "$evidence"/logs/daemon_b2.log | awk 'NR==1')
d_rule=$(jq -r '.rule // ""' <<<"${d_answer:-null}") d_delivery=$(jq -r '.delivery // ""' <<<"${d_answer:-null}")
d_launches=$(jq -cR --arg c "$d_claim" 'fromjson? | select(.claim==$c and (.msg|test("relaunch|resuming a recorded|launched";"i")))' "$evidence"/logs/daemon_b2.log | wc -l)
d_lost_sends=$(jq -cR --arg d "${d_lost:-none}" 'fromjson? | select(.msg=="stagefault: lost a send of a task on its way to the session" and .delivery==$d)' "$evidence"/logs/daemon_b2.log | wc -l)
d_arrival=$(grep -rh --include='*.jsonl' -F "$(marker d2)" "$omp_home/.omp/profiles" 2>/dev/null | grep -E '"role":"user"|"type":"custom_message"' |
  jq -rc '[.timestamp, .type, (.customType // .message.role // "")] | @tsv' | sort | awk 'NR==1')
{
  printf 'lost delivery: %s\nlost sends of it (every daemon send): %s\n' "$d_lost" "$d_lost_sends"
  jq -cR --arg d "${d_lost:-none}" 'fromjson? | select(.msg=="stagefault: lost a send of a task on its way to the session" and .delivery==$d) | {time, delivery, send}' "$evidence"/logs/daemon_b2.log | awk 'NR<=3'
  printf 'first answer: %s\nfirst arrival of d2 in a session file (time, type, customType or role): %s\n' "${d_answer:-none}" "${d_arrival:-none}"
  printf "daemon sends of d2 that reached a session (user messages): %s\nd's session: %s -> %s\n" "$(user_prompts_of d2)" "$d_session" "$d_now"
  # The plugin's word that the turn its answer started carries that task, which confirms the
  # delivery by that turn; and every later answer to d's asks (D4 while d2's step stays open).
  printf 'carried (the delivery confirmed by the turn the answer started):\n'
  jq -cR --arg c "$d_claim" 'fromjson? | select(.claim==$c and (.msg|test("carries the task its ask was answered"))) | {time, msg, delivery}' "$evidence"/logs/daemon_b2.log | awk 'NR<=2'
  printf "every answer to d's asks:\n"
  jq -cR --arg c "$d_claim" 'fromjson? | select(.msg=="api: answered a claim'"'"'s ask for its task" and .claim==$c) | {time, rule, delivery, task_attempt}' "$evidence"/logs/daemon_b2.log
} >"$evidence/captures/case-a-arrival.txt"
if [ -n "$d_lost" ] && [ "$d_rule" = D3 ] && [ "$d_delivery" = "$d_lost" ] && [[ $d_arrival == *custom_message*legion-phase-reminder* ]] &&
  [ "$(prompts_of d2)" -ge 1 ] && [ "$(user_prompts_of d2)" -eq 0 ] && [ "$d_now" = "$d_session" ]; then
  verdict case-A PASS "d's plugin asked; B2 answered $d_answer; d2 first reached session $d_session as $d_arrival, by the answer: all $d_lost_sends daemon sends of $d_lost were lost and none reached a session; launch lines for the claim: $d_launches"
else
  verdict case-A FAIL "lost $d_lost ($d_lost_sends lost sends); first answer ${d_answer:-none}; first arrival ${d_arrival:-none}; d2 daemon sends that reached $(user_prompts_of d2); session $d_session -> $d_now"
fi
# Control A holds its premise only where n's launch ran the no-ask plugin (the seam's pin line for
# n's claim) and no ask of n's reached the daemon (no receipt names n's claim).
n_lost=$(lost_delivery n2)
n_pinned=$(jq -cR --arg c "$n_claim" 'fromjson? | select(.msg=="stagefault: the launch installs the pinned plugin pair" and .claim==$c)' "$evidence"/logs/daemon_b2.log | wc -l)
n_asks=$(jq -cR --arg c "$n_claim" 'fromjson? | select(.msg=="api: answered a claim'"'"'s ask for its task" and .claim==$c)' "$evidence"/logs/daemon_b2.log | wc -l)
if [ "$n_pinned" -eq 0 ] || [ "$n_asks" -ne 0 ]; then
  verdict control-A INVALID "n's premise failed: pin lines for its claim $n_pinned (want at least 1), ask receipts $n_asks (want 0)"
elif [ -n "$n_lost" ] && [ "$(prompts_of n2)" -eq 0 ]; then
  verdict control-A FAILS "as required: n (noask2, pinned at launch) never asked; its next request $n_lost was lost at every send and n2 had not reached it $(( ($(date -u +%s) - y_launch_at) / 60 )) minutes after launch, past the former silence deadline"
else
  verdict control-A HOLDS "n2 lost ${n_lost:-never}; n2 entries $(prompts_of n2) though n never asked"
fi
b2_silence=$(grep -hiF 'silent' "$evidence"/logs/daemon_b2.log | grep -ciE 'found silent|worker-silent' || true)
# The daemon's own sends of d2 and n2 after their loss are the outstanding request's retries, each
# naming the one delivery id; a send because of silence would be a new start or a new delivery.
lost_ids=$(jq -rR 'fromjson? | select(.msg=="stagefault: lost a send of a task on its way to the session") | .plan_task+"="+.delivery' "$evidence"/logs/daemon_b2.log | sort -u | tr '\n' ' ')
d2_starts=$(db "select coalesce(max(starts),0) from step_starts where issue='$issue_y' and task in ('d2','n2')" 2>/dev/null || echo '?')
[ "$(snapshot_prompts before-wake w2)" -eq 1 ] && [ "$b2_silence" -eq 0 ] && [ "$(snapshot_prompts before-wake n2)" -eq 0 ] && [ "$d2_starts" = 1 ] &&
  [ "$(wc -w <<<"$lost_ids")" -eq 2 ] &&
  verdict case-B PASS "B2 sent no task because of silence (no silence line; the lost sends name one delivery each: $lost_ids; d2/n2 step starts $d2_starts); w had 1 prompt of w2 a minute before its wake time, n none" ||
  verdict case-B FAIL "before the wake: w2 prompts $(snapshot_prompts before-wake w2), n2 prompts $(snapshot_prompts before-wake n2); B2 silence lines $b2_silence; lost ids $lost_ids; d2/n2 starts $d2_starts"
[ "$(awk -F'\t' '$1=="z-old"{print $2}' "$evidence/captures/c-control-b0-restart/prompts.tsv")" = 0 ] &&
  verdict control-C FAILS "as required: after B0's restart z-old (older plugin, contract $(contract_of older)) still had no task" ||
  verdict control-C HOLDS "z-old had its task before B2"
[ "$(prompts_of z-old)" -ge 1 ] &&
  verdict case-C PASS "after the swap B2 gave z-old its task: claim $old_claim session $old_session -> $(session_of "$(claim_of "$issue_z" z-old)"), files $(files_of z-old | tr '\n' ' ')" ||
  verdict case-C FAIL "z-old has no task after the swap"
note "verdicts: $evidence/verdicts.txt"
