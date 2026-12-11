#!/usr/bin/env bash
# Writes every probe tree with Go's Render and with the headless and live browser writers, at the
# commit a scratch copy holds.
#   run-writers.sh <copy> <label> [<out>]
# <copy> is a scratch copy of the repository at one commit (README.md, "A scratch copy"), <label>
# a name for that commit (such as head, prev or main), and <out> the directory the run's files go
# to, outside this directory: a fresh `mktemp -d` when it is not given, which the script prints.
# Writes <out>/trees.json with gen-trees.ts when <out> has none and prints its sha256, to hold to
# the README's, then <out>/go-<label>.json and <out>/js-<label>-<from>.json, 8,000 trees a file.
# Each `go test` and `bun test` it starts runs under a timeout of 175 s, so that none runs past
# three minutes on a shared machine.
set -u
if [ "$#" -lt 2 ] || [ "$#" -gt 3 ]; then
  echo "usage: run-writers.sh <copy> <label> [<out>]" >&2
  exit 2
fi
probe=$(cd "$(dirname "$0")/.." && pwd) || exit 1
copy=$(cd "$1" && pwd) || exit 1
label=$2
out=${3:-}
if [ -z "$out" ]; then
  out=$(mktemp -d) || exit 1
fi
out=$(cd "$out" && pwd) || exit 1
case "$out/" in
  "$probe"/*)
    echo "<out> must be outside $probe" >&2
    exit 2
    ;;
esac
echo "writing to $out"
# shellcheck source=copy-in.sh
. "$probe/runner/copy-in.sh"

if [ ! -e "$out/trees.json" ]; then
  (cd "$probe" && bun gen-trees.ts "$out/trees.json") || exit 1
fi
sha256sum "$out/trees.json"

copy_in "$probe/runner/touching_marks_probe_test.go.txt" \
  "$copy/packages/envoy/internal/dispatch/pmdoc/zz_touching_marks_probe_test.go" || exit 1
copy_in "$probe/runner/writers.probe.ts" \
  "$copy/packages/proof-editor/tests/touching-marks-probe/runner/writers.test.ts" || exit 1

(cd "$copy/packages/envoy" &&
  PROBE_TREES="$out/trees.json" PROBE_OUT="$out/go-$label.json" GOWORK=off \
    timeout 175 go test -count=1 -run '^TestTouchingMarksProbeRender$' ./internal/dispatch/pmdoc/) ||
  exit 1

total=$(PROBE_TREES="$out/trees.json" bun -e \
  'console.log(JSON.parse(require("node:fs").readFileSync(process.env.PROBE_TREES, "utf8")).length)') ||
  exit 1
for ((from = 0; from < total; from += 8000)); do
  (cd "$copy/packages/proof-editor" &&
    PROBE_TREES="$out/trees.json" PROBE_OUT="$out/js-$label-$from.json" \
      PROBE_FROM="$from" PROBE_TO="$((from + 8000))" \
      timeout 175 bun test tests/touching-marks-probe/runner/writers.test.ts) || exit 1
done
