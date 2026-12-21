# shellcheck shell=bash disable=SC2154 # the variables below are the caller's (see the header)
# The harness the five live two-builds proofs share: scripts/e2e/dispatch-two-builds.sh,
# scripts/e2e/dispatch-search-two-builds.sh, scripts/e2e/dispatch-historical-search-two-builds.sh,
# scripts/e2e/dispatch-references-two-builds.sh and
# scripts/e2e/dispatch-cosine-retirement-two-releases.sh, each of which runs the `envoy-dispatch`
# binary of an older commit beside this checkout's against one PostgreSQL, the way a rolling
# release serves both at once. Everything here belongs to all of
# them — the --base-commit argument, the sweep of what a pane exports, the teardown, the HTTP call,
# the prerequisites, the build of both binaries (stamped with their commits for the
# historical-search and cosine-retirement proofs, which read each build's commit back), the reset
# of the database's `public` schema, the fake Envoy and the start of a server — so a fix to the
# loopback guard or to the reset lands in one place. Each proof keeps its own header, its own
# ports, its own seed and its own cases.
#
# Each build presents packages/dispatch/e2e/fake-listener-account-token as its identity at the fake
# Envoy, which checks no bearer, as packages/dispatch/e2e/run-server.sh does: a Dispatch with no
# identity refuses every send before it calls the listener.
#
# Sourced, never run. It sources lib/rig.sh and lib/run-verdict.sh itself, so a proof sources this
# alone. Before it does, the caller sets what lib/rig.sh asks of it —
#   root           the checkout
#   evidence       empty; two_builds_build sets it to the work directory
#   timeout_hook   empty, or a function a timed-out until_true runs before it fails
# — and defines note and fail (which exits). cleanup below also reads two of the caller's own:
#   check          the check a failure is reported at
#   started        $SECONDS when the run began
# and the caller sets its three ports, base_port, head_port and envoy_port, before it calls
# anything here: each empty, so the run holds one the kernel chooses (two_builds_identity holds
# the two builds' with lib/held-port.py keepers, which hand each server the listening socket, and
# two_builds_fake_envoy reads the fake Envoy's from its own report), or a port to use as given,
# which must lie below the machine's ephemeral port range (lib/port-range.sh). A fixed port in
# that range is one a client socket of the run itself can hold: a gVisor pod's range is
# 16000-65535. The caller's last statement is run_end (lib/run-verdict.sh), after its last check:
# cleanup prints PASS only for a run that reached it.
#
# What this sets for the caller: base_commit and database_url, work and the pids fake_envoy_pid,
# base_pid and head_pid (two_builds_setup), base_sha (two_builds_prerequisites), and agent_token,
# signin_key, base_url and head_url (two_builds_identity). call sends to target_url, which the
# caller sets to the build it is talking to, and waits call_seconds for an answer, which the
# caller may set; it is 20 here. sign_in and call_person do the same as a person.
#
# A proof calls these in the order they stand in below: two_builds_setup once, then
# two_builds_prerequisites, two_builds_build, two_builds_reset_database, two_builds_fake_envoy
# and two_builds_identity, each inside a check of its own, and start_server for each build. The
# names a proof's own body reads — call, json_field, start_server and cleanup — are the ones
# those parts already had. A proof that starts a third server through start_server, on a port
# variable of its own left empty, holds that port first with two_builds_hold.

# shellcheck source-path=SCRIPTDIR source=rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=port-range.sh
. "$root/scripts/e2e/lib/port-range.sh"

# How long one call waits for an answer. A proof whose reads take longer sets its own.
call_seconds=20

# two_builds_setup LABEL ARGUMENT... reads the run's arguments and its database URL, drops what no
# process the run starts may inherit, and arms the teardown. LABEL is the run's name in cleanup's
# last line ("dispatch two builds e2e"), which is the one thing the proofs' teardowns differ in.
two_builds_setup() {
  run_label=$1
  shift
  # The proof's own inputs, read before the sweep below drops every DISPATCH_* variable.
  base_commit=''
  while [ $# -gt 0 ]; do
    case "$1" in
      --base-commit)
        [ $# -ge 2 ] || fail "--base-commit takes the commit the base build is built from"
        base_commit=$2
        shift 2
        ;;
      --base-commit=*)
        base_commit=${1#--base-commit=}
        shift
        ;;
      *) fail "unknown argument '$1': this script takes --base-commit <rev> alone" ;;
    esac
  done
  database_url=${DATABASE_URL:-}

  # A Legion pane exports the real listener (ENVOY_URL), the real Dispatch (DISPATCH_URL,
  # DISPATCH_TOKEN_FILE) and an nkey for the real NATS; nothing this run starts inherits any of it.
  # PGHOSTADDR, PGSERVICE and PGSERVICEFILE go with them: require_loopback_dsn in
  # scripts/e2e/lib/loopback-dsn.sh says why a caller of the loopback guard clears the three.
  local name
  local -a inherited
  mapfile -t inherited < <(compgen -e)
  for name in "${inherited[@]}"; do
    case "$name" in
      DISPATCH_* | ENVOY_* | NATS_* | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$name" ;;
    esac
  done

  # The work directory is made once the prerequisites hold, so a refused run leaves nothing behind.
  work=''
  fake_envoy_pid=''
  base_pid=''
  head_pid=''
  target_url=''
  agent_token=''
  # A proof sets this to its own teardown function before anything can fail; cleanup runs it first.
  cleanup_hook=${cleanup_hook:-}
  # The keeper of each held port by the port it holds (two_builds_hold), and the keepers' pids,
  # which cleanup stops after the servers.
  declare -gA two_builds_kept=()
  base_port_keeper_pid=''
  head_port_keeper_pid=''

  trap 'cleanup "$?"' EXIT
  trap 'cleanup 130' INT
  trap 'cleanup 143' TERM
}

# cleanup stops what the run started and prints the run's last line through lib/run-verdict.sh,
# which exits with rc: the script's own status for EXIT, 128 plus the signal's number for INT and
# TERM. PASS needs rc 0 and the caller's run_end, so a run that a HUP ended, whose EXIT trap reads
# 0, reads FAIL as an interrupted run does. The work directory goes with a pass.
#
# A proof that starts processes of its own beyond the base, the head and the fake Envoy names a
# function in cleanup_hook, which runs first, before this stops those three: the retirement proof's
# reader release and maintenance session go that way (empty by default, like timeout_hook).
cleanup() {
  local rc=$1
  trap - EXIT INT TERM
  set +e
  [ -z "$cleanup_hook" ] || "$cleanup_hook"
  stop_pid "$head_pid"
  stop_pid "$base_pid"
  stop_pid "$fake_envoy_pid"
  stop_pid "$base_port_keeper_pid"
  stop_pid "$head_port_keeper_pid"
  if [ -n "$work" ]; then
    if run_passed "$rc"; then
      rm -rf "$work"
    else
      rm -rf "${work:?}/bin" "${work:?}/base"
    fi
  fi
  run_verdict "$rc" \
    "$run_label: PASS in $((SECONDS - started))s" \
    "$run_label: FAIL at $check after $((SECONDS - started))s${work:+ (logs: $work)}"
}

# call METHOD PATH [BODY] prints what the server on $target_url answers an agent bearer, and
# returns non-zero with the answer on stderr when it is not 2xx, so a caller inside a bounded
# wait polls again and a caller outside one fails the check. The body of an agent's write
# carries its actor.
call() { call_as bearer "$@"; }

# call_person METHOD PATH [BODY] is call as the person sign_in signed in: their session cookie
# and, as every cookie write needs (enforceCookieOrigin, internal/dispatch/routes/router.go), the
# build's own origin as Origin, with no bearer, so Dispatch takes the write as that person's
# (an actor of kind user) and the body names no actor. cookie_jar, set for one call, names the
# cookie jar it sends in place of the one sign_in keeps, so a proof that keeps several people's
# jars calls as each of them.
call_person() { call_as person "$@"; }

call_as() {
  local as=$1 method=$2 path=$3 body=${4:-} out status header=''
  local -a credential data=()
  if [ "$as" = person ]; then
    credential=(-b "${cookie_jar:-$work/person-cookies}" -H "Origin: $target_url")
  else
    # The agent's bearer reaches curl on standard input, in no command line.
    credential=(-H @-)
    header="Authorization: Bearer $agent_token"
  fi
  [ -z "$body" ] || data=(-H 'Content-Type: application/json' -d "$body")
  out=$(mktemp "$work/call.XXXXXX")
  status=$(printf '%s' "$header" | curl -sS -o "$out" -w '%{http_code}' --max-time "$call_seconds" -X "$method" \
    "${credential[@]}" "${data[@]}" "$target_url$path") || status=000
  case "$status" in
    2??)
      cat "$out"
      rm -f "$out"
      ;;
    *)
      echo "$method $path answered $status: $(cat "$out")" >&2
      rm -f "$out"
      return 1
      ;;
  esac
}

# sign_in LOGIN signs the person LOGIN, an email, in at the dev sign-in route of the build on
# $target_url (GET /auth/_dev/signin, which start_server's DISPATCH_DEV_SIGNIN=1 mounts), which
# records them in `people` as a real sign-in does, and keeps their session cookie in
# $work/person-cookies for call_person. It returns non-zero, naming the answer on stderr, when the
# route answers anything but its redirect with a cookie. Both builds sign with one key
# (two_builds_identity) over one database, so the cookie is good against either.
sign_in() {
  local status
  rm -f "$work/person-cookies"
  status=$(curl -sS -o /dev/null -w '%{http_code}' --max-time "$call_seconds" -c "$work/person-cookies" \
    "$target_url/auth/_dev/signin?login=$1") || status=000
  if [ "$status" != 302 ] || ! grep -q dsession "$work/person-cookies" 2>/dev/null; then
    echo "GET /auth/_dev/signin for $1 answered $status with no session cookie" >&2
    return 1
  fi
}

# json_field FIELD reads one string member of a JSON object on stdin. bun is already required by
# the harness this run borrows its fake Envoy from.
json_field() {
  # shellcheck disable=SC2016 # the JavaScript below is bun's, not this shell's
  bun -e 'const field = process.argv[1]; let data = ""; process.stdin.on("data", (chunk) => { data += chunk; }); process.stdin.on("end", () => { const value = JSON.parse(data)[field]; if (typeof value !== "string" || value === "") { console.error(`no ${field} in ${data}`); process.exit(1); } console.log(value); });' "$1"
}

# two_builds_prerequisites REFUSAL [CHECK...] makes every check the proofs share, in the order
# they make them. REFUSAL is what a run with no --base-commit is told, which each proof says in
# its own terms. CHECK, when given, is the proof's own prerequisite, run after the shared ones and
# before the two notes below, so what it notes lands where it did.
two_builds_prerequisites() {
  local refusal=$1 db_host tool port
  shift
  [ -n "$database_url" ] ||
    fail "DATABASE_URL is required: it names a loopback PostgreSQL database this run resets (postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable)"
  [ -n "$base_commit" ] || fail "$refusal"
  case "$database_url" in
    postgres://* | postgresql://*) ;;
    *) fail "DATABASE_URL must be a postgres:// or postgresql:// URL" ;;
  esac
  # tar is in the list because two_builds_build takes the base tree with `git archive | tar -x`,
  # and python3 because require_loopback_dsn below runs lib/loopback-dsn.py, which is why the
  # tool check comes first.
  for tool in go bun curl psql git tar openssl python3; do
    command -v "$tool" >/dev/null || fail "$tool is not on PATH"
  done
  # The one loopback guard of this repository (lib/loopback-dsn.sh, which lib/rig.sh sources),
  # rather than a reading of this file's own: libpq and a URL parser read different text as the
  # host, and the run must connect to the host the guard admitted. Both proofs reset the
  # database's `public` schema, so neither may reach any server but this machine's.
  require_loopback_dsn db_host DATABASE_URL "$database_url" "this run resets the database" ||
    fail "$db_host"
  base_sha=$(git -C "$root" rev-parse --verify "$base_commit^{commit}" 2>/dev/null) ||
    fail "--base-commit '$base_commit' names no commit of this repository"
  # An empty port is one the run holds once it starts (two_builds_identity, two_builds_fake_envoy);
  # a set one is used as given, so it must be a free port below the ephemeral range.
  local port_problem
  port_problem=$(given_ports_problem "$run_label" "$base_port" "$head_port" "$envoy_port") ||
    fail "$port_problem; leave a port unset so the run holds one"
  # The `vector` extension is the deployment's bootstrap's to install, as a cluster's master role
  # (0072_embeddings_core.up.sql), and the role this run connects as is not one, so a database
  # without it is one no build can migrate. It is read here rather than met with a failed boot.
  [ "$(psql "$database_url" -X -tAc "select count(*) from pg_extension where extname = 'vector'" 2>/dev/null)" = 1 ] ||
    fail "DATABASE_URL must name a database that already holds the vector extension, which only the cluster's master role can install"
  [ $# -eq 0 ] || "$@"
  note "database host $db_host (URL not printed)"
  note "base commit $base_sha"
}

# two_builds_build NAME [HEAD_SOURCE] makes the run's work directory, under TMPDIR and named for
# the proof, and builds both binaries into it. With HEAD_SOURCE each binary is stamped with the
# commit it is built from (-ldflags "-X main.buildCommit=<sha>"), as the image build stamps one, so
# its /healthz and its registry row name that commit: the base with base_sha, and the head with
# HEAD_SOURCE, built from this checkout, which the caller has checked is that commit and clean,
# or from the base tree again where HEAD_SOURCE is base_sha (a control that serves the base source
# as the head). Without it neither binary is stamped, and the registry names both processes one
# build, `commit unstamped` (processes.Process.Build), as the proofs that pass none have always run.
two_builds_build() {
  local head_source=${2-} head_tree=$root base_flags=() head_flags=()
  work=$(mktemp -d "${TMPDIR:-/tmp}/$1.XXXXXXXX")
  evidence=$work
  note "work directory $work"
  mkdir -p "$work/bin" "$work/base" "$work/web-dist" "$work/logs"
  # The base tree is the commit's own, taken out of the repository rather than checked out, so this
  # working copy is never touched.
  git -C "$root" archive "$base_sha" | tar -x -C "$work/base" ||
    fail "could not take the tree of $base_sha"
  if [ -n "$head_source" ]; then
    base_flags=(-ldflags "-X main.buildCommit=$base_sha")
    head_flags=(-ldflags "-X main.buildCommit=$head_source")
    [ "$head_source" != "$base_sha" ] || head_tree=$work/base
  fi
  go -C "$work/base/packages/envoy" build "${base_flags[@]}" -o "$work/bin/dispatch-base" ./cmd/dispatch ||
    fail "the base build's ./cmd/dispatch did not build"
  go -C "$head_tree/packages/envoy" build "${head_flags[@]}" -o "$work/bin/dispatch-head" ./cmd/dispatch ||
    fail "the head build's ./cmd/dispatch, from $head_tree, did not build"
  note "built the base build from $base_sha and the head build from $head_tree${head_source:+, stamped $base_sha and $head_source}"
}

# two_builds_reset_database empties the database's public schema. Empty, migrations included: the
# base build migrates the new schema at boot, and this build migrates it forward, which is the
# upgrade every proof is about. empty_public_schema (lib/loopback-dsn.sh) says what goes and why
# the schema's extensions stay.
two_builds_reset_database() {
  empty_public_schema "$database_url" || fail "could not empty the database's public schema"
}

# two_builds_fake_envoy starts the listener both builds are pointed at, which is the Dispatch
# browser harness's own fake, and waits for it to answer. With envoy_port empty the fake binds port
# 0 (packages/dispatch/e2e/harness-ports.ts reads an empty FAKE_ENVOY_PORT as port 0) and its own
# line names the port the kernel chose, which sets envoy_port (lib/report-port.sh).
two_builds_fake_envoy() {
  FAKE_ENVOY_PORT=$envoy_port start_process fake_envoy bun "$root/packages/dispatch/e2e/fake-envoy.ts"
  if [ -z "$envoy_port" ]; then
    await_start fake_envoy "$fake_envoy_pid" 60 "the fake Envoy listener to report its port" \
      reported_port "$evidence/logs/fake_envoy.log" 'fake envoy listener on 127\.0\.0\.1:' envoy_port
  fi
  await_start fake_envoy "$fake_envoy_pid" 60 "the fake Envoy listener to answer /healthz" \
    curl -fsS --max-time 2 "http://127.0.0.1:$envoy_port/healthz"
  note "fake Envoy listener on http://127.0.0.1:$envoy_port"
}

# two_builds_hold NAME PORT_VAR holds a port the kernel chooses for the server NAME and assigns
# PORT_VAR its number: a lib/held-port.py keeper (keep_port, lib/rig.sh) holds one listening socket
# for the whole run, and start_server hands each server NAME starts on that port a copy of it, so
# no client socket can take the port and a restart serves the same one. Between two servers the
# port still listens and nothing answers: every poll of it carries a timeout (curl --max-time), as
# await_start's do. Its keeper's pid is NAME_port_keeper_pid (keep_port), which cleanup stops.
two_builds_hold() {
  keep_port "${1}_port_keeper" "$2"
  two_builds_kept[${!2}]=${1}_port_keeper
}

# two_builds_identity mints the agent bearer both builds take and the key both sign their cookies
# with, holds each build's port the caller left empty (two_builds_hold), and names each build's URL.
two_builds_identity() {
  agent_token=$(openssl rand -hex 24)
  # Both processes serve one database, so each must sign its cookies with the key the other
  # holds, as e2e/run-server.sh gives two-process mode: a process with a key of its own is
  # refused registration by the one already live.
  signin_key=$(openssl rand -hex 32)
  [ -n "$base_port" ] || two_builds_hold base base_port
  [ -n "$head_port" ] || two_builds_hold head head_port
  base_url=http://127.0.0.1:$base_port
  head_url=http://127.0.0.1:$head_port
}

# start_server NAME BINARY PORT [VARIABLE=VALUE...] starts one build with this environment and
# nothing else: identity is the production cookie, minted at the dev sign-in route with a signing
# key the process generates for itself, HOME and the XDG directories name nothing, and both
# processes share one agent token, so a session's bearer is good against either. Each VARIABLE
# given is set beside them, which is where the proofs differ: the two search proofs pass
# DISPATCH_DEV_EMBEDDER=1, which embeds in this process and calls no model service, and the
# reference-grammar proof passes none.
#
# On a port two_builds_hold holds, the server serves on a copy of the keeper's socket
# (DISPATCH_LISTEN_FD, start_kept) and binds nothing; DISPATCH_PORT and DISPATCH_LISTEN_HOST name
# that socket's address, as the server requires. A build that predates DISPATCH_LISTEN_FD
# (legion-envoy-v18.5.0 adopted it) binds the port itself instead and fails with "address already
# in use": give such a --base-commit a set port. On any other port the server binds it itself.
start_server() {
  local name=$1 binary=$2 port=$3
  shift 3
  # The settings are this shell's and reach the server through the environment
  # (start_with_settings, start_kept), so the database password and the agent token are in no
  # process's arguments, which every user of the machine reads while it runs.
  local -a settings=(
    PATH="$PATH"
    TMPDIR="$work"
    HOME=/nonexistent
    XDG_CACHE_HOME=/nonexistent
    XDG_CONFIG_HOME=/nonexistent
    XDG_DATA_HOME=/nonexistent
    DATABASE_URL="$database_url"
    DISPATCH_AGENT_TOKEN="$agent_token"
    DISPATCH_DEV_SIGNIN=1
    DISPATCH_DEV_SIGNIN_SHARED_KEY="$signin_key"
    DISPATCH_IDENTITY=cookie
    DISPATCH_INSECURE_COOKIE=1
    DISPATCH_LISTEN_HOST=127.0.0.1
    DISPATCH_NATS_DISABLED=1
    DISPATCH_PORT="$port"
    DISPATCH_SERVER_URL="http://127.0.0.1:$port"
    DISPATCH_WEB_DIST="$work/web-dist"
    ENVOY_ACCOUNT_TOKEN_FILE="$root/packages/dispatch/e2e/fake-listener-account-token"
    ENVOY_URL="http://127.0.0.1:$envoy_port"
  )
  if [ -n "${two_builds_kept[$port]:-}" ]; then
    setting_flags "${settings[@]}" "$@"
    start_kept "$name" "${two_builds_kept[$port]}" DISPATCH_LISTEN_FD "${setting_flags[@]}" -- "$binary"
  else
    start_with_settings "$name" "${settings[@]}" "$@" -- "$binary"
  fi
}
