#!/usr/bin/env bash
set +x
set -euo pipefail
umask 077

usage() { printf 'usage: bash scripts/e2e/claude-bridge-stop.sh --base <rev>\n'; }
refuse() { printf 'claude-bridge-stop: %s\n' "$1" >&2; exit 2; }
fail() { printf 'claude-bridge-stop: %s\n' "$1" >&2; exit 1; }

if [[ $# == 1 && $1 == --help ]]; then usage; exit 0; fi
if [[ $# != 2 || $1 != --base || -z $2 ]]; then usage >&2; exit 2; fi
[[ $(uname -s) == Linux ]] || refuse 'Linux is required to check the Claude child PID'
[[ ${TMPDIR:-} == /* && -d $TMPDIR && -w $TMPDIR ]] || refuse 'set TMPDIR to a writable absolute scratch directory'
for tool in go bun bunx git tar timeout sha256sum; do
  command -v "$tool" >/dev/null || refuse "$tool is required"
done

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
# shellcheck source-path=SCRIPTDIR source=lib/host-tools.sh
. "$root/scripts/e2e/lib/host-tools.sh"
base=$(git -C "$root" rev-parse --verify --end-of-options "$2^{commit}") || refuse 'the base commit is not in the local Git object store'
key_file=${CLAUDE_BRIDGE_STOP_MODEL_KEY_FILE:-/var/run/operator/token}
[[ -f $key_file && -r $key_file && -s $key_file ]] || refuse 'the model key file is missing, unreadable or empty'
[[ $key_file = /* ]] || key_file=$PWD/$key_file
unset ANTHROPIC_API_KEY ANTHROPIC_AUTH_TOKEN
work=$(mktemp -d "${TMPDIR%/}/cb.XXXXXXXX")
printf 'claude-bridge-stop: evidence in %s\n' "$work"
socket_bytes=$(printf '%s' "$work/legion-claude-0123456789/inbox.sock" | wc -c)
((socket_bytes <= 107)) || refuse 'TMPDIR is too long for the bridge Unix inbox socket'
mkdir -p "$work/base" "$work/bin" "$work/home" "$work/go-tmp"
export GOTMPDIR="$work/go-tmp"
export GOCACHE="${GOCACHE:-$work/go-build}" GOMODCACHE="${GOMODCACHE:-$work/go-mod}"
export BUN_INSTALL_CACHE_DIR="${BUN_INSTALL_CACHE_DIR:-$work/bun-cache}"

# shellcheck disable=SC2016 # Bun reads this expression, not the shell.
pin=$(bun -e 'const pin = (await Bun.file(process.argv[1]).json()).dependencies["@anthropic-ai/claude-code"]; if (!/^\d+\.\d+\.\d+$/.test(pin)) process.exit(1); console.log(pin);' \
  "$root/packages/daemon/docker/claude-code/package.json") || refuse 'the worker image must name an exact Claude Code version'
bun_bin=$(command -v bun)
bunx_bin=$(host_tool bunx) || refuse 'bunx has no path of its own; host_tool said why above'
env -i PATH="$PATH" HOME="$work/home" TMPDIR="$work" BUN_INSTALL_CACHE_DIR="$BUN_INSTALL_CACHE_DIR" \
  timeout 120 "$bunx_bin" --package "@anthropic-ai/claude-code@$pin" claude --version \
  >"$work/claude-version.txt" 2>"$work/claude-version.log" || fail "could not start pinned Claude Code; see $work/claude-version.log"
read -r reported _ <"$work/claude-version.txt" || fail 'pinned Claude Code printed no version'
[[ $reported == "$pin" ]] || fail "the pinned Claude Code version check did not report $pin"

printf 'head_source=%s\nbase_commit=%s\nbase_archive=%s\nclaude_pin=%s\n' \
  "$root" "$base" "$work/base" "$pin" >"$work/build-inputs.txt"
printf 'base bridge: %s (git archive into %s)\n' "$base" "$work/base"
git -C "$root" archive "$base" go.work go.work.sum packages/daemon packages/envoy | tar -x -C "$work/base" ||
  fail 'could not extract the base Go workspace'

build() {
  local arm=$1 tree=$2 workspace=off
  [ ! -f "$tree/go.work" ] || workspace=$tree/go.work
  (cd -- "$tree/packages/daemon" && GOWORK="$workspace" GOFLAGS= timeout 600 go build -buildvcs=false \
    -o "$work/bin/legion-$arm" ./cmd/legion) >"$work/build-$arm.log" 2>&1 ||
    fail "could not build $arm legion; see $work/build-$arm.log"
  sha256sum "$work/bin/legion-$arm" "$tree"/packages/daemon/internal/claudebridge/*.go >>"$work/build-inputs.txt"
}
build head "$root"
build base "$work/base"

exec "$bun_bin" "$root/scripts/e2e/claude-bridge-stop.ts" "$work" "$pin" "$bunx_bin" "$key_file"
