#!/usr/bin/env bash
# Record the questions pmdoc's Go tests ask the browser editor, then regenerate their answers.
# Some tests ask a question only after another answer exists. Repeat until all five of gen.ts's
# output files stop changing. Without --run, the answer fixture holds exactly what the whole
# package asked. With --run, keep the existing inputs alongside the questions from the
# selected tests so no answer is lost.
#
# The generated sets' engine passes (generatedEngineReadings, engine_answers_test.go) ask nothing
# of the committed fixture: each is its test's subtest "engine", which reads its answers from the
# file PMDOC_GENERATED_ENGINE_ANSWERS names and skips while it is unset, and this script unsets it
# for the fixture's rounds, so the fixture records no question of a generated set. With
# --generated <file>, the script writes that file instead and leaves the committed fixture as it
# is: it runs the tests that call generatedEngineReadings (or those --run selects) with
# PMDOC_GENERATED_ENGINE_ANSWERS=<file> and PMDOC_REVIEW_SHAPES_FULL=1, the mode in which
# TestWriteStoresEveryReviewShapeMainStores has its engine pass, and answers their questions into
# <file>. Put <file> under $TMPDIR, since it is tens of megabytes and is never committed, then run
# the tests with PMDOC_GENERATED_ENGINE_ANSWERS=<file>.
# Exit 1 when the tests fail against the final fixtures.
# Needs go, bun, and the dependencies installed with `bun install` in the repository.
# Usage: bash gen/engine-answers.sh [--run <regexp>] [--generated <file>]
set -euo pipefail

run=()
generated=""
while [ $# -gt 0 ]; do
  case "$1" in
    --run)
      [ $# -ge 2 ] || { echo "engine-answers.sh: --run needs a regexp" >&2; exit 2; }
      run=(-run "$2")
      shift 2
      ;;
    --generated)
      [ $# -ge 2 ] || { echo "engine-answers.sh: --generated needs a file" >&2; exit 2; }
      generated=$2
      shift 2
      ;;
    *) echo "engine-answers.sh: unknown argument: $1" >&2; exit 2 ;;
  esac
done

gen=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
pmdoc=$(dirname "$gen")
envoy=$(cd "$pmdoc/../../.." && pwd)
# keep: the --run form, which keeps the target file's questions beside the selected tests'.
keep=false
[ "${#run[@]}" -gt 0 ] && keep=true
if [ -n "$generated" ]; then
  dir=$(dirname -- "$generated")
  [ -d "$dir" ] || { echo "engine-answers.sh: --generated names a file in $dir, which is no directory" >&2; exit 2; }
  # Absolute, because the tests read it from the package's directory and gen.ts from this one.
  generated=$(cd -- "$dir" && pwd)/$(basename -- "$generated")
  fixture=$generated
  outputs=("$generated")
  if [ "${#run[@]}" -eq 0 ]; then
    tests=$(cd "$pmdoc" && awk '
      /^func / { name = "" }
      /^func Test/ { name = $2; sub(/\(.*/, "", name) }
      /generatedEngineReadings\(/ { if (name != "") print name }
    ' ./*_test.go | sort -u | paste -sd'|' -)
    [ -n "$tests" ] || { echo "engine-answers.sh: no test calls generatedEngineReadings" >&2; exit 1; }
    run=(-run "^($tests)\$")
  fi
  answers_env=(env "PMDOC_GENERATED_ENGINE_ANSWERS=$generated" PMDOC_REVIEW_SHAPES_FULL=1)
  gen_args=(--answers "$generated")
else
  fixture=$pmdoc/testdata/engine-answers.json
  outputs=(
    "$pmdoc/testdata/fixtures.json"
    "$pmdoc/testdata/splices.json"
    "$pmdoc/testdata/typed-fence-lines.json"
    "$pmdoc/schema/editor-node-names.json"
    "$fixture"
  )
  answers_env=(env -u PMDOC_GENERATED_ENGINE_ANSWERS)
  gen_args=()
fi
scratch=$(mktemp -d)
# before holds the round's outputs as they stood before it, cleared at each round's start: one
# copy of tens of megabytes at a time, not one a round.
before=$scratch/before

for round in 1 2 3 4 5; do
  questions=$scratch/questions-$round.jsonl
  log=$scratch/go-test-$round.log
  : > "$questions"
  rm -rf -- "$before"
  mkdir -- "$before"
  for index in "${!outputs[@]}"; do
    if [ -f "${outputs[$index]}" ]; then
      cp -- "${outputs[$index]}" "$before/$index"
    fi
  done
  # Ordinary failures can still record questions needed in the next round. A failed build or
  # test process can leave the questions incomplete; never regenerate from that round.
  status=0
  (cd "$envoy" && "${answers_env[@]}" PMDOC_ENGINE_QUESTIONS="$questions" go test -count=1 "${run[@]}" ./internal/dispatch/pmdoc/) > "$log" 2>&1 || status=$?
  if [ ! -s "$questions" ] || {
    [ "$status" -ne 0 ] && grep -Eq '^panic: |\[(build|setup) failed\]|panic: test timed out' "$log"
  }; then
    echo "engine-answers.sh: cannot use round $round (go test exit $status); see $log" >&2
    exit 1
  fi
  if [ "$keep" = true ] && [ -f "$fixture" ]; then
    bun -e '
      import { appendFileSync } from "node:fs";
      const [fixture, questions] = process.argv.slice(1);
      const rows = await Bun.file(fixture).json();
      appendFileSync(questions, rows.map(({kind, input}) => JSON.stringify({kind, input}) + "\n").join(""));
    ' "$fixture" "$questions"
  fi
  bun "$gen/gen.ts" --questions "$questions" "${gen_args[@]}"
  changed=0
  for index in "${!outputs[@]}"; do
    if [ -f "$before/$index" ] || [ -f "${outputs[$index]}" ]; then
      cmp -s "$before/$index" "${outputs[$index]}" || changed=1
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
