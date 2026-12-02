#!/usr/bin/env bash
# Record the questions pmdoc's Go tests ask the browser editor, then regenerate their answers.
# Some tests ask a question only after another answer exists, so repeat until the answers stop
# changing. Without --run, the fixture holds exactly what the whole package asked. With --run,
# keep the committed inputs alongside the questions from the selected tests so no answer is lost.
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
  asks=$scratch/asks-$round.jsonl
  log=$scratch/go-test-$round.log
  : > "$asks"
  if [ -f "$fixture" ]; then
    cp "$fixture" "$scratch/before.json"
    if [ "${#run[@]}" -gt 0 ]; then
      bun -e '
        const [fixture, asks] = process.argv.slice(1);
        const rows = await Bun.file(fixture).json();
        await Bun.write(asks, rows.map(({kind, input}) => JSON.stringify({kind, input}) + "\n").join(""));
      ' "$fixture" "$asks"
    fi
  fi
  # A test may need one answer before it can ask another. Missing answers skip those tests;
  # a failure still leaves the questions that were recorded for this round in the asks file.
  (cd "$envoy" && PMDOC_ENGINE_ASKS="$asks" go test -count=1 "${run[@]}" ./internal/dispatch/pmdoc/) > "$log" 2>&1 || true
  bun "$gen/gen.ts" --asks "$asks"
  if cmp -s "$scratch/before.json" "$fixture"; then
    echo "engine-answers.json unchanged after round $round"
    rm -r -- "$scratch"
    exit 0
  fi
done

echo "engine-answers.sh: engine-answers.json still changed after 5 rounds; see $log" >&2
exit 1
