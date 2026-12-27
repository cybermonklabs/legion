#!/usr/bin/env bash
# collect-inputs.sh [path...] | --check: copies public proof inputs from INPUTS_SOURCE into inputs/.
# With no paths, collects every path in inputs/SOURCES. Each row records path, source SHA-256 and
# copy SHA-256. A committed source of record must match before any copy. --check copies nothing.
# The deployment runner and its adjacent table are external inputs, never collected here.
# FROZEN_REMOTE_TEST_DIR selects them when rendering, not when collecting or synchronizing inputs.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
src=${INPUTS_SOURCE:-/legion/scratch/tmp/i7290}
repo=${REPO_GIT:-/legion/repos/github.com/cybermonklabs/legion/.git}
list=$here/inputs/SOURCES
public_input() {
  case ${1##*/} in
    legion-remote-test.sh | pkgcache-env.json)
      echo "collect-inputs.sh: $1 is an external runtime input, not a public proof input" >&2
      return 1
      ;;
  esac
}
external=$(find "$here/inputs" \( -name legion-remote-test.sh -o -name pkgcache-env.json \) -print -quit)
[ -z "$external" ] || { public_input "$external"; exit 1; }
declare -A line=()
if [ -f "$list" ]; then
  while read -r p rest; do
    public_input "$p" || exit 1
    line[$p]="$p $rest"
  done < "$list"
fi
declare -A record=(
  [step2-m9/page/analyze_v29.py]=449192873ec8936e086664722436d5254ad60a79:packages/envoy/loadtest/frozen/inputs/step2-m9/page/analyze_v29.py
  [step1-m9/gate-record.py]=886985ed09a43f1e7eb6687097589b39a703c658:packages/envoy/loadtest/frozen/step1/gate-record.py
  [step1-m9/shard-of.py]=886985ed09a43f1e7eb6687097589b39a703c658:packages/envoy/loadtest/frozen/step1/shard-of.py
)
of_record() {
  local want got
  [ -n "${record[$2]:-}" ] || return 0
  if ! /usr/bin/git --git-dir="$repo" cat-file -e "${record[$2]}" 2> /dev/null; then
    echo "collect-inputs.sh: $2's source of record ${record[$2]} is not in $repo" >&2
    return 1
  fi
  want=$(/usr/bin/git --git-dir="$repo" cat-file blob "${record[$2]}" | sha256sum | cut -c1-64)
  got=$(sha256sum < "$1" | cut -c1-64)
  [ "$got" = "$want" ] || { echo "collect-inputs.sh: $1 (sha256 $got) is not $2's source of record ${record[$2]} (sha256 $want)" >&2; return 1; }
}
bucket_input() {
  [ -f "$1" ] || return 0
  if env -u COPY_BUCKET bash -c '. "$1"' _ "$1" > /dev/null 2>&1; then
    echo 'collect-inputs.sh: gcs.sh must refuse a missing COPY_BUCKET. Synchronize its active source before collection.' >&2
    return 1
  fi
  COPY_BUCKET=example-frozen-bucket bash -c '. "$1"; [ "$COPY_BUCKET" = example-frozen-bucket ]' _ "$1" > /dev/null 2>&1 ||
    { echo 'collect-inputs.sh: gcs.sh must retain the required COPY_BUCKET input' >&2; return 1; }
}
step1_inputs() {
  python3 -B - "$1" <<'PY'
import base64
import hashlib
from pathlib import Path
import re
import sys

root = Path(sys.argv[1]) / "step1-m9"
paths = ("csame-job.sh", "ckept-job.sh", "kept-nv/combined-job.sh")
if not any((root / path).is_file() for path in paths):
    sys.exit(0)
try:
    same, kept, combined = ((root / path).read_text() for path in paths)
    for script in (same, kept):
        if 'base_binary="${TEST_TMPDIR:?}/base-dispatch"' not in script or "/work/base-dispatch" in script:
            raise ValueError("the base binary is outside the declared service scratch")
    if 'src="${TEST_TMPDIR:?}/kept-nv-source"' not in combined or '/work/kept-nv-source' in combined:
        raise ValueError("embedded sources are outside the declared service scratch")
    if 'sha256sum "${TEST_TMPDIR:?}/base-dispatch"' not in combined or "/work/base-dispatch" in combined:
        raise ValueError("the binary receipt reads outside the declared service scratch")
    encoded, = re.findall(r"^printf '%s' '([^']*)' \| base64 -d > \"\$src/ckept-job\.sh\" \|\| exit 3$", combined, re.M)
    payload = base64.b64decode(encoded, validate=True)
    if payload != kept.encode():
        raise ValueError("the embedded c-kept command differs from its active source")
    digest = hashlib.sha256(payload).hexdigest()
    if f"'{digest}' \"$src/ckept-job.sh\" | sha256sum -c - || exit 3" not in combined:
        raise ValueError("the embedded c-kept command differs from its checksum")
except (OSError, ValueError) as error:
    sys.exit(f"collect-inputs.sh: {root}: {error}. Synchronize its active source before collection.")
PY
}
if [ "${1:-}" = --check ]; then
  bad=0
  for p in "${!record[@]}"; do of_record "$here/inputs/$p" "$p" || bad=1; done
  step1_inputs "$here/inputs" || bad=1
  bucket_input "$here/inputs/freeze/shaped/jobs/gcs.sh" || bad=1
  exit "$bad"
fi
paths=("$@")
[ "${#paths[@]}" -gt 0 ] || paths=("${!line[@]}")
[ "${#paths[@]}" -gt 0 ] || { echo "collect-inputs.sh: no path given and no $list" >&2; exit 1; }
for p in "${paths[@]}"; do
  case $p in /* | *..*) echo "collect-inputs.sh: $p is not a path inside $src" >&2; exit 1 ;; esac
  public_input "$p" || exit 1
  [ -f "$src/$p" ] || { echo "collect-inputs.sh: no file $src/$p" >&2; exit 1; }
  of_record "$src/$p" "$p" || exit 1
  case $p in
    step2-m9/page/cpagefz.sh | step2-m9/write-lag/clag/clag-body.sh)
      grep -q '^frozen_browser_runtime ' "$src/$p" && grep -q 'frozen_browser_run env ' "$src/$p" ||
        { echo "collect-inputs.sh: $src/$p lacks the declared browser runtime. Synchronize its active source before collection." >&2; exit 1; }
      ;;
    step2-m9/page/shard32.sh)
      grep -q '^frozen_browser_bazel ' "$src/$p" ||
        { echo "collect-inputs.sh: $src/$p lacks the pinned Bazel setup. Synchronize its active source before collection." >&2; exit 1; }
      ;;
    step2-m9/write-lag/clag/make-clag.sh)
      grep -qF '"$frozen/runtime/browser-provider.sh"' "$src/$p" &&
        grep -qF '. "$frozen/runtime/frozen-remote-test.sh"' "$src/$p" &&
        grep -q '^frozen_remote_test_select$' "$src/$p" &&
        grep -q '^frozen_remote_test "\$out.remote-test.receipt" --ref ' "$src/$p" &&
        ! grep -qE -- '--browser|--postgres-|../../../legion-remote-test.sh' "$src/$p" ||
        { echo "collect-inputs.sh: $src/$p lacks the external runner or manifest-free browser payload. Synchronize its active source before collection." >&2; exit 1; }
      ;;
    step1-m9/csame-job.sh | step1-m9/ckept-job.sh | step1-m9/kept-nv/combined-job.sh)
      step1_inputs "$src" || exit 1
      ;;
    freeze/shaped/jobs/gcs.sh)
      bucket_input "$src/$p" || exit 1
      ;;
  esac
done
for p in "${paths[@]}"; do
  mkdir -p "$here/inputs/$(dirname "$p")"
  cp -p "$src/$p" "$here/inputs/$p.tmp"
  if grep -n '/legion/scratch/tmp/i7290' "$here/inputs/$p.tmp" >&2; then
    rm -f "$here/inputs/$p.tmp"
    echo "collect-inputs.sh: the copy of $p still names the scratch tree (lines above)" >&2
    exit 1
  fi
  mv "$here/inputs/$p.tmp" "$here/inputs/$p"
  line[$p]="$p $(sha256sum < "$src/$p" | cut -c1-64) $(sha256sum < "$here/inputs/$p" | cut -c1-64)"
  echo "collected $p"
done
printf '%s\n' "${line[@]}" | sort > "$list.tmp"
mv "$list.tmp" "$list"
