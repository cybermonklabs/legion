#!/usr/bin/env bash
# Record the questions pmdoc's Go tests ask the browser editor, then regenerate their answers.
# Some tests ask a question only after another answer exists, so repeat until the answers stop
# changing. Without --run, the fixture holds exactly what the whole package asked. With --run,
# keep the existing inputs alongside the questions from the selected tests so no answer is lost.
# Exit 1 when the tests fail against the final answers.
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
fixture=$pmdoc/testdata/engine-answers.json
scratch=$(mktemp -d)

for round in 1 2 3 4 5; do
  questions=$scratch/questions-$round.jsonl
  log=$scratch/go-test-$round.log
  : > "$questions"
  if [ -f "$fixture" ]; then
    cp "$fixture" "$scratch/before.json"
  fi
  # Ordinary failures can still record questions needed in the next round. A failed build or
  # test process can leave the questions incomplete; never regenerate from that round.
  status=0
  (cd "$envoy" && PMDOC_ENGINE_QUESTIONS="$questions" go test -count=1 "${run[@]}" ./internal/dispatch/pmdoc/) > "$log" 2>&1 || status=$?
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
  if cmp -s "$scratch/before.json" "$fixture"; then
    # The answers did not change, so this round's tests ran against the final answers, and a
    # failure here is a test failure.
    if [ "$status" -ne 0 ]; then
      echo "engine-answers.sh: the tests failed against the final answers (go test exit $status); see $log" >&2
      exit 1
    fi
    echo "engine-answers.json unchanged after round $round"
    rm -r -- "$scratch"
    exit 0
  fi
done

echo "engine-answers.sh: engine-answers.json still changed after 5 rounds; see $log" >&2
exit 1
