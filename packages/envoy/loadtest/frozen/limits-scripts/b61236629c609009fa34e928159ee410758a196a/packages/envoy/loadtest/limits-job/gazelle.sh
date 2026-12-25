#!/usr/bin/env bash
# Regenerate BUILD metadata from a pinned source archive, without changing serving code.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
phase_begin gazelle
trap 'code=$?; trap - EXIT; phase_end || code=1; exit "$code"' EXIT
stage_inputs
mkdir -p "$SRC" /work/tools/bin /work/bazelisk
python3 - "$IN/source.tar.gz" "$SRC" <<'PY'
import sys, tarfile
with tarfile.open(sys.argv[1]) as archive:
    archive.extractall(sys.argv[2], filter="data")
PY
cd "$SRC"
source .github/scripts/ci-tools.sh
ci_tools_fetch bazelisk /work/tools/bin/bazel
chmod +x /work/tools/bin/bazel
version=$(ci_tools_field bazel version)
digest=$(ci_tools_digest bazel)
[ "$version" = "$(tr -d '[:space:]' < .bazelversion)" ]
mkdir -p "/work/bazelisk/downloads/sha256/$digest/bin" /work/bazelisk/downloads/metadata/bazelbuild
ci_tools_fetch bazel "/work/bazelisk/downloads/sha256/$digest/bin/bazel"
chmod +x "/work/bazelisk/downloads/sha256/$digest/bin/bazel"
printf '%s' "$digest" > "/work/bazelisk/downloads/metadata/bazelbuild/bazel-$version-linux-x86_64"
export BAZELISK_HOME=/work/bazelisk BAZELISK_VERIFY_SHA256="$digest"
status=0
/work/tools/bin/bazel --batch --host_jvm_args=-Xmx1024m --output_user_root=/work/bazel run --config=ci --jobs=2 --local_resources=cpu=2 --spawn_strategy=standalone --repository_cache=/work/bazel-repository --disk_cache=/work/bazel-disk //:gazelle > "$PHASE_DIR/gazelle.log" 2>&1 || status=$?
cat "$PHASE_DIR/gazelle.log"
printf '%s\n' "$status" > "$PHASE_DIR/exit-status.txt"
if [ "$status" = 0 ]; then
  python3 - "$SRC" "$PHASE_DIR/build-files.tar.gz" <<'PY'
import pathlib, sys, tarfile
root = pathlib.Path(sys.argv[1])
with tarfile.open(sys.argv[2], "w:gz") as result:
    for path in sorted(root.rglob("BUILD.bazel")):
        if path.is_file():
            result.add(path, arcname=str(path.relative_to(root)), recursive=False)
PY
  verdict gazelle PASS "source archive verified; generated BUILD files retained"
else
  verdict gazelle FAIL "Bazel exit=$status"
fi
exit "$status"
