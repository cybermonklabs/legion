#!/usr/bin/env bash
# tests/controls-test.sh [tools dir]: analyze/controls.sh's tests over run directories built from kept
# logs (under $CONTROLS_LOGS, default /legion/scratch/tmp/i7290; tests/restore-kept-logs.sh fills a
# $CONTROLS_LOGS from tests/kept-logs.tsv), against <tools dir>/analyze/controls.sh (default: this
# script's parent):
#   originals   each control's own last kept failing output (the logs its EXPECT line cites), as the
#               Job of each of its parts: every control MATCH, exit 0;
#   assertion   step 1's ckept-2 failing at another assertion of its test, and c-lag's notice-off at
#               another error of its test: DIFFERENT-FAILURE, exit 1;
#   other-test  ckept-2 also failing at another test: DIFFERENT-FAILURE;
#   build       ckept-3's log with a compile error, and a c-page control whose server never built:
#               BUILD-ERROR;
#   no-failure  ckept-4 passing, and control 7's query without the tag: NO-FAILURE;
#   random-key  c-lag's relay-reader-check-off under another of the test's random project keys: MATCH,
#               and with its two keys differing: DIFFERENT-FAILURE;
#   not-ended   a part whose Job has not ended is named and judged at no verdict.
# Prints PASS or each FAIL; exits non-zero on any.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tools=$(cd "${1:-$(dirname "$here")}" && pwd)
T=$(mktemp -d)
fails=()
f() { fails+=("$*"); }
I=${CONTROLS_LOGS:-/legion/scratch/tmp/i7290}
S1=$I/step1-m9/ctl
P9=$I/step2-m9/page/out
PH=$I/step2-h9/page/out
declare -A logs=(
  [step1-csame-1]=$S1/rt-step1-m9-11.pod.log [step1-csame-2]=$S1/rt-step1-m9-12.pod.log [step1-csame-3]=$S1/rt-step1-m9-23.pod.log
  [step1-csame-4b]=$S1/rt-step1-m9-14.pod.log [step1-ckept-1]=$S1/rt-step1-m9-16.pod.log [step1-ckept-2]=$S1/rt-step1-m9-17.pod.log
  [step1-ckept-3]=$I/step1-r2/ctl/ckept-3.pod.log [step1-ckept-4]=$S1/rt-step1-m9-19.pod.log [step1-ckept-5]=$S1/rt-step1-m9-20.pod.log
  [step1-cdbcalls-2]=$S1/rt-step1-m9-21.pod.log [clag]=$I/step2-m9/write-lag/infra-7290-m9-clag-zxvgb.log
  [cpage-c1]=$P9/infra-7290-m9-cpage-m9c1-rr54x.log [cpage-i1]=$P9/infra-7290-m9-cpage-m9i1-ddlvt.log
  [cpage-c5]=$PH/infra-7290-fz-cpage-h14c5-b4g4p.log [cpage-i5]=$PH/infra-7290-fz-cpage-h14i5-vpbpz.log
  [cpage-k3c]=$PH/infra-7290-fz-cpage-h13k3c-t9zsw.log [cpage-k3i]=$PH/infra-7290-fz-cpage-h13k3i-5kwww.log
  [cpage-k8c]=$PH/infra-7290-fz-cpage-h13k8c-n59kn.log [cpage-k8i]=$PH/infra-7290-fz-cpage-h13k8i-bzsnw.log
  [cpage-k9c]=$PH/infra-7290-fz-cpage-h13k9c-rzwnc.log [cpage-k9i]=$PH/infra-7290-fz-cpage-h13k9i-75ttk.log
  [cpage-v25w10c]=$PH/infra-7290-fz-cpage-h13v25w10c-2n5h6.log [cpage-v25w10i]=$PH/infra-7290-fz-cpage-h13v25w10i-fvgv2.log
  [cpage-p]=$PH/infra-7290-fz-cpage-h14p-8sfg4.log [cpage-ctl7]=$PH/rt-H14-ctl7.log
)
mkrun() { # mkrun <dir> [part...]: a run dir whose every part (or only the named ones) ended with its kept log
  local d=$1 part
  shift
  mkdir -p "$d/ends" "$d/keep"
  awk '
    function control(line) { sub(/^.*"control": "/, "", line); sub(/".*$/, "", line); return line }
    FNR == NR { if (/^# OBSERVED /) observed[control($0)] = 1; next }
    /^# OBSERVED / { sub(/^# OBSERVED /, "# EXPECT "); print; next }
    /^# EXPECT / && (control($0) in observed) { next }
    { print }
  ' "$tools/params-frozen.conf" "$tools/params-frozen.conf" > "$d/run.conf"
  : > "$d/submitted.jsonl"
  for part in "${!logs[@]}"; do
    jq -nc --arg id "$part" --arg job "job-$part" '{id: $id, job: $job}' >> "$d/submitted.jsonl"
    [ $# = 0 ] || printf '%s\n' "$@" | grep -qx "$part" || continue
    mkdir -p "$d/keep/job-$part/gcs"
    # Control 10's originals ran at the harness's 15 s idle close, before a Job's log said what it decides.
    case $part in
      cpage-v25w10?) { echo 'CPF-JUDGES first-save'; cat "${logs[$part]}"; } > "$d/keep/job-$part/pod.log" ;;
      step1-ckept-1) sed -E '/^=== (RUN|PAUSE|CONT|NAME) +TestTheWorkerKeepsQ *$/d; /^[[:space:]]*--- FAIL: TestTheWorkerKeepsQ \(/d; s#TestTheWorkerKeepsQ/refs\b#TestTheWorkerKeepsQOfRefs#; s#TestTheWorkerKeepsQ\b#TestTheWorkerKeepsQOfRefs#' "${logs[$part]}" > "$d/keep/job-$part/pod.log" ;;
      *) cp "${logs[$part]}" "$d/keep/job-$part/pod.log" ;;
    esac
    echo '{}' > "$d/ends/job-$part.json"
  done
  cp "$S1/rt-step1-m9-14.artifacts.tar.gz" "$d/keep/job-step1-csame-4b/gcs/artifacts.tar.gz" 2> /dev/null
}
judge() { bash "$tools/analyze/controls.sh" "$1" > "$1.out" 2>&1; }

# ---- originals
mkrun "$T/orig"
judge "$T/orig"
rc=$?
[ "$rc" = 0 ] || f "originals: exit $rc: $(grep -v '^MATCH' "$T/orig.out" | head -3 | paste -sd'|')"
[ "$(grep -c '^MATCH ' "$T/orig.out")" = 32 ] || f "originals: $(grep -c '^MATCH ' "$T/orig.out") MATCH lines, want 32 (one per control and part)"
grep -q '^step1-csame-4a: no part runs it$' "$T/orig.out" || f "originals: 4a is not named as run by no part"

mkrun "$T/reader" step1-ckept-3
python3 -B - "$T/reader/run.conf" <<'PY'
import json
from pathlib import Path
import sys

path = Path(sys.argv[1])
lines = []
for line in path.read_text().splitlines():
    if line.startswith("# EXPECT "):
        record = json.loads(line.removeprefix("# EXPECT "))
        if record["control"] == "step1-ckept-3":
            record["required_reader"] = "bob"
            record["required_reader_line"] = "backlink_read_parts_test.go: GET /api/v1/issues/BRK-1 as bob answers 5, want its Q, 2 (Q(NULL) = 2): off by +3"
            line = "# EXPECT " + json.dumps(record)
    lines.append(line)
path.write_text("\n".join(lines) + "\n")
PY
judge "$T/reader"
rc=$?
[ "$rc" = 0 ] && grep -q '^MATCH step1-ckept-3 ' "$T/reader.out" ||
  f "required-reader: retained ckept-3 with bob witness exits $rc: $(grep 'step1-ckept-3' "$T/reader.out")"
python3 -B - "$T/reader/keep/job-step1-ckept-3/pod.log" <<'PY'
from pathlib import Path
import sys

path = Path(sys.argv[1])
message = "GET /api/v1/issues/BRK-1 as bob answers 5, want its Q, 2 (Q(NULL) = 2): off by +3"
lines = path.read_text().splitlines(keepends=True)
removed = [line for line in lines if message in line]
assert len(removed) == 1, f"expected one retained bob diagnostic, found {len(removed)}"
path.write_text("".join(line for line in lines if message not in line))
PY
grep -qF 'GET /api/v1/issues/BRK-1 as a answers 5, want its Q, 3 (Q(NULL) = 2): off by +2' "$T/reader/keep/job-step1-ckept-3/pod.log" ||
  f "required-reader: removing bob also removed the primary alice diagnostic"
judge "$T/reader"
rc=$?
[ "$rc" = 1 ] && grep -q '^DIFFERENT-FAILURE step1-ckept-3 ' "$T/reader.out" ||
  f "required-reader: missing bob witness exits $rc: $(grep 'step1-ckept-3' "$T/reader.out")"

# ---- a different assertion, another test, a build error, no failure
mkrun "$T/bad"
sed -i 's/as a answers 2, want its Q, 3 (Q(NULL) = 2): off by -1/as a answers 2, want its Q, 2 (Q(NULL) = 2): off by 0/' "$T/bad/keep/job-step1-ckept-2/pod.log"
sed -i 's/^\(CLAG-G control-notice-off: [^|]*|     \)Error: expect(locator).toHaveAccessibleName(expected) failed/\1Error: expect(locator).toBeVisible() failed/' "$T/bad/keep/job-clag/pod.log"
judge "$T/bad"
rc=$?
[ "$rc" = 1 ] || f "assertion: exit $rc, want 1"
grep -q '^DIFFERENT-FAILURE step1-ckept-2 step1-ckept-2 job-step1-ckept-2: no backlink_read_parts_test.go:<n>: ' "$T/bad.out" || f "assertion: ckept-2 at another assertion is $(grep 'step1-ckept-2' "$T/bad.out")"
grep -q '^DIFFERENT-FAILURE clag-notice-off clag job-clag: no line holding Error: expect(locator).toHaveAccessibleName' "$T/bad.out" || f "assertion: notice-off at another error is $(grep 'clag-notice-off' "$T/bad.out")"
[ "$(grep -c '^MATCH ' "$T/bad.out")" = 30 ] || f "assertion: $(grep -c '^MATCH ' "$T/bad.out") MATCH lines, want 30"

mkrun "$T/other"
printf -- '--- FAIL: TestSomethingElse (0.01s)\n' >> "$T/other/keep/job-step1-ckept-2/pod.log"
sed -i 's/^\(\s*backlink_read_parts_test.go:[0-9]\+: GET \)/    x_test.go:1: undefined: foo\n\1/' "$T/other/keep/job-step1-ckept-3/pod.log"
sed -i '/^--- FAIL\|^\s*--- FAIL\|^FAIL\b/d' "$T/other/keep/job-step1-ckept-4/pod.log"
sed -i '/^CPF-BUILT .*dispatch-ctl-ctl3 from/d' "$T/other/keep/job-cpage-k3c/pod.log"
sed -i '/^CTL7-QUERY ctl7   tags/s/"merge-group-excluded", //' "$T/other/keep/job-cpage-ctl7/pod.log"
judge "$T/other"
grep -q '^DIFFERENT-FAILURE step1-ckept-2 .*another test failed: TestSomethingElse' "$T/other.out" || f "other-test: ckept-2 is $(grep 'step1-ckept-2' "$T/other.out")"
grep -q '^BUILD-ERROR step1-ckept-3 ' "$T/other.out" || f "build: ckept-3 is $(grep 'step1-ckept-3' "$T/other.out")"
grep -q '^BUILD-ERROR cpage-ctl3 cpage-k3c ' "$T/other.out" || f "build: control 3 in k3c is $(grep 'cpage-ctl3 cpage-k3c' "$T/other.out")"
grep -q '^NO-FAILURE step1-ckept-4 ' "$T/other.out" || f "no-failure: ckept-4 is $(grep 'step1-ckept-4' "$T/other.out")"
grep -q '^NO-FAILURE cpage-ctl7 ' "$T/other.out" || f "no-failure: control 7 is $(grep 'cpage-ctl7' "$T/other.out")"

# ---- an error line holding the test's random project key
key='^\(CLAG-G control-relay-reader-check-off: [^|]*|     Error: alice.s page, outside \)OUT625\(, must receive no backlink_count frame of \)OUT625-1'
mkrun "$T/key" clag
sed -i "s/$key/\1OUT223\2OUT223-1/" "$T/key/keep/job-clag/pod.log"
judge "$T/key"
grep -q "^MATCH clag-relay-reader-check-off clag job-clag: a reader who may not read the issue gets no frame of it: Error: alice's page, outside OUT223, must receive no backlink_count frame of OUT223-1\$" "$T/key.out" || f "random-key: another key is $(grep 'clag-relay-reader-check-off' "$T/key.out")"
mkrun "$T/twokeys" clag
sed -i "s/$key/\1OUT223\2OUT224-1/" "$T/twokeys/keep/job-clag/pod.log"
judge "$T/twokeys"
grep -q '^DIFFERENT-FAILURE clag-relay-reader-check-off clag job-clag: no line holding ' "$T/twokeys.out" || f "random-key: two keys is $(grep 'clag-relay-reader-check-off' "$T/twokeys.out")"

# ---- a part whose Job has not ended
mkrun "$T/partial" clag step1-csame-1
judge "$T/partial"
rc=$?
[ "$rc" = 0 ] && [ "$(grep -c '^MATCH ' "$T/partial.out")" = 6 ] && grep -q '^step1-ckept-5 step1-ckept-5: no ended Job, no verdict$' "$T/partial.out" ||
  f "not-ended: exit $rc, $(grep -c '^MATCH ' "$T/partial.out") MATCH lines, want 0 and 6 with the rest named as not ended"

python3 -B "$tools/tests/kept-controls-test.py" "$tools" || f "kept-controls: integrated reader fixtures failed"

if [ "${#fails[@]}" = 0 ]; then
  echo "PASS controls-test: originals (32 MATCH), required-reader, assertion, other-test, build, no-failure, random-key, not-ended"
  rm -rf "$T"
  exit 0
fi
printf 'FAIL %s\n' "${fails[@]}"
echo "work dir $T"
exit 1
