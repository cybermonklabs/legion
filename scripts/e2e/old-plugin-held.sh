#!/usr/bin/env bash
set +x
set -euo pipefail
umask 077

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
art=${OLD73_ART:-/work/art}
only=${OLD73_ONLY:-}
versions=${OLD73_VERSIONS:-7.3.0 10.5.1}
steps=${OLD73_STEPS:-a b resume}
started=$SECONDS
check=setup
note() { printf '   %s\n' "$*"; }
fail() { printf 'FAIL %s: %s\n' "$check" "$*" >&2; exit 1; }
scratch=$(realpath -- "${TMPDIR:-/tmp}")
work=$(mktemp -d "$scratch/old73.XXXXXX")
evidence=$art/evidence
mkdir -p "$evidence/logs" "$evidence/checks" "$evidence/panes" "$evidence/daemon" "$work/bin"
timeout_hook=
export LEGION_E2E_RUN="$work"
# shellcheck source-path=SCRIPTDIR source=lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/dispatch-identity.sh
. "$root/scripts/e2e/lib/dispatch-identity.sh"
# shellcheck source-path=SCRIPTDIR source=lib/nats-server.sh
. "$root/scripts/e2e/lib/nats-server.sh"
# shellcheck source-path=SCRIPTDIR source=lib/report-port.sh
. "$root/scripts/e2e/lib/report-port.sh"
# shellcheck source-path=SCRIPTDIR source=lib/dispatch-broker.sh
. "$root/scripts/e2e/lib/dispatch-broker.sh"
# shellcheck source-path=SCRIPTDIR source=lib/omp-home.sh
. "$root/scripts/e2e/lib/omp-home.sh"

nats_pid='' listener_pid='' dispatch_pid='' databases=()
cleanup() {
  local status=$? db
  set +e
  stop_pid "$dispatch_pid"
  stop_pid "$listener_pid"
  stop_pid "$dispatch_identity_issuer_pid"
  stop_pid "$nats_pid"
  stop_pid "$dispatch_broker_pid"
  for db in "${databases[@]}"; do
    psql_env LEGION_TEST_PG_DSN -Xq -c "drop database if exists \"$db\" with (force)" >>"$evidence/logs/drop-database.log" 2>&1
  done
  printf 'old-plugin-held: exit %s after %ss; evidence %s\n' "$status" "$((SECONDS - started))" "$evidence"
}
trap cleanup EXIT

echo "== setup $(date -u +%FT%TZ)"
head=$(git -C "$root" rev-parse HEAD)
note "checkout $head; work $work; evidence $evidence"
for tool in bun go git jq curl psql tar python3 sha256sum npm; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
[ -n "${LEGION_TEST_PG_DSN:-}" ] || fail 'LEGION_TEST_PG_DSN is unset'
chromium=${OLD73_CHROMIUM:-$(ls -d /ms-playwright/chromium-*/chrome-linux*/chrome 2>/dev/null | sed -n 1p)}
[ -x "$chromium" ] || fail "no Chromium: $chromium"
omp=${LEGION_TEST_OMP:-/work/omp/bin/omp}
host_bin=$work/host-bin
mkdir -p "$host_bin"
ln -sfn "$(command -v bun)" "$host_bin/bun"
ln -sfn "$(command -v curl)" "$host_bin/curl"
bun_bin=$(bun -e 'console.log(process.execPath)')
printf 'head %s\nchromium %s\nbun %s %s\nomp %s\n' "$head" "$chromium" "$bun_bin" "$(bun --version)" "$omp" >"$evidence/inputs.txt"

check=tmux
if command -v tmux >/dev/null && [ "$(tmux -V)" = 'tmux 3.5a' ]; then
  tmux_bin=$(command -v tmux)
else
  TMUX_BUILD_PREFIX="$work/tmux" bash "$root/scripts/e2e/lib/build-tmux.sh" >"$evidence/logs/tmux-build.log" 2>&1 ||
    fail 'tmux did not build; see tmux-build.log'
  tmux_bin=$work/tmux/bin/tmux
fi
note "tmux $tmux_bin: $("$tmux_bin" -V)"

check=builds
(
  cd "$root/packages/envoy" &&
    go build -o "$work/bin/envoy-listener" ./cmd/listener &&
    go build -tags testhooks -ldflags "-X main.buildCommit=$head" -o "$work/bin/dispatch" ./cmd/dispatch &&
    go build $(scripts/nats-server-stamp.sh) -o "$work/bin/fixturebuckets" ./internal/testnats/cmd/fixturebuckets &&
    go build -o "$work/bin/dev-oidc-issuer" ./cmd/dev-oidc-issuer &&
    cd "$root/packages/daemon" && go build -o "$work/bin/legion" ./cmd/legion &&
    go build -o "$work/bin/legiond" ./cmd/legiond
) >"$evidence/logs/build-go.log" 2>&1 || fail 'a Go build failed; see build-go.log'
dispatch_identity_issuer_bin=$work/bin/dev-oidc-issuer
(cd "$root" && build_nats_server "$root/packages/envoy" v2.15.4 "$work/bin/nats-server") >"$evidence/logs/build-nats.log" 2>&1 ||
  fail 'nats-server did not build; see build-nats.log'
(cd "$root/packages/contracts" && bun run build) >"$evidence/logs/contracts.log" 2>&1 || fail 'contracts did not build'
(cd "$root/packages/dispatch" && DISPATCH_BUILD="$head" bun --bun run build:web) >"$evidence/logs/web.log" 2>&1 ||
  fail 'the SPA did not build; see web.log'
sha256sum "$work/bin/legion" "$work/bin/dispatch" "$work/bin/envoy-listener" >>"$evidence/inputs.txt"

check=released-plugins
declare -A want_sha=(
  [7.3.0]=9dc441313fbbcf606536b56df3ac1b16695c38e01dbdea9ea0c726fc3428a127
  [10.5.1]=021cd656fdd9829acd32455bb96831a1f1262beb38878039f5d0e976c3499ce1
)
plugins_json='{}'
for v in $versions; do
  if [ "$v" = main ]; then
    (cd "$root" && bun packages/claude-envoy/scripts/build.ts --out "$work/plugin-main") >"$evidence/logs/build-claude-envoy.log" 2>&1 ||
      fail "this checkout's claude-envoy did not build; see build-claude-envoy.log"
    jq -e '.name == "@sjawhar/claude-envoy"' "$work/plugin-main/package.json" >/dev/null || fail 'the built claude-envoy manifest does not match'
    printf 'main %s built from %s; dist/envoy-channel.js %s contract %s\n' "$(jq -r .version "$work/plugin-main/package.json")" "$head" \
      "$(sha256sum "$work/plugin-main/dist/envoy-channel.js" | cut -d' ' -f1)" "$(jq -r '.legion.daemonApiVersion' "$work/plugin-main/package.json")" >>"$evidence/inputs.txt"
    plugins_json=$(jq -c --arg d "$work/plugin-main" '. + {main: $d}' <<<"$plugins_json")
    continue
  fi
  url=https://github.com/cybermonklabs/legion/releases/download/claude-envoy-v$v/sjawhar-claude-envoy-$v.tgz
  mkdir -p "$work/dl-$v" "$work/plugin-$v"
  curl --fail --silent --show-error --location --max-time 180 "$url" -o "$work/dl-$v/p.tgz" ||
    fail "the released $v package did not download"
  got=$(sha256sum "$work/dl-$v/p.tgz" | cut -d' ' -f1)
  [ "$got" = "${want_sha[$v]}" ] || fail "the $v package has sha256 $got, not ${want_sha[$v]}"
  tar -xzf "$work/dl-$v/p.tgz" --strip-components=1 -C "$work/plugin-$v"
  jq -e --arg v "$v" '.name == "@sjawhar/claude-envoy" and .version == $v' "$work/plugin-$v/package.json" >/dev/null ||
    fail "the $v package manifest does not match"
  printf '%s %s %s contract %s\n' "$v" "$url" "$got" "$(jq -r '.legion.daemonApiVersion' "$work/plugin-$v/package.json")" >>"$evidence/inputs.txt"
  plugins_json=$(jq -c --arg v "$v" --arg d "$work/plugin-$v" '. + {($v): $d}' <<<"$plugins_json")
done

check=claude-code
pin_dir=$root/packages/daemon/docker/claude-code
mkdir -p "$work/claude-code" "$work/npm-cache"
cp "$pin_dir/package.json" "$pin_dir/package-lock.json" "$work/claude-code/"
(cd "$work/claude-code" && npm ci --ignore-scripts --omit=dev --no-audit --no-fund --cache "$work/npm-cache") \
  >"$evidence/logs/claude-code-install.log" 2>&1 || fail 'Claude Code did not install; see claude-code-install.log'
claude_bin=$work/claude-code/node_modules/@anthropic-ai/claude-code-linux-x64/claude
claude_version=$("$claude_bin" --version) || fail 'Claude Code does not run'
claude_pin=$(jq -r '.dependencies["@anthropic-ai/claude-code"]' "$pin_dir/package.json")
note "Claude Code $claude_version (pin $claude_pin)"
printf 'claude %s %s pin %s\n' "$claude_bin" "$claude_version" "$claude_pin" >>"$evidence/inputs.txt"

check=pi-plugins
pi_plugins='[]'
omp_natives=$(omp_natives_dir)
if [ "$only" != nodaemon ]; then
  for package in pi-legion pi-envoy; do
    tarball=$(bash "$root/scripts/e2e/lib/pack-plugin.sh" "$package" "$work/pack-$package" 2>"$evidence/logs/pack-$package.log") ||
      fail "$package did not pack; see pack-$package.log"
    mkdir -p "$work/$package"
    tar -xzf "$tarball" -C "$work/$package" --strip-components=1
    pi_plugins=$(jq -c --arg d "$work/$package" '. + [$d]' <<<"$pi_plugins")
  done
fi

check=services
start_process nats "$work/bin/nats-server" -js -a 127.0.0.1 -p -1 -sd "$work/nats-store"
until_true 60 'NATS to be ready' grep -q 'Server is ready' "$evidence/logs/nats.log"
nats_url="nats://127.0.0.1:$(report_port "$evidence/logs/nats.log" 'Listening for client connections on [^ ]*:')"
provision_fixture_buckets "$work/bin/fixturebuckets" "$nats_url" "$evidence/logs/fixturebuckets.log"
database=old73_$$_${work##*.}
database=${database,,}
psql_env LEGION_TEST_PG_DSN -Xq -v ON_ERROR_STOP=1 -c "create database \"$database\"" >"$evidence/logs/create-database.log" 2>&1 ||
  fail 'could not create the Dispatch database'
databases+=("$database")
database_url=''
run_database_url_env database_url LEGION_TEST_PG_DSN "$database" 'the run creates and drops a database there' || fail "$database_url"
daemon_dsns='{}'
for v in $versions; do
  for kind in d n; do
    db=${database}_${v//./_}_$kind
    psql_env LEGION_TEST_PG_DSN -Xq -v ON_ERROR_STOP=1 -c "create database \"$db\"" >>"$evidence/logs/create-database.log" 2>&1 ||
      fail "could not create $db"
    databases+=("$db")
    dsn=''
    run_database_url_env dsn LEGION_TEST_PG_DSN "$db" 'the run creates and drops a database there' || fail "$dsn"
    daemon_dsns=$(jq -c --arg k "$v-$kind" --arg d "$dsn" '. + {($k): $d}' <<<"$daemon_dsns")
  done
done
od -An -N24 -tx1 /dev/urandom | tr -d ' \n' >"$work/envoy-token"
od -An -N24 -tx1 /dev/urandom | tr -d ' \n' >"$work/dispatch-token"
printf 'Authorization: Bearer %s\n' "$(cat "$work/envoy-token")" >"$work/envoy-auth-header"
signing_key=$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')
dispatch_identity_start
broker_env='{}'
if [ "$only" != nodaemon ]; then
  dispatch_broker_start
  for pair in "${dispatch_broker_daemon_env[@]}"; do
    broker_env=$(jq -c --arg k "${pair%%=*}" --arg v "${pair#*=}" '. + {($k): $v}' <<<"$broker_env")
  done
fi
listener_port='' dispatch_port=''
listener_settings=(PATH="$PATH" HOME=/nonexistent LEGION_E2E_RUN="$work"
  ENVOY_API_TOKEN="$(cat "$work/envoy-token")" ENVOY_LISTEN_HOST=127.0.0.1
  ENVOY_MACHINE_ID="old73-$$" NATS_URLS="$nats_url"
  "${dispatch_identity_listener_env[@]}")
setting_flags "${listener_settings[@]}"
start_held listener listener_port ENVOY_LISTEN_FD "${setting_flags[@]}" --env 'PORT={port}' -- "$work/bin/envoy-listener"
envoy_url="http://127.0.0.1:$listener_port"
until_true 60 'the listener to serve' curl -fsS --max-time 2 -H "@$work/envoy-auth-header" "$envoy_url/v1/sessions"
dispatch_settings=(PATH="$PATH" HOME=/nonexistent LEGION_E2E_RUN="$work"
  DATABASE_URL="$database_url" DISPATCH_AGENT_TOKEN="$(cat "$work/dispatch-token")"
  DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_IDENTITY=header:X-Dispatch-User
  DISPATCH_IDENTITY_HEADER_TRUSTED=1 DISPATCH_SIGNING_KEY="$signing_key"
  DISPATCH_WEB_DIST="$root/packages/dispatch/web/dist" ENVOY_URL="$envoy_url"
  ENVOY_TOKEN="$(cat "$work/envoy-token")" NATS_URLS="$nats_url" ENVOY_MACHINE_ID=dispatch-local
  "${dispatch_identity_dispatch_env[@]}" "${dispatch_broker_dispatch_env[@]}")
setting_flags "${dispatch_settings[@]}"
start_held dispatch dispatch_port DISPATCH_LISTEN_FD "${setting_flags[@]}" \
  --env 'DISPATCH_PORT={port}' --env 'DISPATCH_SERVER_URL=http://127.0.0.1:{port}' -- "$work/bin/dispatch"
until_true 120 'Dispatch to serve with NATS' sh -c "curl -fsS --max-time 2 http://127.0.0.1:$dispatch_port/healthz | jq -e '.ok and .nats'"
note "NATS $nats_url, listener $envoy_url, Dispatch http://127.0.0.1:$dispatch_port"

check=driver
jq -n --arg work "$work" --arg evidence "$evidence" --arg chromium "$chromium" \
  --arg dispatch "http://127.0.0.1:$dispatch_port" --arg envoy "$envoy_url" --arg nats "$nats_url" \
  --arg legion "$work/bin/legion" --arg bun "$bun_bin" --arg tmux "$tmux_bin" --arg claude "$claude_bin" \
  --arg pin "$claude_pin" --argjson plugins "$plugins_json" --argjson dsns "$daemon_dsns" --arg omp "$omp" \
  --arg hostbin "$host_bin" --arg versions "$versions" --arg only "$only" --arg steps "$steps" \
  --argjson pi "$pi_plugins" --argjson broker "$broker_env" --arg natives "$omp_natives" '{
    work: $work, evidence: $evidence, chromium: $chromium, dispatchUrl: $dispatch, envoyUrl: $envoy,
    natsUrl: $nats, envoyTokenFile: ($work + "/envoy-token"), dispatchTokenFile: ($work + "/dispatch-token"),
    legion: $legion, bun: $bun, tmux: $tmux, claude: $claude, claudePin: $pin, plugins: $plugins,
    daemonDsns: $dsns, omp: $omp, hostBin: $hostbin, versions: ($versions | split(" ")), only: $only, steps: ($steps | split(" ")),
    piPlugins: $pi, brokerEnv: $broker, ompNatives: $natives
  }' >"$work/rig.json"
jq 'del(.daemonDsns)' "$work/rig.json" >"$evidence/rig.json"
echo "== driver $(date -u +%FT%TZ)"
status=0
(cd "$root" && bun scripts/e2e/lib/old-plugin-held.ts run "$work/rig.json") 2>&1 | tee "$evidence/driver.log" || status=$?
echo "== driver exit $status $(date -u +%FT%TZ)"
cp "$evidence/logs/listener.log" "$evidence/logs/dispatch.log" "$evidence/" 2>/dev/null || true
exit "$status"
