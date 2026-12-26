#!/usr/bin/env bash
set -euo pipefail

fail() {
  printf 'singleton-tc2: %s\n' "$*" >&2
  exit 2
}

(($# == 2)) || fail 'usage: run.sh positive|control artifact-name'
readonly positive=590a35fc61899d4e30a57a86ff2aa5f95510c913
readonly control=7e31c45a7cc280ce8d1488026fc2ddfd0468fbf8
readonly previous=37d878d6cbc70cddcccbd6b65be60d495d1d9f6d
readonly floor=legion-envoy-v30.11.0
readonly fixture_sha=9c929fe0579fced94b41687e614e96ed0791f50c17c65e9303e6db958700756d
case $1 in
  positive) base=$positive; expected_tree=2ab9e6114a93309458651439dc762edcb6e20f57 ;;
  control) base=$control; expected_tree=c82e48bdbbe112d07e359242fe3506d066fbe160 ;;
  *) fail 'the first argument must be positive or control' ;;
esac
readonly variant=$1 base expected_tree
[[ $2 =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ ]] || fail 'artifact-name must be one path segment'
readonly out=/work/out/$2
[[ ${RT_ROOT:-} == /work/src && ${RT_SECOND_ROOT:-} == /work/second ]] || fail 'run only through LEGION_REMOTE_TEST --script with --second-ref'
cd "$RT_ROOT"
readonly root=$PWD
own=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
[[ $own == "$root/scratch/infra-7423-singleton-procedure" ]] || fail 'install the procedure at scratch/infra-7423-singleton-procedure'
readonly own adapter=scratch/infra-7423-singleton-procedure
[[ -d $out && -z $(find "$out" -mindepth 1 -maxdepth 1 -print -quit) ]] || fail "--artifacts must create an empty $out"
readonly work=$(mktemp -d "${TMPDIR:?}/singleton-tc2.XXXXXX")
bazel_started=0
test_status=not-run
finish() {
  local status=$? shutdown_status=not-started
  trap - EXIT
  set +e
  if ((bazel_started)); then
    "$work/bin/bazel" --output_base="$work/bazel" --host_jvm_args=-Xmx3072m shutdown >"$out/bazel-shutdown.log" 2>&1
    shutdown_status=$?
  fi
  printf 'script_exit=%s\nbazel_test_exit=%s\nbazel_shutdown_exit=%s\n' "$status" "$test_status" "$shutdown_status" >"$out/exits.txt"
  (cd "$out" && find . -type f ! -path './artifacts.sha256' -print0 | LC_ALL=C sort -z | xargs -0 -r sha256sum) >"$out/artifacts.sha256"
  exit "$status"
}
trap finish EXIT
mkdir "$out/provenance" "$work/bin"
printf '%q ' "$0" "$@" >"$out/provenance/script-command.txt"
printf '\n' >>"$out/provenance/script-command.txt"
printf '%s\n' "$variant" >"$out/provenance/variant.txt"
cp -a "$own/." "$out/provenance/procedure"
[[ $(uname -m) == x86_64 ]] || fail 'this diagnostic retains the target x86_64 restriction'
[[ -x /work/bin/rt-npm-cache ]] || fail 'the runner did not supply rt-npm-cache'
[[ -z ${TWO_BUILDS_PREVIOUS:-} ]] || fail 'TWO_BUILDS_PREVIOUS is not an input of this diagnostic'
unset TWO_BUILDS_PREVIOUS TEST_TOTAL_SHARDS TEST_SHARD_INDEX TEST_SHARD_STATUS_FILE TESTBRIDGE_TEST_ONLY TESTBRIDGE_TEST_RUNNER_FAIL_FAST DISPATCH_TWOBUILD_DEDICATED_TESTS
snapshot=$(git rev-parse HEAD)
readonly snapshot
fetch_args=(--no-tags --filter=blob:none)
[[ $(git rev-parse --is-shallow-repository) != true ]] || fetch_args+=(--unshallow)
git fetch "${fetch_args[@]}" origin "$snapshot" "$control" "refs/tags/$floor:refs/tags/$floor" >"$out/history-fetch.log" 2>&1
[[ $(git rev-parse "$snapshot^@") == "$base" ]] || fail 'the scratch snapshot must have exactly the selected base as its sole parent'
[[ $(git rev-parse "$base^{tree}") == "$expected_tree" ]] || fail 'the selected base tree differs from its frozen identity'
[[ $(git rev-parse "$control^@") == "$positive" ]] || fail 'the old-classifier control is not the sole child of the positive'
[[ $(git -C "$RT_SECOND_ROOT" rev-parse HEAD) == "$previous" ]] || fail 'the second checkout is not exact37'
[[ $(git rev-parse "$previous^{tree}") == 577d512d38e922d79574f99ec0f1782c9764052b ]] || fail 'the comparison source tree is not exact37'
git merge-base --is-ancestor "$previous" "$base"
git merge-base --is-ancestor "$floor" "$previous"
git diff --exit-code HEAD -- >"$out/provenance/initial-working-tree.diff"
[[ -z $(git ls-files --others --exclude-standard) ]] || fail 'the scratch checkout holds untracked input'
git -C "$RT_SECOND_ROOT" diff --exit-code HEAD -- >"$out/provenance/second-working-tree.diff"
[[ -z $(git -C "$RT_SECOND_ROOT" ls-files --others --exclude-standard) ]] || fail 'the second checkout holds untracked input'
git diff --binary --no-ext-diff --no-renames "$base" "$snapshot" -- . ":(exclude)$adapter/**" >"$out/provenance/common-fixture.diff"
printf '%s  %s\n' "$fixture_sha" "$own/fixture.patch" | sha256sum -c -
readonly fixture=packages/envoy/cmd/dispatch/processes_test.go
[[ $(git diff --name-only "$base" "$snapshot" -- . ":(exclude)$adapter/**") == "$fixture" ]] || fail 'the only common source overlay must be the reviewed fixture move'
git show "$base:$fixture" >"$work/processes.before.go"
python3 - "$work/processes.before.go" "$fixture" "$own/fixture.patch" <<'PY'
import difflib
import sys
from pathlib import Path

before = Path(sys.argv[1]).read_text().splitlines(keepends=True)
after = Path(sys.argv[2]).read_text().splitlines(keepends=True)
actual = "".join(difflib.unified_diff(before, after, fromfile="a/" + sys.argv[2], tofile="b/" + sys.argv[2]))
if actual.encode() != Path(sys.argv[3]).read_bytes():
    raise SystemExit("the common fixture overlay differs from the frozen fixture.patch")
PY
cp -- "$own/fixture.patch" "$out/provenance/fixture.patch"
git diff --binary --no-ext-diff --no-renames "$positive" "$control" >"$out/provenance/old-classifier.diff"
git show --no-patch --format='%H %T %P %s' "$snapshot" "$positive" "$control" "$previous" "$floor" >"$out/provenance/commits.txt"
git ls-tree -r "$snapshot" >"$out/provenance/snapshot-tree.txt"
git ls-tree -r "$base" >"$out/provenance/candidate-tree.txt"
git ls-tree -r "$previous" >"$out/provenance/previous-tree.txt"
git archive --format=tar --output="$out/provenance/snapshot-source.tar" "$snapshot"
git archive --format=tar --output="$out/provenance/candidate-source.tar" "$base"
git archive --format=tar --output="$out/provenance/previous-source.tar" "$previous"
git -C "$RT_SECOND_ROOT" archive --format=tar --output="$work/second-source.tar" HEAD
cmp -- "$out/provenance/previous-source.tar" "$work/second-source.tar"
[[ $(git rev-parse "$base:packages/envoy/cmd/dispatch/BUILD.bazel") == 5f7a78d7c8608f7598c38597d3188c89a67dfa27 ]] || fail 'the reviewed BUILD input changed'
[[ $(git rev-parse "$previous:packages/envoy/scripts/build-dispatch-build.sh") == $(git hash-object packages/envoy/scripts/build-dispatch-build.sh) ]] || fail 'the non-release build script differs from exact37'
[[ $(<.bun-version) == $(git -C "$RT_SECOND_ROOT" show HEAD:.bun-version) && $(bun --version) == $(<.bun-version) ]] || fail 'the runner Bun or the previous Bun pin differs'
source .github/scripts/ci-tools.sh
version=$(ci_tools_field bazel version)
[[ $(tr -d '[:space:]' <.bazelversion) == "$version" ]] || fail 'the Bazel version and tool row differ'
ci_tools_fetch bazel "$work/bin/bazel" >"$out/bazel-install.log" 2>&1
chmod 0755 "$work/bin/bazel"
{ go version; bun --version; printf 'bazel=%s\n' "$version"; sha256sum "$work/bin/bazel"; } >"$out/provenance/toolchain.txt"
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts >"$out/bun-install.log" 2>&1
git diff --exit-code HEAD -- >"$out/provenance/after-install.diff"
readonly real_bun=$(command -v bun)
cat >"$work/bin/bun" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
if [[ ${1:-} == install ]]; then
  exec /work/bin/rt-npm-cache "$SINGLETON_REAL_BUN" "$@"
fi
exec "$SINGLETON_REAL_BUN" "$@"
SH
chmod 0755 "$work/bin/bun"
SINGLETON_REAL_BUN="$real_bun" PATH="$work/bin:$PATH" bash packages/envoy/scripts/build-dispatch-build.sh --commit "$previous" --out "$work/previous" --receipt "$out/previous-build.receipt" >"$out/previous-build.log" 2>&1
[[ $(<"$work/previous/COMMIT") == "$previous" ]] || fail 'the non-release build has the wrong stamp'
[[ -x $work/previous/envoy-dispatch && -s $work/previous/dispatch.js && -s $work/previous/web/index.html && -d $work/previous/web/assets && -d $work/previous/pmdoc/testdata/corpus && -s $work/previous/pmdoc/schema/blocks.json && -s $work/previous/text/testdata/dispatch-text-references.json && -s $work/previous/text/testdata/dispatch-href-references.json ]] || fail 'the non-release build is incomplete'
(cd "$work/previous" && find . -type f -print0 | LC_ALL=C sort -z | xargs -0 -r sha256sum) >"$out/previous-build.sha256"
readonly package=packages/envoy/cmd/dispatch
tar -cf "$out/previous-build.tar" -C "$work/previous" .
chmod a-w "$out/previous-build.tar" "$out/previous-build.receipt" "$out/previous-build.sha256"
cp -- "$out/previous-build.tar" "$package/singleton-previous37.tar"
cp -- "$own/build.bzl" "$package/singleton-build.bzl"
cp -- "$package/BUILD.bazel" "$out/provenance/BUILD.before.bazel"
stamps=0
{
  printf 'load(":singleton-build.bzl", "singleton_previous_build")\n'
  while IFS= read -r line || [[ -n $line ]]; do
    if [[ $line == '_CURRENT_COMMIT = "1111111111111111111111111111111111111111"' ]]; then
      printf '_CURRENT_COMMIT = "%s"\n' "$base"
      stamps=$((stamps + 1))
    else
      printf '%s\n' "$line"
    fi
  done <"$package/BUILD.bazel"
  printf '\n'
  cat -- "$own/build.append.bazel"
} >"$work/BUILD.bazel"
((stamps == 1)) || fail 'the reviewed BUILD has no unique candidate stamp'
mv -- "$work/BUILD.bazel" "$package/BUILD.bazel"
cp -- "$package/BUILD.bazel" "$out/provenance/BUILD.effective.bazel"
git diff --binary --no-ext-diff HEAD -- >"$out/provenance/runtime-adapter.diff"
sha256sum "$package/singleton-previous37.tar" "$package/singleton-build.bzl" "$package/BUILD.bazel" >"$out/provenance/declared-adapter.sha256"
export LEGION_BASE_SHA=$base
unset CI_COMPARISON_KIND
export LEGION_BASE_SNAPSHOTS="$work/change-base"
python3 bazel/stage-change-base.py --fetch-missing-blobs "$LEGION_BASE_SHA" "$LEGION_BASE_SNAPSHOTS" >"$out/change-base.log" 2>&1
readonly label=//packages/envoy/cmd/dispatch:singleton_tc2_test
command=("$work/bin/bazel" --output_base="$work/bazel" --host_jvm_args=-Xmx3072m test --config=ci --nocache_test_results --runs_per_test=1 --flaky_test_attempts=1 --experimental_remote_cache_eviction_retries=0 --jobs=5 --local_resources=cpu=5 --local_test_jobs=1 --test_env=GOMAXPROCS=5 --test_env=GO_TEST_WRAP_TESTV=1 --nozip_undeclared_test_outputs --build_event_json_file="$out/bep.json" --nobuild_event_json_file_path_conversion --build_metadata="COMMIT_SHA=$snapshot" --build_metadata="CANDIDATE_SOURCE=$base" --build_metadata="PREVIOUS_SOURCE=$previous" "$label")
printf '%q ' "${command[@]}" >"$out/bazel-command.txt"
printf '\n' >>"$out/bazel-command.txt"
bazel_started=1
test_status=0
"${command[@]}" >"$out/bazel.log" 2>&1 || test_status=$?
printf '%s\n' "$test_status" >"$out/bazel-test.exit"
cat -- "$out/bazel.log"
capture_status=0
python3 - "$out" "$label" <<'PY' || capture_status=$?
import hashlib
import json
import shutil
import sys
from pathlib import Path
from urllib.parse import unquote, urlparse

out = Path(sys.argv[1])
label = sys.argv[2]
case = "TestTwoBuildsReadAndEditEachOthersDocuments"
results = []
for line in (out / "bep.json").read_text().splitlines():
    event = json.loads(line)
    identity = event.get("id", {}).get("testResult", {})
    if identity.get("label", "").removeprefix("@@") == label:
        results.append((identity, event["testResult"]))
files = []
observations = []
for number, (identity, result) in enumerate(results):
    logs = [entry for entry in result.get("testActionOutput", []) if entry.get("name") == "test.log"]
    if len(logs) != 1:
        raise SystemExit("the test result does not name exactly one original test.log")
    uri = urlparse(logs[0].get("uri", ""))
    source = Path(unquote(uri.path))
    if uri.scheme != "file" or not source.is_file() or "/testlogs/" not in str(source):
        raise SystemExit("the original test.log is not available locally: " + str(source))
    destination = out / "testlogs" / str(number)
    shutil.copytree(source.parent, destination, symlinks=False)
    records = []
    for report in destination.rglob("casecap/*.jsonl"):
        for line in report.read_text().splitlines():
            record = json.loads(line)
            if "case" in record:
                records.append(record)
    observations.append({"id": identity, "result": result, "case_records": records})
    for file in sorted(destination.rglob("*")):
        if file.is_file():
            with file.open("rb") as stream:
                digest = hashlib.file_digest(stream, "sha256").hexdigest()
            files.append({"path": str(file.relative_to(out)), "bytes": file.stat().st_size, "sha256": digest})
(out / "test-evidence.json").write_text(json.dumps({"results": observations, "files": files}, indent=2) + "\n")
if len(observations) != 1:
    raise SystemExit("the BEP does not contain exactly one execution of the singleton target")
observation = observations[0]
result = observation["result"]
if result.get("cachedLocally") or result.get("executionInfo", {}).get("cachedRemotely"):
    raise SystemExit("the singleton target returned a cached result")
records = observation["case_records"]
if len(records) != 1 or records[0]["case"] != case:
    raise SystemExit("the original case ledger does not contain exactly one intended top-level case")
PY
printf '%s\n' "$capture_status" >"$out/artifact-capture.exit"
if ((test_status != 0)); then
  exit "$test_status"
fi
exit "$capture_status"
