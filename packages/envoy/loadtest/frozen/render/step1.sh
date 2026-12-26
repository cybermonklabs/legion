#!/usr/bin/env bash
set -euo pipefail
name=${1:?usage: FROZEN_REMOTE_TEST_DIR=<external directory> step1.sh <name>. Writes OUT and adjacent <OUT without .json>.remote-test.receipt}
: "${OUT:?OUT names the Job file}" "${HEAD:?}" "${BASE:?}"
frozen=$(cd "$(dirname "$0")/.." && pwd)
T=${STEP1_DIR:-$frozen/inputs/step1-m9}
. "$frozen/runtime/frozen-remote-test.sh"
frozen_remote_test_select
COST='^TestIssueReadCostDoesNotGrowWithTheIssue$'
STORED='^TestEveryStoredReadAnswersQOfItsReader$'
ctl() {
  local id
  id=$(awk -v w="$1" '$2 == w { print $3 }' "${STEP1_CONTROLS:?STEP1_CONTROLS names the control commits}" | tail -1)
  [[ $id =~ ^[0-9a-f]{40}$ ]] || { echo "step1.sh: no commit for control $1 in $STEP1_CONTROLS" >&2; exit 1; }
  echo "$id"
}
csame() {
  printf 'set -- %q; %s' "$1" "$(cat "$T/csame-job.sh")"
}
service_job() {
  local body=$1 service=${2:-postgres}
  [[ $body != *$'\nFROZEN_STEP1_JOB\n'* ]] || { echo 'step1.sh: the job contains the payload delimiter.' >&2; return 1; }
  printf 'service=%q\nsetup=$(mktemp -d "${TMPDIR:?}/frozen-step1.XXXXXXXX")\n' "$service"
  printf 'cat > "$setup/job.sh" <<\x27FROZEN_STEP1_JOB\x27\n%s\nFROZEN_STEP1_JOB\n' "$body"
  cat "$frozen/step1/service-job.sh"
}
gate_job() {
  printf 'mkdir -p /work/out/gate\n'
  printf 'git rev-parse HEAD > /work/out/gate/commit.txt\n'
  printf "printf '%%s' %q | base64 -d > /work/out/gate/gate-record.py\n" "$(base64 -w0 "$frozen/step1/gate-record.py")"
  printf 'python3 -B /work/out/gate/gate-record.py "$PWD" --run /work/out/gate\n'
}
native_go() {
  args=(--bazel "//packages/envoy/internal/dispatch/$1:${1}_test" --test-arg "-test.run=$2" --test-arg "-test.count=1" --test-arg "-test.v")
}
scoped_job() {
  local mutation=$1 selector=$STORED judge
  [ "$mutation" != recorded-frame ] || selector="$STORED/^first-frame\$"
  judge=$(base64 -w0 "${SCOPED_CONTROLS_JUDGE:?SCOPED_CONTROLS_JUDGE names the strict control judge}") || return 1
  printf 'mutation=%q\nselector=%q\njudge=%q\n' "$mutation" "$selector" "$judge"
  cat <<'SH'
set -uo pipefail
art=/work/out/scoped-controls
mkdir -p "$art" || exit 3
printf '%s' "$judge" | base64 -d > "$art/judge-control.py" || exit 3
printf 'SCOPED-CONTROL mutation=%s tree=%s\n' "$mutation" "$(git rev-parse HEAD)"
run() {
  local name=$1 package=$2 selector=$3
  local -a codes
  go -C packages/envoy test -json -v -count=1 -parallel=1 -timeout=5m -run "$selector" "$package" 2>&1 | tee "$art/$name.jsonl"
  codes=("${PIPESTATUS[@]}")
  printf '%s\n' "${codes[0]}" > "$art/$name.status" || return 3
  [ "${codes[1]}" = 0 ] || return 3
}
run refs ./internal/dispatch/refs/ '^TestGoingRunsBacklinkCountDistinguishesPersonScope$' || exit 3
run api ./internal/dispatch/api/ "$selector" || exit 3
python3 -B "$art/judge-control.py" "$mutation" "$art" | tee "$art/verdict.txt"
codes=("${PIPESTATUS[@]}")
[ "${codes[1]}" = 0 ] || exit 3
exit "${codes[0]}"
SH
}
case $name in
  csame) ref=$HEAD; args=(--second-ref "$BASE" --deadline 5400 --sh "$(service_job "$(csame "$(cat "$T/csame.re")")")") ;;
  gate) ref=$HEAD; args=(--deadline 10800 --artifacts /work/out/gate --sh "$(service_job "$(gate_job)" gate)") ;;
  kept-nv)
    ref=$HEAD
    job=$(cat "$T/kept-nv/combined-job.sh")
    python3 -B "$frozen/render/kept-preflight.py" "${REPO_GIT:-/legion/repos/github.com/cybermonklabs/legion/.git}" "$ref" <<< "$job"
    job=$(python3 -B "$frozen/step1/kept-compat.py" <<< "$job")
    args=(--second-ref "$BASE" --deadline 7200 --one-shot --artifacts /work/out/kept-nv --sh "$(service_job "$job")")
    ;;
  cdb) ref=$HEAD; native_go api "$COST" ;;
  cdb-base) ref=$BASE; native_go api "$COST" ;;
  csame-1) ref=$(ctl csame-1); args=(--second-ref "$BASE" --deadline 5400 --sh "$(service_job "$(csame '^(TestEveryReadAnswersAsTheBaseServerButItsCount|TestTheLandingIssuePartsAnswerAsTheReadWithNoForm)$')")") ;;
  csame-2) ref=$(ctl csame-2); args=(--second-ref "$BASE" --deadline 5400 --sh "$(service_job "$(csame '^(TestReadForm|TestTheNewFormMissSendsNoIssueCountStatement)$')")") ;;
  csame-3) ref=$(ctl csame-3); args=(--deadline 5400 --sh "$(service_job "$(cat "$T/ctl3-cmd.sh")")") ;;
  csame-4b) ref=$(ctl csame-4b); args=(--deadline 10800 --artifacts /work/out/gate --sh "$(service_job "$(gate_job)" gate)") ;;
  ckept-1) ref=$(ctl ckept-1); native_go refs '^TestTheWorkerKeepsQOfRefs$/^insert$' ;;
  ckept-2 | ckept-3) ref=$(ctl "$name"); native_go api '^(TestEveryStoredReadAnswersQOfItsReader|TestTheStoredReadAddsTheReadersPart)$'; args+=(--test-arg -test.parallel=1) ;;
  ckept-5) ref=$(ctl ckept-5); native_go refs '^TestTheFillHoldsAtMostNPassesAcrossProcesses$' ;;
  ckept-4 | ckept-6a | ckept-6b)
    ref=$(ctl "$name")
    case $name in
      ckept-4) mutation=omit-credential ;;
      ckept-6a) mutation=omit-scoped ;;
      ckept-6b) mutation=recorded-frame ;;
    esac
    args=(--artifacts /work/out/scoped-controls --sh "$(service_job "$(scoped_job "$mutation")")")
    ;;
  cdbcalls-2) ref=$(ctl cdbcalls-2); native_go api "$COST" ;;
  *) echo "step1.sh: no Job $name" >&2; exit 1 ;;
esac
# go test exits 0 for a name that no test has, so a Job that names one would prove nothing of it.
missing=$(comm -23 <(printf '%s\n' "${args[@]}" | grep -oE '\bTest[A-Z][A-Za-z0-9_]*' | sort -u) \
  <(/usr/bin/git --git-dir="${REPO_GIT:-/legion/repos/github.com/cybermonklabs/legion/.git}" grep -hoE '^func Test[A-Za-z0-9_]+' "$ref" -- 'packages/envoy/*_test.go' | sed 's/^func //' | sort -u))
[ -z "$missing" ] || { echo "step1.sh: $name names tests that $ref does not hold: $(paste -sd' ' <<< "$missing")" >&2; exit 1; }
frozen_remote_test "${OUT%.json}.remote-test.receipt" --ref "$ref" --class build-nosandbox --mem 16Gi --work-disk 40Gi --title "INFRA-7290 frozen step1 $name at $ref; head $HEAD, base $BASE" --dry-run --out "${OUT%.json}.rt.log" "${args[@]}"
cp "${OUT%.json}.rt.job.json" "$OUT"
