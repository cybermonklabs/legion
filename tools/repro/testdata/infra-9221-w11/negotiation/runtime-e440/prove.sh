set -euo pipefail
case "${RT_INPUTS:?}" in
  "${RUNNER_TEMP:?}"/w11-input.*) test -w "$RT_INPUTS" ;;
  *) printf 'The worker must stage the input in its writable temporary directory\n' >&2; exit 1 ;;
esac
out=/work/w11-evidence
mkdir -p "$out"
python3 - <<'PY'
import os, urllib.parse
parsed = urllib.parse.urlsplit(os.environ['LEGION_TEST_PG_DSN'])
assert parsed.hostname in ('127.0.0.1', 'localhost', '::1')
assert not ({'host', 'hostaddr'} & urllib.parse.parse_qs(parsed.query).keys())
PY
read -r checkout baseline_tree successor_tree < "$RT_INPUTS/w11-trees.txt"
test "$(git rev-parse HEAD)" = "$checkout"
sha256sum "$RT_INPUTS/held-writer.patch" "$RT_INPUTS/successor.patch" "$RT_INPUTS/issue_wire_test.go" "$RT_INPUTS/issue_client_test.go" "$RT_INPUTS/old-v1-schema.json" "$RT_INPUTS/old-v2-schema.json" | tee "$out/inputs.log"
git apply --cached --binary "$RT_INPUTS/held-writer.patch"
test "$(git write-tree)" = "$baseline_tree"
git apply --binary "$RT_INPUTS/held-writer.patch"
git diff --exit-code
python3 - "$out" "$RT_INPUTS" <<'PY'
import json, pathlib, sys
out, inputs = map(pathlib.Path, sys.argv[1:])
for name, package in [
    ('issue_wire', 'envoy/internal/dispatch/api'),
    ('issue_client', 'daemon/internal/dispatch'),
]:
    source = pathlib.Path.cwd() / 'packages' / package / f'w11_{name}_test.go'
    assert not source.exists()
    (out / f'{name}.overlay.json').write_text(json.dumps({'Replace': {str(source): str(inputs / f'{name}_test.go')}}))
PY
wire='^TestW11IssueWireAgainstOldAndNewSchemas$'
if env DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" go -C packages/envoy test -count=1 -p 6 -v -timeout=10m -overlay="$out/issue_wire.overlay.json" -run "$wire" ./internal/dispatch/api > "$out/held-writer-red.log" 2>&1; then
  cat "$out/held-writer-red.log"
  echo 'ERROR: the held writer passed the compatibility control'
  exit 1
fi
cat "$out/held-writer-red.log"
grep -F 'old client rejected the real response' "$out/held-writer-red.log"
grep -F 'requirements_as_nodes presence=true value=false, want presence=false' "$out/held-writer-red.log"
if grep -F -- '--- SKIP:' "$out/held-writer-red.log"; then
  exit 1
fi

git apply --cached --binary "$RT_INPUTS/successor.patch"
test "$(git write-tree)" = "$successor_tree"
git apply --binary "$RT_INPUTS/successor.patch"
git diff --exit-code
printf 'base_checkout=%s held_writer_tree=%s private_successor_tree=%s\n' "$checkout" "$baseline_tree" "$successor_tree" | tee "$out/source.txt"
statuses=()
run() {
  local name=$1
  shift
  local status=0
  "$@" > "$out/$name.log" 2>&1 || status=$?
  cat "$out/$name.log"
  printf '%s exit=%d\n' "$name" "$status" | tee -a "$out/statuses.txt"
  statuses+=("$status")
}
run openapi-generate go -C packages/envoy run ./cmd/dispatch openapi
git diff --binary --full-index -- packages/contracts/schemas > "$out/generated-openapi.patch"
git diff --name-only -- packages/contracts/schemas > "$out/generated-openapi-paths.txt"
run openapi-check go -C packages/envoy run ./cmd/dispatch openapi --check
run bun-install /work/bin/rt-npm-cache bun install --ignore-scripts --frozen-lockfile
run contract-types bun --cwd packages/contracts run gen:api
run recordings bun --cwd packages/dispatch test --timeout 60000 ./e2e/stub/recordings-contract.test.ts
run daemon-wire-build go -C packages/daemon test -p 6 -overlay="$out/issue_client.overlay.json" -c -o "$RUNNER_TEMP/w11-daemon-wire" ./internal/dispatch
run envoy-wire env W11_CLIENT_CHECK="$RUNNER_TEMP/w11-daemon-wire" DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" go -C packages/envoy test -count=1 -p 6 -v -timeout=10m -overlay="$out/issue_wire.overlay.json" -run '^(TestW11IssueWireAgainstOldAndNewSchemas|TestTheMarkWaitsForEveryBuildToHoldTheHeadLock|TestChildCheckReadUsesTheRequestViewer)$' ./internal/dispatch/api
run daemon-client go -C packages/daemon test -count=1 -p 6 -v -timeout=10m ./internal/dispatch
run daemon-basis go -C packages/daemon test -count=1 -p 6 -v -timeout=10m -run '^Test.*(Gate|Basis|View|Reparent|MarkedChild|MarkedParent|Grandchild|OwnComment|UnmarkedIssue)' ./internal/api ./internal/daemon ./internal/workflow
cp "$RT_INPUTS/issue_wire_test.go" "$RT_INPUTS/issue_client_test.go" "$out"
python3 - "$out" "$RT_INPUTS/required-passes.txt" <<'PY'
from pathlib import Path
import sys
out, required = map(Path, sys.argv[1:])
for line in required.read_text().splitlines():
    log, name = line.split()
    content = (out / f'{log}.log').read_text()
    assert f'--- PASS: {name} (' in content, (log, name, 'not passed')
    assert f'--- SKIP: {name} (' not in content, (log, name, 'skipped')
    print(f'WITNESSED {log} {name}')
wire = (out / 'envoy-wire.log').read_text()
for marked in ('false', 'true'):
    assert f'real daemon verified marked={marked}' in wire, marked
PY
for status in "${statuses[@]}"; do
  test "$status" -eq 0
done
