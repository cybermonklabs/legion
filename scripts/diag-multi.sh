#!/usr/bin/env bash
# Diagnosis only, never merged (INFRA-6469): run LABELS uncached in one Bazel command, so one
# cluster Job proves several targets of a head. Writes /work/out/multi.
set -uo pipefail
LABELS="//packages/envoy/internal/textcheck:textcheck_test //packages/envoy/internal/dispatch/events:events_test //packages/envoy/internal/dispatch/store/cmd/coldmigration:coldmigration_test //packages/envoy/internal/testpg/testdb:testdb_test //packages/envoy/internal/dispatch/processes:processes_test"
out=/work/out/multi; mkdir -p "$out"
b=$(command -v bazel || command -v bazelisk || true)
if [ -z "$b" ]; then
	curl -fsSL --max-time 120 -o /work/bazelisk https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64 || exit 70
	echo "37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1  /work/bazelisk" | sha256sum -c - || exit 70
	chmod +x /work/bazelisk; b=/work/bazelisk
fi
cd /work/src || exit 70
echo "== labels: $LABELS"
"$b" test --config=ci --nocache_test_results --test_output=errors $LABELS > "$out/bazel.log" 2>&1
echo "== BAZEL_EXIT=$?"
grep -E '^//[^ ]+ +(\(cached\) )?(PASSED|FAILED|TIMEOUT|NO STATUS|FLAKY)' "$out/bazel.log"
exit 0
