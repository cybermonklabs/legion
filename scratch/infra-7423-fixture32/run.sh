#!/usr/bin/env bash
set -euo pipefail

(($# == 2)) || { echo 'usage: run.sh delivery|references artifact-name' >&2; exit 2; }
case $1 in
  delivery) label=//packages/envoy/cmd/dispatch:fixture32_shutdown_delivery; case_name=TestFixture32NormalStopStoresItsLeavingEvent ;;
  references) label=//packages/envoy/cmd/dispatch:fixture32_references; case_name=TestEachBuildAloneAnswersTheReferencesRoutesAlike ;;
  *) exit 2 ;;
esac
[[ $2 =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ ]] || exit 2
out=/work/out/$2
[[ ${RT_ROOT:-} == /work/src && -d $out ]] || exit 2
cd "$RT_ROOT"
base=590a35fc61899d4e30a57a86ff2aa5f95510c913
snapshot=$(git rev-parse HEAD)
work=$(mktemp -d "${TMPDIR:?}/fixture32.XXXXXXXX")
mkdir -p "$work/bin" "$out/provenance"
bazel_started=0
status=not-run
finish() {
  local exit_status=$?
  trap - EXIT
  set +e
  if ((bazel_started)); then
    "$work/bin/bazel" --output_base="$work/bazel" --host_jvm_args=-Xmx3072m shutdown >"$out/bazel-shutdown.log" 2>&1
  fi
  printf 'script_exit=%s\ntest_exit=%s\n' "$exit_status" "$status" >"$out/exits.txt"
  (cd "$out" && find . -type f ! -name artifacts.sha256 -print0 | LC_ALL=C sort -z | xargs -0 -r sha256sum) >"$out/artifacts.sha256"
  exit "$exit_status"
}
trap finish EXIT
unset TWO_BUILDS_PREVIOUS TEST_TOTAL_SHARDS TEST_SHARD_INDEX TEST_SHARD_STATUS_FILE TESTBRIDGE_TEST_ONLY TESTBRIDGE_TEST_RUNNER_FAIL_FAST DISPATCH_TWOBUILD_DEDICATED_TESTS
fetch=(--no-tags --filter=blob:none)
[[ $(git rev-parse --is-shallow-repository) != true ]] || fetch+=(--unshallow)
git fetch "${fetch[@]}" origin "$snapshot" >"$out/history-fetch.log" 2>&1
[[ $(git rev-parse "$snapshot^@") == "$base" ]] || { echo 'snapshot is not a direct child of590' >&2; exit 2; }
git diff --exit-code HEAD -- >"$out/provenance/initial-working-tree.diff"
sha256sum -c scratch/infra-7423-fixture32/inputs.sha256 >"$out/provenance/input-verification.txt"
git diff --binary --no-ext-diff --no-renames "$base" "$snapshot" >"$out/provenance/snapshot.diff"
git show --no-patch --format='%H %T %P %s' "$snapshot" "$base" >"$out/provenance/commits.txt"
cp -a scratch/infra-7423-fixture32 "$out/provenance/procedure"
export LEGION_BASE_SHA=$base
unset CI_COMPARISON_KIND
export LEGION_BASE_SNAPSHOTS="$work/change-base"
python3 bazel/stage-change-base.py --fetch-missing-blobs "$LEGION_BASE_SHA" "$LEGION_BASE_SNAPSHOTS" >"$out/change-base.log" 2>&1
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$work/bin/bazel" >"$out/bazel-install.log" 2>&1
chmod 0755 "$work/bin/bazel"
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts >"$out/bun-install.log" 2>&1
git diff --exit-code HEAD -- >"$out/provenance/after-install.diff"
command=("$work/bin/bazel" --output_base="$work/bazel" --host_jvm_args=-Xmx3072m test --config=ci --nocache_test_results --runs_per_test=1 --flaky_test_attempts=1 --experimental_remote_cache_eviction_retries=0 --jobs=5 --local_resources=cpu=5 --local_test_jobs=1 --test_env=GOMAXPROCS=5 --test_env=GO_TEST_WRAP_TESTV=1 --nozip_undeclared_test_outputs --build_event_json_file="$out/bep.json" --nobuild_event_json_file_path_conversion --build_metadata="COMMIT_SHA=$snapshot" --build_metadata="CANDIDATE_SOURCE=$base" "$label")
printf '%q ' "${command[@]}" >"$out/command.txt"
printf '\n' >>"$out/command.txt"
bazel_started=1
status=0
"${command[@]}" >"$out/bazel.log" 2>&1 || status=$?
printf '%s\n' "$status" >"$out/bazel-test.exit"
cat "$out/bazel.log"
capture=0
python3 - "$out" "$label" "$case_name" <<'PY' || capture=$?
import hashlib
import json
from pathlib import Path
import shutil
import sys
from urllib.parse import unquote, urlparse

out, label, case = Path(sys.argv[1]), sys.argv[2], sys.argv[3]
results = []
for line in (out / 'bep.json').read_text().splitlines():
    event = json.loads(line)
    identity = event.get('id', {}).get('testResult', {})
    if identity.get('label', '').removeprefix('@@') == label:
        results.append((identity, event['testResult']))
observations, files = [], []
for i, (identity, result) in enumerate(results):
    logs = [entry for entry in result.get('testActionOutput', []) if entry.get('name') == 'test.log']
    if len(logs) != 1:
        raise SystemExit('result has no unique original test.log')
    uri = urlparse(logs[0].get('uri', ''))
    source = Path(unquote(uri.path))
    if uri.scheme != 'file' or not source.is_file() or '/testlogs/' not in str(source):
        raise SystemExit('original test.log unavailable: ' + str(source))
    destination = out / 'testlogs' / str(i)
    shutil.copytree(source.parent, destination, symlinks=False)
    records = []
    for report in destination.rglob('casecap/*.jsonl'):
        for line in report.read_text().splitlines():
            record = json.loads(line)
            if 'case' in record:
                records.append(record)
    observations.append({'id': identity, 'result': result, 'case_records': records})
    for file in sorted(destination.rglob('*')):
        if file.is_file():
            with file.open('rb') as stream:
                digest = hashlib.file_digest(stream, 'sha256').hexdigest()
            files.append({'path': str(file.relative_to(out)), 'bytes': file.stat().st_size, 'sha256': digest})
(out / 'test-evidence.json').write_text(json.dumps({'results': observations, 'files': files}, indent=2) + '\n')
if len(observations) != 1:
    raise SystemExit('BEP did not report exactly one singleton execution')
result = observations[0]['result']
if result.get('cachedLocally') or result.get('executionInfo', {}).get('cachedRemotely'):
    raise SystemExit('singleton result was cached')
records = observations[0]['case_records']
if len(records) != 1 or records[0]['case'] != case:
    raise SystemExit('case ledger did not name exactly one intended top-level test')
PY
printf '%s\n' "$capture" >"$out/artifact-capture.exit"
((status == 0)) || exit "$status"
exit "$capture"
