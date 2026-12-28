#!/usr/bin/env bash
set -euo pipefail
: "${RT_ROOT:?disposable Build Service checkout}"
: "${RT_ARTIFACTS:?fresh artifact directory}"
: "${MOUNTED_INPUTS:?directory containing INPUTS.sha256 and its inputs}"
: "${MOUNTED_CANDIDATE_TREE:?exact staged candidate tree supplied by the integration owner}"
: "${DISPATCH_TEST_DATABASE_URL:?isolated PostgreSQL sidecar}"
base=9b79388431f8951b42a87f7a585f4ce8e85188b9
original=f1022964e174842cc8d3dd66ff9a250f88b75c29f3e913ba4a4a06f51e44b624
[[ "$RT_ROOT" == /* && "$RT_ARTIFACTS" == /* && "$MOUNTED_INPUTS" == /* ]]
[[ "$MOUNTED_CANDIDATE_TREE" =~ ^[a-f0-9]{40}$ ]]
cd "$RT_ROOT"
[[ $(git rev-parse HEAD) == "$base" ]]
[[ $(git write-tree) == "$MOUNTED_CANDIDATE_TREE" ]]
git diff --exit-code
python3 - <<'PY'
import os
from urllib.parse import urlsplit
assert urlsplit(os.environ["DISPATCH_TEST_DATABASE_URL"]).hostname in ("127.0.0.1", "localhost", "::1"), "expected a loopback PostgreSQL sidecar"
PY
(cd "$MOUNTED_INPUTS" && sha256sum -c INPUTS.sha256 && printf '%s  original-acceptance.tar.gz\n' "$original" | sha256sum -c -)
mkdir -p "$RT_ARTIFACTS"
root=$(mktemp -d "${TMPDIR:-/work/tmp}/mounted-task64.XXXXXXXX")
package=packages/envoy/internal/dispatch/api
fixture="$package/task64_mounted_test.go"
bridge="$package/task64_mounted_host_test.go"
[[ ! -e "$fixture" && ! -e "$bridge" && ! -L "$fixture" && ! -L "$bridge" ]]
cleanup() {
  rm -f -- "$RT_ROOT/$fixture" "$RT_ROOT/$bridge"
}
trap cleanup EXIT
printf '%s\n' "$base" > "$RT_ARTIFACTS/base.txt"
printf '%s\n' "$MOUNTED_CANDIDATE_TREE" > "$RT_ARTIFACTS/candidate-tree.txt"
cp "$MOUNTED_INPUTS/INPUTS.sha256" "$RT_ARTIFACTS/"
tar -xzf "$MOUNTED_INPUTS/original-acceptance.tar.gz" -C "$root" \
  acceptance/acl-host-bridge.py acceptance/host_driver.py acceptance/backlink_fixture.py
assets="$root/acceptance"

[[ $(bun --version) == $(tr -d '\r\n' < .bun-version) ]]
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
bun packages/contracts/scripts/gen-api.ts
(cd packages/contracts && bun run gen:go --check)
(cd packages/pi-envoy && bun run build)
mkdir "$assets/omp"
cp -a packages/pi-envoy/{dist,bin,package.json} "$assets/omp/"
(cd packages/claude-envoy && bun scripts/build.ts --out "$assets/claude" && bun scripts/build.ts --codex-out "$assets/codex" --dist "$assets/claude/dist")
(
  cd "$assets"
  sha256sum {omp,claude,codex}/dist/dispatch.js {omp,claude}/bin/dispatch claude/dist/session-hook.js \
    codex/dist/envoy-channel.js omp/package.json claude/hooks/hooks.json codex/.codex-plugin/plugin.json
) | tee "$RT_ARTIFACTS/host-build-digests.txt"
[[ $(git write-tree) == "$MOUNTED_CANDIDATE_TREE" ]]
git diff --exit-code

cp -- "$MOUNTED_INPUTS/task64_mounted_test.go" "$fixture"
cp -- "$MOUNTED_INPUTS/task64_mounted_host_test.go" "$bridge"
result=0
(
  cd packages/envoy
  env BACKLINK_ACCEPTANCE_ASSETS="$assets" go test -json -count=1 -parallel 1 -timeout 6m \
    -run '^TestTask64MountedReferences$' ./internal/dispatch/api
) | tee "$RT_ARTIFACTS/mounted-go.jsonl" || result=$?
printf '%s\n' "$result" > "$RT_ARTIFACTS/mounted-exit.txt"
(( result == 0 )) || exit "$result"
python3 -B "$MOUNTED_INPUTS/verify-mounted.py" "$RT_ARTIFACTS" | tee "$RT_ARTIFACTS/mounted-verdict.json"
git diff --exit-code
[[ $(git write-tree) == "$MOUNTED_CANDIDATE_TREE" ]]
