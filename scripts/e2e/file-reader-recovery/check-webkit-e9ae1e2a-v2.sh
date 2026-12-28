#!/usr/bin/env bash
set -euo pipefail

base=7c29a8211264f074d26696e7b12e3a79ab7ef2c5
candidate=e9ae1e2a1a2305e1ff359a0b5f7194cb9df52f39
expected_tree=463374ec44aaf5f0c6d1f93f0fb0af4dedd63ec4
bazel_version=8.9.0
bazel_digest=bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa
fixture=packages/dispatch/BUILD.bazel
label=//packages/dispatch:e2e_stub_webkit
bazel_bin=/work/tmp/viewer-bazel-${bazel_version}
out=/work/out/webkit
source_paths=(bazel/chromium.bzl bazel/webkit-runtime.lock.json "$fixture"
    packages/dispatch/browser-groups.bzl packages/dispatch/e2e/webkit-media-runtime.stub.e2e.ts)

[[ $(git rev-parse HEAD) == "$base" ]]
git apply --whitespace=error "$RT_INPUTS/webkit.patch"
git add -- "${source_paths[@]}"
actual_tree=$(git write-tree)
printf 'VIEWER_WEBKIT_BASE=%s CANDIDATE=%s TREE=%s\n' "$base" "$candidate" "$actual_tree"
[[ $actual_tree == "$expected_tree" ]]
git diff --exit-code
sha256sum "$RT_INPUTS/webkit.patch" "$RT_INPUTS/webkit-check.sh"
[[ $(<.bazelversion) == "$bazel_version" ]]
curl --fail --silent --show-error --location --max-time 150 \
    "https://github.com/bazelbuild/bazel/releases/download/${bazel_version}/bazel-${bazel_version}-linux-x86_64" \
    --output "$bazel_bin"
printf '%s  %s\n' "$bazel_digest" "$bazel_bin" | sha256sum --check
chmod 0755 "$bazel_bin"
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
mkdir -p "$out"

run_waveform() {
    local arm=$1 exit_code=0 logs
    local -a bazel=("$bazel_bin" --host_jvm_args=-Xmx3g)
    mkdir "$out/$arm"
    LEGION_BASE_SHA="$base" "${bazel[@]}" test --config=ci --nocache_test_results \
        --jobs=7 --build_metadata="COMMIT_SHA=$candidate" \
        --build_event_json_file="$out/$arm/bep.json" \
        --nobuild_event_json_file_path_conversion "$label" || exit_code=$?
    printf '%s\n' "$exit_code" > "$out/$arm/exit"
    logs=$("${bazel[@]}" info bazel-testlogs)
    cp "$logs/packages/dispatch/e2e_stub_webkit/test.log" "$logs/packages/dispatch/e2e_stub_webkit/test.xml" "$out/$arm/"
}

# Change only the marker the row requires under the actual Bazel test runner.
python3 - "$fixture" <<'PY'
from pathlib import Path
import sys

path = Path(sys.argv[1])
source = path.read_text()
old = '"DISPATCH_E2E_BAZEL_BROWSER": "1",'
if source.count(old) != 1:
    raise ValueError('expected one WebKit Browser marker declaration')
path.write_text(source.replace(old, '"DISPATCH_E2E_BAZEL_BROWSER": "0",', 1))
PY
run_waveform marker-red
git restore --worktree -- "$fixture"
git diff --exit-code
[[ $(git write-tree) == "$expected_tree" ]]
[[ $(<"$out/marker-red/exit") == 3 ]]
grep -F 'the Bazel WebKit inventory marker is missing' "$out/marker-red/test.log"
run_waveform candidate
[[ $(<"$out/candidate/exit") == 0 ]]
grep -F '2 passed' "$out/candidate/test.log"
"$bazel_bin" --host_jvm_args=-Xmx3g shutdown
