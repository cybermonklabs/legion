#!/usr/bin/env bash
# Diagnosis only, never merged (INFRA-6469): run LABELS under CI's sandbox options
# (.github/actions/setup-bazel/sandbox.bazelrc: linux-sandbox, host sockets blocked), uncached.
set -uo pipefail
LABELS="//packages/daemon/cmd/legion:legion_test"
out=/work/out/lsb; mkdir -p "$out"
b=$(command -v bazel || command -v bazelisk || true)
if [ -z "$b" ]; then
	curl -fsSL --max-time 120 -o /work/bazelisk https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64 || exit 70
	echo "37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1  /work/bazelisk" | sha256sum -c - || exit 70
	chmod +x /work/bazelisk; b=/work/bazelisk
fi
cd /work/src || exit 70
opts=$(grep -vE '^\s*(#|$)' .github/actions/setup-bazel/sandbox.bazelrc | sed -E 's/^build //')
echo "== sandbox options: $opts"
"$b" test --config=ci --nocache_test_results --test_output=errors $opts $LABELS > "$out/bazel.log" 2>&1
echo "== BAZEL_EXIT=$?"
grep -E '^//[^ ]+ +(\(cached\) )?(PASSED|FAILED|TIMEOUT|NO STATUS|FLAKY)' "$out/bazel.log"
grep -m5 -E 'linux-sandbox|read-only file system' "$out/bazel.log" | cut -c1-300
exit 0
