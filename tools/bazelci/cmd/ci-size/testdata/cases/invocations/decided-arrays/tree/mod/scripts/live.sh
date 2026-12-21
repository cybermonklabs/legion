#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/.."
out=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/live.XXXXXX")
trap 'rm -rf "$out"' EXIT

declare -A pattern=() running=()
for pkg in "$@"; do
	pattern[$pkg]=$(../.github/scripts/tagged-tests.sh live "$pkg")
done
packages=("$@")
for i in "${!packages[@]}"; do
	pkg=${packages[$i]}
	gotestsum --format standard-quiet --raw-command -- \
		go test -json -count=1 -timeout 25m -tags live -run "${pattern[$pkg]}" "$pkg" >"$out/$i.txt" 2>&1 &
	running[$!]=$i
done
while [ ${#running[@]} -gt 0 ]; do
	wait -n -p ended "${!running[@]}" || true
	unset "running[$ended]"
done
