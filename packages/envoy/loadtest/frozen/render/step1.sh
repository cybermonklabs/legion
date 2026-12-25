#!/usr/bin/env bash
# render/step1.sh <name>: one of step 1's 15 Jobs (c-same, its gate, c-kept, c-db-calls, its base
# column, and the ten controls) at HEAD against BASE, as step1-m9/render.sh renders them, written
# to $OUT; legion-remote-test.sh --dry-run renders it and has the manager dry-run it, and nothing is
# created. Each control runs at its commit on HEAD, named in STEP1_CONTROLS ("<n> <name> <commit>"
# lines, the last line of a name winning); the check's own scripts are STEP1_DIR's. The gate and
# csame-4b run the api target that gate-record.py names over the ref's tree: the shard that deals the
# gate test moves as tests are added.
set -euo pipefail
name=${1:?usage: step1.sh <name>}
: "${OUT:?OUT names the Job file}" "${HEAD:?}" "${BASE:?}"
frozen=$(cd "$(dirname "$0")/.." && pwd)
T=${STEP1_DIR:-$frozen/inputs/step1-m9}
R=$frozen/inputs/legion-remote-test.sh
COST='^TestIssueReadCostDoesNotGrowWithTheIssue$'
STORED='^TestEveryStoredReadAnswersQOfItsReader$'
ctl() {
  local id
  id=$(awk -v w="$1" '$2 == w { print $3 }' "${STEP1_CONTROLS:?STEP1_CONTROLS names the control commits}" | tail -1)
  [[ $id =~ ^[0-9a-f]{40}$ ]] || { echo "step1.sh: no commit for control $1 in $STEP1_CONTROLS" >&2; exit 1; }
  echo "$id"
}
csame() { printf 'set -- %q; %s' "$1" "$(cat "$T/csame-job.sh")"; }
gate_target() { # gate_target <commit>: the api target gate-record.py names at <commit>
  local tree target
  tree=$(mktemp -d)
  /usr/bin/git --git-dir="${REPO_GIT:-/legion/repos/github.com/cybermonklabs/legion/.git}" archive "$1" .github/scripts/ci-targets packages/envoy/internal/dispatch/api | tar -x -C "$tree"
  target=$(python3 -B "$T/gate-record.py" "$tree" 2> "$tree.err" | sed -n 's|^GATE-RECORD target \(//packages/envoy/internal/dispatch/api:[A-Za-z0-9_]*\)$|\1|p') || true
  [ -n "$target" ] || { echo "step1.sh: gate-record.py names no target at $1: $(tail -1 "$tree.err")" >&2; rm -rf "$tree" "$tree.err"; exit 1; }
  rm -rf "$tree" "$tree.err"
  echo "$target"
}
case $name in
  csame) ref=$HEAD; args=(--second-ref "$BASE" --mem 8Gi --deadline 5400 --sh "$(csame "$(cat "$T/csame.re")")") ;;
  gate) ref=$HEAD; args=(--class build-nosandbox --mem 16Gi --work-disk 40Gi --deadline 10800 --bazel "$(gate_target "$ref")") ;;
  kept-nv) ref=$HEAD; args=(--second-ref "$BASE" --mem 8Gi --deadline 7200 --one-shot --artifacts /work/out/kept-nv --sh "$(cat "$T/kept-nv/combined-job.sh")") ;;
  cdb) ref=$HEAD; args=(--go packages/envoy ./internal/dispatch/api/ --run "$COST" --count 1 -v) ;;
  cdb-base) ref=$BASE; args=(--go packages/envoy ./internal/dispatch/api/ --run "$COST" --count 1 -v) ;;
  csame-1) ref=$(ctl csame-1); args=(--second-ref "$BASE" --mem 8Gi --deadline 5400 --sh "$(csame '^(TestEveryReadAnswersAsTheBaseServerButItsCount|TestTheLandingIssuePartsAnswerAsTheReadWithNoForm)$')") ;;
  csame-2) ref=$(ctl csame-2); args=(--second-ref "$BASE" --mem 8Gi --deadline 5400 --sh "$(csame '^(TestReadForm|TestTheNewFormMissSendsNoIssueCountStatement)$')") ;;
  csame-3) ref=$(ctl csame-3); args=(--mem 8Gi --deadline 5400 --sh "$(cat "$T/ctl3-cmd.sh")") ;;
  csame-4b) ref=$(ctl csame-4b); args=(--class build-nosandbox --mem 16Gi --work-disk 40Gi --deadline 10800 --bazel "$(gate_target "$ref")") ;;
  ckept-1) ref=$(ctl ckept-1); args=(--go packages/envoy ./internal/dispatch/refs/ --run '^TestTheWorkerKeepsQOfRefs$/^insert$' --count 1 -v) ;;
  ckept-2 | ckept-3 | ckept-4) ref=$(ctl "$name"); args=(--go packages/envoy ./internal/dispatch/api/ --run "$STORED" --count 1 -v) ;;
  ckept-5) ref=$(ctl ckept-5); args=(--go packages/envoy ./internal/dispatch/refs/ --run '^TestTheFillHoldsAtMostNPassesAcrossProcesses$' --count 1 -v) ;;
  cdbcalls-2) ref=$(ctl cdbcalls-2); args=(--go packages/envoy ./internal/dispatch/api/ --run "$COST" --count 1 -v) ;;
  *) echo "step1.sh: no Job $name" >&2; exit 1 ;;
esac
# go test exits 0 for a name that no test has, so a Job that names one would prove nothing of it.
missing=$(comm -23 <(printf '%s\n' "${args[@]}" | grep -oE '\bTest[A-Z][A-Za-z0-9_]*' | sort -u) \
  <(/usr/bin/git --git-dir="${REPO_GIT:-/legion/repos/github.com/cybermonklabs/legion/.git}" grep -hoE '^func Test[A-Za-z0-9_]+' "$ref" -- 'packages/envoy/*_test.go' | sed 's/^func //' | sort -u))
[ -z "$missing" ] || { echo "step1.sh: $name names tests that $ref does not hold: $(paste -sd' ' <<< "$missing")" >&2; exit 1; }
"$R" --ref "$ref" --title "INFRA-7290 frozen step1 $name at $ref; head $HEAD, base $BASE" --dry-run --out "${OUT%.json}.rt.log" "${args[@]}"
cp "${OUT%.json}.rt.job.json" "$OUT"
