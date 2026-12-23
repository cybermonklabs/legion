#!/usr/bin/env bash
# test-report.sh [CASE...]: script tests of climits_report.py, the one report of the four Jobs of a
# frozen head. A constructed one-Job output (its base, head, fill and control windows' reports and its
# verdicts) is split into four Jobs' outputs as parts.sh splits the phases, each with the copy it
# restored, and the report of the four must agree with the report of the one. JOB_DIR (default the
# parent) points it at a copy of the scripts, which controls.sh breaks.
set -uo pipefail
export PYTHONDONTWRITEBYTECODE=1
JOB=${JOB_DIR:-$(cd "$(dirname "$0")/.." && pwd)}
WORK=$(mktemp -d "${TMPDIR:-/tmp}/report-tests.XXXXXX")
trap 'rm -rf "$WORK"' EXIT
SHA=$(printf copy | sha256sum | cut -d' ' -f1)
BASE=5b70d2ad1add6411676826d9d85736465b43209c

want() { [[ $1 == *"$2"* ]] || { echo "missing: $2"; return 1; }; }
report() { python3 "$JOB/climits_report.py" "$@"; }

# window_report FILE P99 [DROP]: a window's report: two routes, one family, one cohort issue, and
# their latency verdicts; DROP leaves out the p99 verdict of route GET /b.
window_report() {
  jq -n --argjson p99 "$2" --arg drop "${3:-}" '
    def row($k; $n; $c): {kind: $k, name: $n, count: $c, p50_ms: 3, p95_ms: 9, p99_ms: $p99, count_5xx: 0};
    {rows: [row("route"; "GET /a"; 100), row("route"; "GET /b"; 50), row("family"; "Documents"; 150), row("cohort-all"; "PRJA-1"; 20)],
     verdicts: ([{check: "p95", subject: "route GET /a"}, {check: "p99", subject: "route GET /a"},
                 {check: "p95", subject: "route GET /b"}, {check: "p99", subject: "route GET /b"},
                 {check: "cohort-p99", subject: "PRJA-1"}, {check: "missing", subject: "route GET /a"}]
                | map(select($drop == "" or . != {check: "p99", subject: "route GET /b"}))
                | map(. + {pass: ($p99 < 1000), detail: "x"})),
     missed: 0, unreadable_log_lines: 0}' > "$1"
}

# one_job DIR: today's one Job's kept outputs.
one_job() {
  local d=$1
  rm -rf "$d" "$WORK/four"
  mkdir -p "$d/08-base-load/step" "$d/13-head-load/step" "$d/13-head-load/fill" "$d/14-control-load/step"
  window_report "$d/08-base-load/step/issue-reads-report.json" 14
  window_report "$d/13-head-load/fill/issue-reads-report.json" 30
  window_report "$d/13-head-load/step/issue-reads-report.json" 12
  window_report "$d/14-control-load/step/issue-reads-report.json" 1200
  cat > "$d/verdicts-14.txt" << 'EOF'
IR-VERDICT builds PASS base=a head=b
IR-VERDICT readback PASS every count and skeleton held
IR-VERDICT c-v1-same PASS 7 identical bodies
IR-VERDICT c-boot-read PASS 5 cases
IR-VERDICT c-limits PASS the fill window's report holds every limit; the 30-minute window's report holds every limit
IR-VERDICT c-boot-read-windows PASS the fill window: p99 15 ms; limit 50 ms
IR-VERDICT c-limits-negative-control PASS PASS a report rejects
EOF
}

# split DIR OUT: DIR's outputs as the four Jobs' (parts.sh), each with a copy it restored.
split() {
  local d=$1 out=$2 part
  for part in L-V L-B L-H L-C; do
    mkdir -p "$out/$part/02-template"
    jq -n --arg sha "$SHA" --arg base "$BASE" --arg part "$part" \
      '{object: "gs://theorem-build-io/results/INFRA-7290/copies/b2/copy.tar.zst", generation: "17", sha256: $sha,
        lineage: {seeded_base: $base, migrated_by: []}, part: $part}' > "$out/$part/02-template/copy-restored.json"
  done
  cp -r "$d/08-base-load" "$out/L-B/05-base-load"
  cp -r "$d/13-head-load" "$out/L-H/05-head-load"
  cp -r "$d/14-control-load" "$out/L-C/05-control-load"
  grep -E 'builds|readback|c-v1-same|c-boot-read ' "$d/verdicts-14.txt" > "$out/L-V/verdicts-06.txt"
  grep -E 'builds|readback' "$d/verdicts-14.txt" > "$out/L-B/verdicts-05.txt"
  grep -E 'builds|c-limits |c-boot-read-windows' "$d/verdicts-14.txt" > "$out/L-H/verdicts-05.txt"
  { grep -E 'builds' "$d/verdicts-14.txt"
    echo 'IR-VERDICT c-limits-negative-control PASS PASS a report rejects;SKIP c latency coverage matches head'; } > "$out/L-C/verdicts-05.txt"
}

parts() { report --part "L-V=$1/L-V" --part "L-B=$1/L-B" --part "L-H=$1/L-H" --part "L-C=$1/L-C"; }

case_agree() {
  local one four
  one_job "$WORK/one" && split "$WORK/one" "$WORK/four" || return 1
  one=$(report --one "$WORK/one") || { echo "$one"; return 1; }
  four=$(parts "$WORK/four") || { echo "$four"; return 1; }
  [ "$(grep -E '^(ROW|KEY-MATCH) ' <<< "$one")" = "$(grep -E '^(ROW|KEY-MATCH) ' <<< "$four")" ] ||
    { diff <(grep -E '^(ROW|KEY-MATCH) ' <<< "$one") <(grep -E '^(ROW|KEY-MATCH) ' <<< "$four"); return 1; }
  [ "$(grep '^CHECK ' <<< "$one" | cut -d' ' -f1-3)" = "$(grep '^CHECK ' <<< "$four" | cut -d' ' -f1-3)" ] ||
    { diff <(grep '^CHECK ' <<< "$one" | cut -d' ' -f1-3) <(grep '^CHECK ' <<< "$four" | cut -d' ' -f1-3); return 1; }
  want "$four" "ROW route GET /a: base count=100 p50=3 p95=9 p99=14 5xx=0 | head count=100 p50=3 p95=9 p99=12 5xx=0 | head fill count=100 p50=3 p95=9 p99=30 5xx=0" &&
    want "$four" "KEY-MATCH PASS c latency coverage matches head: 5 keys including multiplicities" &&
    want "$four" "CHECK c-limits-negative-control PASS (L-C)" && want "$four" "CHECK c-v1-same PASS (L-V)" ||
    { echo "$four"; return 1; }
}

case_key_mismatch() {
  local out
  one_job "$WORK/one" && split "$WORK/one" "$WORK/four" || return 1
  window_report "$WORK/four/L-C/05-control-load/step/issue-reads-report.json" 1200 drop
  out=$(parts "$WORK/four")
  [ $? = 1 ] && want "$out" "KEY-MATCH FAIL c latency coverage matches head: missing 1 x p99 route GET /b" ||
    { echo "$out"; echo "the control's keys differ from the head's and the key match held"; return 1; }
}

case_copies() {
  local out part
  one_job "$WORK/one" && split "$WORK/one" "$WORK/four" || return 1
  out=$(parts "$WORK/four") || { echo "$out"; return 1; }
  for part in L-V L-B L-H L-C; do
    want "$out" "JOB $part $WORK/four/$part: gs://theorem-build-io/results/INFRA-7290/copies/b2/copy.tar.zst#17 sha256=$SHA seeded at $BASE, migrated since by no base" || return 1
  done
  out=$(report --one "$WORK/one") && want "$out" "JOB one Job $WORK/one: no copy (the Job seeded its own template)" || { echo "$out"; return 1; }
}

case_unread() {
  local out
  one_job "$WORK/one" && split "$WORK/one" "$WORK/four" || return 1
  rm -rf "$WORK/four/L-B/05-base-load"
  out=$(parts "$WORK/four")
  [ $? = 1 ] && want "$out" "ROWS-UNREAD the base's window (base-load/step) or the head's" || { echo "$out"; return 1; }
  out=$(report --part "L-V=$WORK/four/L-V" --part "L-H=$WORK/four/L-H" 2>&1)
  [ $? = 1 ] && want "$out" "no Job given for L-B, L-C" || { echo "$out"; return 1; }
}

CASES=(agree key_mismatch copies unread)
[ "$#" = 0 ] || CASES=("$@")
failed=0
for c in "${CASES[@]}"; do
  if ("case_$c") > "$WORK/$c.log" 2>&1; then
    echo "PASS $c"
  else
    echo "FAIL $c"
    tail -n 25 "$WORK/$c.log" | sed 's/^/  | /'
    failed=1
  fi
done
exit "$failed"
