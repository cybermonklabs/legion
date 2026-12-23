#!/usr/bin/env bash
# Record the questions pmdoc's Go tests ask the browser editor, then regenerate their answers.
# Some tests ask a question only after another answer exists. Repeat until all eight of gen.ts's
# output files stop changing. Without --run, the answer fixture holds exactly what the whole
# package asked. With --run, keep the existing inputs alongside the questions from the
# selected tests so no answer is lost.
# Exit 1 when the tests fail against the final fixtures.
# Needs go, bun, and the dependencies installed with `bun install` in the repository.
# Usage: bash gen/engine-answers.sh [--run <regexp>]
set -euo pipefail

run=()
while [ $# -gt 0 ]; do
  case "$1" in
    --run)
      [ $# -ge 2 ] || { echo "engine-answers.sh: --run needs a regexp" >&2; exit 2; }
      run=(-run "$2")
      shift 2
      ;;
    *) echo "engine-answers.sh: unknown argument: $1" >&2; exit 2 ;;
  esac
done

gen=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
pmdoc=$(dirname "$gen")
envoy=$(cd "$pmdoc/../../.." && pwd)
answers=testdata/engine-answers.json
fixture=$pmdoc/$answers
outputs=(
  testdata/fixtures.json
  testdata/splices.json
  testdata/task-form-near.json
  testdata/task-form-live.json
  testdata/task-form-paste.json
  testdata/typed-fence-lines.json
  schema/editor-node-names.json
  "$answers"
)
scratch=$(mktemp -d)

for round in 1 2 3 4 5; do
  questions=$scratch/questions-$round.jsonl
  log=$scratch/go-test-$round.log
  before=$scratch/before-$round
  : > "$questions"
  for output in "${outputs[@]}"; do
    if [ -f "$pmdoc/$output" ]; then
      mkdir -p -- "$before/${output%/*}"
      cp -- "$pmdoc/$output" "$before/$output"
    fi
  done
  # Ordinary failures can still record questions needed in the next round. A failed build or
  # test process can leave the questions incomplete; never regenerate from that round.
  status=0
  (cd "$envoy" && PMDOC_ENGINE_QUESTIONS="$questions" go test -count=1 -tags testhooks "${run[@]}" ./internal/dispatch/pmdoc/) > "$log" 2>&1 || status=$?
  if [ ! -s "$questions" ] || {
    [ "$status" -ne 0 ] && grep -Eq '^panic: |\[(build|setup) failed\]|panic: test timed out' "$log"
  }; then
    echo "engine-answers.sh: cannot use round $round (go test exit $status); see $log" >&2
    exit 1
  fi
  if [ "${#run[@]}" -gt 0 ] && [ -f "$fixture" ]; then
    bun -e '
      import { appendFileSync } from "node:fs";
      const [fixture, questions] = process.argv.slice(1);
      const rows = await Bun.file(fixture).json();
      appendFileSync(questions, rows.map(({kind, input}) => JSON.stringify({kind, input}) + "\n").join(""));
    ' "$fixture" "$questions"
  fi
  bun "$gen/gen.ts" --questions "$questions"
  changed=0
  for output in "${outputs[@]}"; do
    if [ -f "$before/$output" ] || [ -f "$pmdoc/$output" ]; then
      cmp -s "$before/$output" "$pmdoc/$output" || changed=1
    fi
  done
  if [ "$changed" -eq 0 ]; then
    # The generator left all fixtures unchanged, so this round tested the final fixtures.
    if [ "$status" -ne 0 ]; then
      echo "engine-answers.sh: the tests failed against the final fixtures (go test exit $status); see $log" >&2
      exit 1
    fi
    echo "gen.ts's outputs were unchanged after round $round"
    rm -r -- "$scratch"
    exit 0
  fi
done

echo "engine-answers.sh: gen.ts's outputs still changed after 5 rounds; see $log" >&2
exit 1
