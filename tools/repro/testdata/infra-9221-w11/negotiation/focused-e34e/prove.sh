set -euo pipefail
case "${RT_INPUTS:?}" in
  "${RUNNER_TEMP:?}"/w11-input.*) test -w "$RT_INPUTS" ;;
  *) printf 'The worker must stage input in its writable temporary directory\n' >&2; exit 1 ;;
esac
out=/work/w11-evidence
mkdir -p "$out"
python3 - <<'PY'
import os, urllib.parse
parsed = urllib.parse.urlsplit(os.environ['LEGION_TEST_PG_DSN'])
assert parsed.hostname in ('127.0.0.1', 'localhost', '::1')
assert not ({'host', 'hostaddr'} & urllib.parse.parse_qs(parsed.query).keys())
PY
read -r checkout candidate_tree < "$RT_INPUTS/w11-trees.txt"
test "$(git rev-parse HEAD)" = "$checkout"
sha256sum "$RT_INPUTS"/{candidate.patch,w11-trees.txt,required-focused.txt,prove.sh} | tee "$out/inputs.log"
git apply --cached --binary "$RT_INPUTS/candidate.patch"
test "$(git write-tree)" = "$candidate_tree"
git apply --binary "$RT_INPUTS/candidate.patch"
git diff --exit-code
printf 'base_checkout=%s candidate_tree=%s\n' "$checkout" "$candidate_tree" | tee "$out/source.txt"

failed=0
run() {
  local name=$1
  shift
  local status=0
  "$@" > "$out/$name.log" 2>&1 || status=$?
  cat "$out/$name.log"
  printf '%s exit=%d\n' "$name" "$status" | tee -a "$out/statuses.txt"
  if ((status != 0)); then failed=1; fi
  return "$status"
}

golden=packages/contracts/fixtures/approval-readers/daemon-approval-reads.json
replay=TestBaselineApprovalReadReplaysTheCapturedAnswers
run update-approval-replay go -C packages/daemon test -count=1 -v -timeout=10m -run "^${replay}$" ./internal/dispatch -update
cmp -s <(git diff --name-only) <(printf '%s\n' "$golden")
python3 - "$golden" <<'PY'
import json, pathlib, subprocess, sys
file = sys.argv[1]
expected = json.loads(subprocess.check_output(['git', 'show', ':' + file]))
actual = json.loads(pathlib.Path(file).read_bytes())
captured = json.loads(pathlib.Path(file).with_name('v1-artifact.json').read_bytes())
assert len(expected) == 7 and expected.keys() == actual.keys() == captured.keys()
for name, scenario in actual.items():
    input_approval = captured[name]['approval']
    approval = scenario['approval']
    assert 'QueryRevision' in approval and approval.pop('QueryRevision') == input_approval.get('query_revision'), name
    assert 'ContentSHA256' in approval and approval.pop('ContentSHA256') == input_approval.get('content_sha256'), name
assert actual == expected, 'the replay changed a request, an existing result, or an assertion'
print('All seven replay results preserve their earlier values and add only the two captured approval fields.')
PY
git diff --check
git diff --binary --full-index -- "$golden" > "$out/approval-replay.patch"
git add -- "$golden"
printf 'tested_tree=%s\n' "$(git write-tree)" | tee -a "$out/source.txt"
git diff --exit-code
run replay go -C packages/daemon test -count=1 -v -timeout=10m -run "^${replay}$" ./internal/dispatch || :
basis=$(paste -sd '|' "$RT_INPUTS/required-focused.txt")
run daemon-basis go -C packages/daemon test -count=1 -p 6 -v -timeout=10m -run "^($basis)$" ./internal/api ./internal/daemon || :
if run bun-install /work/bin/rt-npm-cache bun install --ignore-scripts --frozen-lockfile; then
  run contract-types bash -c 'cd packages/contracts && bun run gen:api' || :
  run recordings bash -c 'cd packages/dispatch && bun test --timeout 60000 ./e2e/stub/recordings-contract.test.ts' || :
fi
git diff --exit-code
python3 - "$out" "$RT_INPUTS/required-focused.txt" <<'PY'
import pathlib, re, sys
out, required = map(pathlib.Path, sys.argv[1:])
names = required.read_text().splitlines()
assert len(names) == len(set(names)) == 13
basis = (out / 'daemon-basis.log').read_text()
for name in names:
    assert f'--- PASS: {name} (' in basis and f'--- SKIP: {name} (' not in basis, name
    print(f'WITNESSED daemon-basis {name}')
assert all(line in basis for line in (
    "--- PASS: TestAMarkedParentAndChildRegisterWithNoVerificationDocument/parent_registers_both_steps_on_its_primary_approval (",
    "--- PASS: TestAMarkedParentAndChildRegisterWithNoVerificationDocument/child_registers_both_steps_on_the_parent's_primary_approval (",
))
replay = (out / 'replay.log').read_text()
assert '--- PASS: TestBaselineApprovalReadReplaysTheCapturedAnswers (' in replay
assert len(re.findall(r'^    --- PASS: TestBaselineApprovalReadReplaysTheCapturedAnswers/', replay, re.M)) == 7
assert 'scripts/gen-api.ts' in (out / 'contract-types.log').read_text()
recordings = (out / 'recordings.log').read_text()
assert re.search(r'^\s+297 pass\s*$', recordings, re.M), 'expected the 297-case recording suite'
assert re.search(r'^\s+0 fail\s*$', recordings, re.M)
assert 'Ran 297 tests across 1 file' in recordings
assert all('--- SKIP:' not in part for part in (basis, replay))
print('WITNESSED 13 named daemon tests, seven replay scenarios, the generator, and 297 recordings in one file.')
PY
exit "$failed"
