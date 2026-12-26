#!/usr/bin/env bash
# new-run.sh <run dir> <params file> [--smoke]: a run directory for submitter.sh and poller.sh:
# run.conf is the params file (LABEL, CAP, UNTIMED_CAP, HEAD, BASE and every parameter a render line
# reads), manifest.jsonl the frozen set's parts with the machine type and CPU platform the params
# name for c-shaped. With --smoke, the smoke before the frozen set: make-smoke.sh's parts, each named
# and labelled not-a-reading, under the label <LABEL>-smoke, so neither run's processes take the
# other's Jobs. It refuses a directory that already holds a run.
# A full run's run.conf also names LOADGEN, c-shaped's split judge (analyze/cshaped.sh): the program
# that LOADGEN names here, else one built at CSHAPED_HARNESS into <run dir>/bin; a judge that does not
# build stops it. A smoke runs no analyzer, so it gets none.
set -euo pipefail
dir=${1:?usage: new-run.sh <run dir> <params file> [--smoke]} params=${2:?usage: new-run.sh <run dir> <params file> [--smoke]}
case ${3:-} in
  '') smoke=0 ;;
  --smoke) smoke=1 ;;
  *) echo "new-run.sh: the third word is --smoke, not $3" >&2; exit 1 ;;
esac
here=$(cd "$(dirname "$0")" && pwd)
# The params name their files under ${FROZEN:?}/inputs.
export FROZEN=$here
# shellcheck source=runtime/copy-bucket.sh
. "$here/runtime/copy-bucket.sh"
frozen_copy_bucket_require
export COPY_BUCKET
readonly COPY_BUCKET
if [ -f "$dir/copy-bucket.sha256" ]; then
  [ "$(cat "$dir/copy-bucket.sha256")" = "$(frozen_copy_bucket_identity)" ] ||
    { echo 'new-run.sh: COPY_BUCKET differs from the run input' >&2; exit 1; }
fi
[ ! -e "$dir/run.conf" ] || { echo "new-run.sh: $dir holds a run already" >&2; exit 1; }
mkdir -p "$dir"
frozen_copy_bucket_identity > "$dir/copy-bucket.sha256"
cp "$params" "$dir/run.conf"
[ "$smoke" = 0 ] || (. "$dir/run.conf" && echo "LABEL=$LABEL-smoke" >> "$dir/run.conf")
(
  set -a
  # shellcheck disable=SC1090
  . "$dir/run.conf"
  for v in LABEL CAP HEAD BASE SEED_TREE CPAGE_HEAD CPAGE_CONTROLS STEP1_CONTROLS CLAG_CONTROLS LIMITS_MEASURE LIMITS_COPY LIMITS_SCRIPTS LIMITS_INPUTS V1SAME6916_COPY V1SAME6916_MEASURE V1SAME6916_INPUTS CSHAPED_HARNESS CSHAPED_SEED CSHAPED_MACHINE_TYPE CSHAPED_CPU_PLATFORM CSHAPED_DEADLINE; do
    [ -n "${!v:-}" ] || { echo "new-run.sh: $params names no $v" >&2; exit 1; }
  done
  [[ $LABEL =~ ^[a-z0-9]([a-z0-9-]{0,14}[a-z0-9])?$ ]] || { echo "new-run.sh: LABEL $LABEL is no short label value" >&2; exit 1; }
  [[ $SEED_TREE =~ ^[0-9a-f]{40}$ ]] || { echo "new-run.sh: SEED_TREE $SEED_TREE is no full commit id" >&2; exit 1; }
  if [ "$smoke" = 1 ]; then
    bash "$here/make-manifest.sh" | bash "$here/make-smoke.sh" > "$dir/manifest.jsonl"
  else
    bash "$here/make-manifest.sh" > "$dir/manifest.jsonl"
  fi
)
if [ "$smoke" = 0 ]; then
  judge=${LOADGEN:-}
  if [ -z "$judge" ]; then
    harness=$(. "$dir/run.conf" && echo "$CSHAPED_HARNESS")
    judge=$(cd "$dir" && pwd)/bin/loadgen
    src=$(mktemp -d "${TMPDIR:-/tmp}/judge.XXXXXX")
    trap 'rm -rf "$src"' EXIT
    if ! /usr/bin/git --git-dir="${REPO_GIT:-/legion/repos/github.com/cybermonklabs/legion/.git}" archive "$harness" packages/envoy | tar -x -C "$src" ||
      ! (cd "$src/packages/envoy" && GOWORK=off CGO_ENABLED=0 go build -o "$judge" ./loadtest); then
      echo "new-run.sh: c-shaped's split judge does not build at CSHAPED_HARNESS $harness" >&2
      exit 1
    fi
  fi
  [ -x "$judge" ] || { echo "new-run.sh: LOADGEN $judge is no program" >&2; exit 1; }
  printf 'LOADGEN=%q\n' "$judge" >> "$dir/run.conf"
fi
echo "run $dir: $(wc -l < "$dir/manifest.jsonl") parts, $(jq -s 'map(select(.timed)) | length' "$dir/manifest.jsonl") timed$([ "$smoke" = 0 ] || echo ", a smoke: not a reading")"
