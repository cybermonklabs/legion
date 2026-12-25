#!/usr/bin/env bash
set +x
set -euo pipefail
umask 077

usage() { printf 'usage: bash scripts/e2e/claude-bridge-redelivery.sh --legion <binary> [--label <name>] [--cases 1,2,3]\n'; }
refuse() { printf 'claude-bridge-redelivery: %s\n' "$1" >&2; exit 2; }
fail() { printf 'claude-bridge-redelivery: %s\n' "$1" >&2; exit 1; }

legion='' label=bridge cases=1,2
while [[ $# -gt 0 ]]; do
  case $1 in
    --help) usage; exit 0 ;;
    --legion) [[ $# -ge 2 ]] || { usage >&2; exit 2; }; legion=$2; shift 2 ;;
    --label) [[ $# -ge 2 ]] || { usage >&2; exit 2; }; label=$2; shift 2 ;;
    --cases) [[ $# -ge 2 ]] || { usage >&2; exit 2; }; cases=$2; shift 2 ;;
    *) usage >&2; exit 2 ;;
  esac
done
[[ -n $legion && -x $legion && -f $legion ]] || refuse 'name an executable legion binary with --legion'
legion=$(realpath -- "$legion")
[[ $label =~ ^[A-Za-z0-9._-]+$ ]] || refuse 'the label is letters, digits, dots, dashes and underscores'
[[ $cases =~ ^[123](,[123])*$ ]] || refuse 'the cases are a comma-separated list of 1, 2 and 3'
[[ ${TMPDIR:-} == /* && -d $TMPDIR && -w $TMPDIR ]] || refuse 'set TMPDIR to a writable absolute scratch directory'
for tool in bun sha256sum; do
  command -v "$tool" >/dev/null || refuse "$tool is required"
done

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
work=$(mktemp -d "${TMPDIR%/}/cbr.XXXXXXXX")
printf 'claude-bridge-redelivery: evidence in %s\n' "$work"
socket_bytes=$(printf '%s' "$work/legion-claude-0123456789/inbox.sock" | wc -c)
((socket_bytes <= 107)) || refuse 'TMPDIR is too long for the bridge Unix inbox socket'
export BUN_INSTALL_CACHE_DIR="${BUN_INSTALL_CACHE_DIR:-$work/bun-cache}"
printf 'legion=%s\nlabel=%s\ncases=%s\n' "$legion" "$label" "$cases" >"$work/build-inputs.txt"
sha256sum "$legion" >>"$work/build-inputs.txt"

pin=- bunx_bin=- key_file=-
if [[ ,$cases, == *,3,* ]]; then
  command -v bunx >/dev/null || refuse 'bunx is required for case 3'
  key_file=${CLAUDE_BRIDGE_REDELIVERY_MODEL_KEY_FILE:-/var/run/model-gateway-key/key}
  [[ -f $key_file && -r $key_file && -s $key_file ]] || refuse 'the model key file is missing, unreadable or empty'
  key_file=$(realpath -- "$key_file")
  # shellcheck disable=SC2016 # Bun reads this expression, not the shell.
  pin=$(bun -e 'const pin = (await Bun.file(process.argv[1]).json()).dependencies["@anthropic-ai/claude-code"]; if (!/^\d+\.\d+\.\d+$/.test(pin)) process.exit(1); console.log(pin);' \
    "$root/packages/daemon/docker/claude-code/package.json") || refuse 'the worker image must name an exact Claude Code version'
  bunx_bin=$(command -v bunx)
  mkdir -p "$work/home"
  env -i PATH="$PATH" HOME="$work/home" TMPDIR="$work" BUN_INSTALL_CACHE_DIR="$BUN_INSTALL_CACHE_DIR" \
    timeout 300 "$bunx_bin" --package "@anthropic-ai/claude-code@$pin" claude --version \
    >"$work/claude-version.txt" 2>"$work/claude-version.log" || fail "could not start pinned Claude Code; see $work/claude-version.log"
  read -r reported _ <"$work/claude-version.txt" || fail 'pinned Claude Code printed no version'
  [[ $reported == "$pin" ]] || fail "the pinned Claude Code version check did not report $pin"
  printf 'claude_pin=%s\n' "$pin" >>"$work/build-inputs.txt"
fi
unset ANTHROPIC_API_KEY ANTHROPIC_AUTH_TOKEN

exec bun "$root/scripts/e2e/claude-bridge-redelivery.ts" "$work" "$legion" "$label" "$cases" "$pin" "$bunx_bin" "$key_file"
