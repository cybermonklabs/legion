#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../../../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
source_root=$work/main
mkdir -p "$source_root/packages/envoy/deploy/compose" "$work/bin" "$work/logs"
printf 'module github.com/sjawhar/envoy\n' >"$source_root/packages/envoy/go.mod"
: >"$source_root/packages/envoy/deploy/compose/single-node.compose.yml"
: >"$work/envoy-token"
: >"$work/webhook-secret"

# Execute the rig's network startup with its external processes replaced, not a copy of its flags.
read_start_envoy() {
  local line enabled=
  while IFS= read -r line; do
    [[ $line != 'start_envoy() {' ]] || enabled=y
    [[ -z $enabled ]] || printf '%s\n' "$line"
    [[ -z $enabled || $line != '}' ]] || return 0
  done <"$root/scripts/e2e/single-node-acceptance.sh"
  return 1
}
# shellcheck source=/dev/null
. <(read_start_envoy)
declare -F start_envoy >/dev/null

cat >"$work/bin/docker" <<'EOF'
#!/usr/bin/env bash
[[ $1 == compose && $* == *'up -d --wait'* ]]
EOF
chmod +x "$work/bin/docker"
export PATH="$work/bin:$PATH"
build_envoy_image() { envoy_image=fixture; }
until_true() { :; }
fail() { printf '%s\n' "$*" >&2; exit 1; }
go() { fail 'main has no engineevent module; legacy startup must not build the helper'; }
free_port() {
  local port
  port=$(cat "$work/port")
  printf '%s\n' "$((port + 1))" >"$work/port"
  printf '%s\n' "$port"
}

evidence=$work nats_host=127.0.0.1 listener_container=fixture run_word=fixture review_app_id=1
compose_project=fixture rig_service_wait=1
dispatch_identity_listener_env=()
for scenario in two-merges counter-control; do
  printf '50000\n' >"$work/port"
  start_envoy
  grep -Fq -- '--port=50000' "$work/envoy.compose.yml"
  if grep -Eq 'engine-nats|--config=' "$work/envoy.compose.yml" || [[ -e $work/nats-daemon.seed ]]; then
    fail "$scenario installed engine-only credentials"
  fi
  printf 'PASS: %s starts without the engine module or NATS credentials\n' "$scenario"
done
