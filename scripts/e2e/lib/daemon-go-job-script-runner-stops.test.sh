#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-fakes.sh
. "$lib/daemon-go-job-fakes.sh"
daemon_go_fakes daemon-go-job-script-runner-stops
[ -x "${DISPATCH_TEST_BUSYBOX:?dispatch_script_shells supplies the pinned BusyBox}" ] || exit 1
ln -s "${DISPATCH_TEST_BUSYBOX:?dispatch_script_shells supplies the pinned BusyBox}" "$scratch/bin/unzip"
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-runner-fakes.sh
. "$lib/daemon-go-job-runner-fakes.sh"
daemon_go_psql
daemon_go_origin
daemon_go_runner_fixture

runner_config '{"script": "scripts/e2e/probe.sh", "tests": ["scripts/e2e/probe.sh"], "tools": ["bash"], "cases": ["the-probe-case"]}' >"$scratch/script.json"
stopped() {
  local label=$1 name=$2 cause=$3 matched
  expect "$label: the runner stops" "$runner_status" 3
  expect "$label: the script does not run" "$(grep -cxF "$scratch/$name-tree" "$FAKE_CALLS/probe-ran" || true)" 0
  expect "$label: no step reports" "$(test -e "$scratch/$name-dest/step-1.log" || test -e "$scratch/$name-dest/verdict.tsv" && echo reported || echo none)" none
  matched=$(grep -cF "$cause" "$scratch/$name.log" || true)
  expect "$label: the bootstrap names the pin mismatch" "$matched" 1
  [ "$matched" = 1 ] || cat "$scratch/$name.log" >&2
}
cp -R "$runner_tree" "$scratch/wrong-go-tree"
sed -i "s/^ARG GO_SHA256=.*/ARG GO_SHA256=$(printf '%064d' 1)/" "$scratch/wrong-go-tree/packages/daemon/docker/worker.Dockerfile"
runner wrong-go "$scratch/script.json" "$scratch/wrong-go-tree"
stopped 'a Go download that does not match ARG GO_SHA256' wrong-go 'does not match ARG GO_SHA256'
cp -R "$runner_tree" "$scratch/wrong-bun-tree"
sed -i 's/^ci_tools_verify() .*/ci_tools_verify() { return 1; }/' "$scratch/wrong-bun-tree/.github/scripts/ci-tools.sh"
runner wrong-bun "$scratch/script.json" "$scratch/wrong-bun-tree"
stopped 'a Bun download the bun-linux-x64 row does not verify' wrong-bun 'does not match the bun-linux-x64 row'
runner right "$scratch/script.json"
expect 'the same script step on the tree that pins what it downloads: it runs' "$runner_status" 0
[ "$runner_status" = 0 ] || cat "$scratch/right.log" >&2

exit "$failed"
