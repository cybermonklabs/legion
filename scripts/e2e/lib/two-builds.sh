# shellcheck shell=bash disable=SC2154 # the variables below are the caller's (see the header)

# shellcheck source-path=SCRIPTDIR source=rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=port-range.sh
. "$root/scripts/e2e/lib/port-range.sh"

call_seconds=20

two_builds_setup() {
  run_label=$1
  shift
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

  local name
  local -a inherited
  mapfile -t inherited < <(compgen -e)
  for name in "${inherited[@]}"; do
    case "$name" in
      DISPATCH_* | ENVOY_* | NATS_* | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$name" ;;
    esac
  done

  work=''
  fake_envoy_pid=''
  nats_pid=''
  base_pid=''
  head_pid=''
  target_url=''
  agent_token=''
  declare -gA two_builds_kept=()
  base_port_keeper_pid=''
  head_port_keeper_pid=''

  trap 'cleanup "$?"' EXIT
  trap 'cleanup 130' INT
  trap 'cleanup 143' TERM
}

cleanup() {
  local rc=$1
  trap - EXIT INT TERM
  set +e
  stop_pid "$head_pid"
  stop_pid "$base_pid"
  stop_pid "$fake_envoy_pid"
  stop_pid "$nats_pid"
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

call() {
  local method=$1 path=$2 body=${3:-} out status
  local -a data=()
  [ -z "$body" ] || data=(-H 'Content-Type: application/json' -d "$body")
  out=$(mktemp "$work/call.XXXXXX")
  status=$(printf 'Authorization: Bearer %s' "$agent_token" | curl -sS -o "$out" -w '%{http_code}' --max-time "$call_seconds" -X "$method" \
    -H @- "${data[@]}" "$target_url$path") || status=000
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

json_field() {
  # shellcheck disable=SC2016 # the JavaScript below is bun's, not this shell's
  bun -e 'const field = process.argv[1]; let data = ""; process.stdin.on("data", (chunk) => { data += chunk; }); process.stdin.on("end", () => { const value = JSON.parse(data)[field]; if (typeof value !== "string" || value === "") { console.error(`no ${field} in ${data}`); process.exit(1); } console.log(value); });' "$1"
}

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
  for tool in go bun curl psql git tar openssl python3; do
    command -v "$tool" >/dev/null || fail "$tool is not on PATH"
  done
  require_loopback_dsn db_host DATABASE_URL "$database_url" "this run resets the database" ||
    fail "$db_host"
  base_sha=$(git -C "$root" rev-parse --verify "$base_commit^{commit}" 2>/dev/null) ||
    fail "--base-commit '$base_commit' names no commit of this repository"
  local port_problem
  port_problem=$(given_ports_problem "$run_label" "$base_port" "$head_port" "$envoy_port") ||
    fail "$port_problem; leave a port unset so the run holds one"
  [ "$(psql_env database_url -X -tAc "select count(*) from pg_extension where extname = 'vector'" 2>/dev/null)" = 1 ] ||
    fail "DATABASE_URL must name a database that already holds the vector extension, which only the cluster's master role can install"
  [ $# -eq 0 ] || "$@"
  note "database host $db_host (URL not printed)"
  note "base commit $base_sha"
}

two_builds_head_commit() {
  local changed untracked
  head_sha=$(git -C "$root" rev-parse --verify 'HEAD^{commit}') || fail "this checkout has no HEAD commit"
  changed=$(git -C "$root" status --porcelain --untracked-files=no) ||
    fail "git could not say whether this checkout has uncommitted changes"
  [ -z "$changed" ] ||
    fail "this checkout has uncommitted changes, so a build stamped $head_sha would not be that commit's"
  untracked=$(git -C "$root" ls-files --others --exclude-standard -- packages/envoy) ||
    fail "git could not say whether packages/envoy holds untracked files"
  [ -z "$untracked" ] ||
    fail "packages/envoy holds untracked files, which the head build would compile beside $head_sha"
}

two_builds_build() {
  local head_source=$2 head_tree=$root
  work=$(mktemp -d "${TMPDIR:-/tmp}/$1.XXXXXXXX")
  evidence=$work
  note "work directory $work"
  mkdir -p "$work/bin" "$work/base" "$work/web-dist" "$work/logs"
  git -C "$root" archive "$base_sha" | tar -x -C "$work/base" ||
    fail "could not take the tree of $base_sha"
  [ "$head_source" != "$base_sha" ] || head_tree=$work/base
  go -C "$work/base/packages/envoy" build -tags testhooks -ldflags "-X main.buildCommit=$base_sha" -o "$work/bin/dispatch-base" ./cmd/dispatch ||
    fail "the base build's ./cmd/dispatch did not build"
  go -C "$head_tree/packages/envoy" build -tags testhooks -ldflags "-X main.buildCommit=$head_source" -o "$work/bin/dispatch-head" ./cmd/dispatch ||
    fail "the head build's ./cmd/dispatch, from $head_tree, did not build"
  note "built the base build from $base_sha and the head build from $head_tree, stamped $base_sha and $head_source"
  go -C "$root/packages/envoy" build $("$root/packages/envoy/scripts/nats-server-stamp.sh") -o "$work/bin/natsd" ./internal/testnats/cmd/natsd ||
    fail "./internal/testnats/cmd/natsd did not build"
}

two_builds_reset_database() {
  empty_public_schema "$database_url" || fail "could not empty the database's public schema"
}

two_builds_nats() {
  local address
  start_process nats "$work/bin/natsd" -envoy-stream -p -1 -store_dir "$work/nats-store"
  await_start nats "$nats_pid" 60 "natsd to provision ENVOY_NOTIFICATIONS" \
    grep -qF 'natsd: provisioned ENVOY_NOTIFICATIONS' "$work/logs/nats.log"
  address=$(report_address "$work/logs/nats.log" 'Listening for client connections on ') ||
    fail "natsd logged no client address; see $work/logs/nats.log"
  nats_url=nats://$address
  note "the bus of both builds on $nats_url"
}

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

two_builds_hold() {
  keep_port "${1}_port_keeper" "$2"
  two_builds_kept[${!2}]=${1}_port_keeper
}

two_builds_identity() {
  agent_token=$(openssl rand -hex 24)
  signin_key=$(openssl rand -hex 32)
  [ -n "$base_port" ] || two_builds_hold base base_port
  [ -n "$head_port" ] || two_builds_hold head head_port
  base_url=http://127.0.0.1:$base_port
  head_url=http://127.0.0.1:$head_port
}

start_server() {
  local name=$1 binary=$2 port=$3
  shift 3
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
    DISPATCH_PORT="$port"
    DISPATCH_SERVER_URL="http://127.0.0.1:$port"
    DISPATCH_WEB_DIST="$work/web-dist"
    ENVOY_ACCOUNT_TOKEN_FILE="$root/packages/dispatch/e2e/fake-listener-account-token"
    ENVOY_MACHINE_ID=dispatch-local
    ENVOY_URL="http://127.0.0.1:$envoy_port"
    NATS_URLS="$nats_url"
  )
  if [ -n "${two_builds_kept[$port]:-}" ]; then
    setting_flags "${settings[@]}" "$@"
    start_kept "$name" "${two_builds_kept[$port]}" DISPATCH_LISTEN_FD "${setting_flags[@]}" \
      -- "$root/packages/envoy/scripts/serve-dispatch.sh" "$binary"
  else
    start_with_settings "$name" "${settings[@]}" "$@" -- "$root/packages/envoy/scripts/serve-dispatch.sh" "$binary"
  fi
}
