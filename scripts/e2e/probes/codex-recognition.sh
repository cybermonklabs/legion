#!/usr/bin/env bash
set -euo pipefail
: "${PROOF_JOB_NAME:?Run this on the build service}"
probe_dir=$(realpath "$(dirname "$0")")
output=$(realpath -m "${1:?Pass an evidence directory under /work}")
probe_deps=$(mktemp -d /tmp/codex-recognition-deps.XXXXXXXX)
trap 'rm -rf -- "$probe_deps"' EXIT
printf '%s\n' '{"private":true,"dependencies":{"@openai/codex":"0.171.0","@xterm/headless":"6.0.0"}}' > "$probe_deps/package.json"
(cd "$probe_deps" && /work/bin/rt-npm-cache bun install)
bun "$probe_dir/codex-recognition.ts" run "$probe_deps" "$output"
