#!/usr/bin/env bash
# Diagnosis only, never merged (INFRA-6469, #10699): the pinned Bazel queries keptfaults.go v17
# reads, at the head (/work/src) and at the merge base (/work/second), then keptfaults v17 over
# internal/api with the given faults file and body. Inputs in $RT_INPUTS: keptfaults.go, kf.tsv,
# body.md. Everything it writes is under /work/out/kf.
set -uo pipefail
out=/work/out/kf
mkdir -p "$out"
(cd "$RT_INPUTS" && sha256sum ./*) | tee "$out/inputs.sha256"
b=$(command -v bazel || command -v bazelisk || true)
if [ -z "$b" ]; then
	curl -fsSL --max-time 120 -o /work/bazelisk https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64 || exit 70
	echo "37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1  /work/bazelisk" | sha256sum -c - || exit 70
	chmod +x /work/bazelisk
	b=/work/bazelisk
fi
echo "== bazel: $b"
q='kind("(go|sh|service|timed_service)_test rule", //packages/daemon/...) union kind("^rig_binaries rule$", //packages/...)'
for side in head base; do
	dir=/work/src
	[ "$side" = base ] && dir=/work/second
	(cd "$dir" && "$b" query --output=build "$q") > "$out/kf-query-$side.build" 2> "$out/kf-query-$side.err"
	echo "== $side query QUERY_EXIT=$? rules=$(grep -c '^  name = ' "$out/kf-query-$side.build")"
done
cd /work/src/packages/daemon || exit 70
go build -o /work/keptfaults "$RT_INPUTS/keptfaults.go" || { echo "== keptfaults.go does not build"; exit 70; }
/work/keptfaults -base /work/second/packages/daemon -head /work/src/packages/daemon \
	-bazel-base-targets "$out/kf-query-base.build" -bazel-head-targets "$out/kf-query-head.build" \
	-faults "$RT_INPUTS/kf.tsv" -body "$RT_INPUTS/body.md" internal/api > "$out/keptfaults.out" 2> "$out/keptfaults.err"
echo "== keptfaults KF_EXIT=$?"
tail -40 "$out/keptfaults.err" | cut -c1-400
(cd "$out" && sha256sum ./* > SHA256SUMS)
exit 0
