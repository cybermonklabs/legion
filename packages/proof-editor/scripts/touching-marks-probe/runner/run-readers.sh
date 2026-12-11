#!/usr/bin/env bash
# Reads every Markdown of <out>/allmd.json with the browser engine's parseMarkdown and with
# pmdoc.Parse, at the commit a scratch copy holds.
#   run-readers.sh <copy> <out>
# <copy> is a scratch copy of the repository at the commit whose readers to use (README.md,
# "A scratch copy"), and <out> the directory collect.ts wrote allmd.json to. Writes
# <out>/engine-read.json and <out>/go-read.json, each one document's JSON per Markdown. Each
# command runs under a timeout of 175 s, so that none runs past three minutes on a shared machine.
set -u
if [ "$#" -ne 2 ]; then
  echo "usage: run-readers.sh <copy> <out>" >&2
  exit 2
fi
probe=$(cd "$(dirname "$0")/.." && pwd) || exit 1
copy=$(cd "$1" && pwd) || exit 1
out=$(cd "$2" && pwd) || exit 1
if [ ! -f "$out/allmd.json" ]; then
  echo "$out/allmd.json is missing: run collect.ts first" >&2
  exit 2
fi
# shellcheck source=copy-in.sh
. "$probe/runner/copy-in.sh"

copy_in "$probe/runner/touching_marks_probe_test.go.txt" \
  "$copy/packages/envoy/internal/dispatch/pmdoc/zz_touching_marks_probe_test.go" || exit 1
copy_in "$probe/runner/reader.probe.ts" \
  "$copy/packages/proof-editor/tests/touching-marks-probe/runner/reader.test.ts" || exit 1

(cd "$copy/packages/envoy" &&
  PROBE_IN="$out/allmd.json" PROBE_OUT="$out/go-read.json" GOWORK=off \
    timeout 175 go test -count=1 -run '^TestTouchingMarksProbeParse$' ./internal/dispatch/pmdoc/) ||
  exit 1
(cd "$copy/packages/proof-editor" &&
  PROBE_IN="$out/allmd.json" PROBE_OUT="$out/engine-read.json" \
    timeout 175 bun test tests/touching-marks-probe/runner/reader.test.ts) || exit 1
