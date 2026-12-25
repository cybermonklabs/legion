#!/usr/bin/env bash
# tests/cshaped-test.sh [tools dir]: analyze/cshaped.sh of <tools dir> (default: this script's parent)
# over the new page's first reads with no stored count (the UNFILLED-FIRST lines), on files alone,
# with LOADGEN stubbed. Each case is a run of the record whose parts a, b and c each have one ended
# Job with a LIVE-SUMMARY line and its evidence, c's Job the one that ran the record's sets beside the
# live sets (record_stored=1), whose log holds the set's nine VERDICT lines but for what the case
# changes:
#   pass      every line passes: the analyzer exits 0 on each part, and the split report and the notes
#             say the set passed;
#   over      one issue's p90 is 201 ms: exit 1 on part c, the FAIL line in the notes and the report;
#   absent    the harness ran no such set: exit 1 on part c, each missing line named;
#   source    one issue's read names a count source: exit 1;
#   one-gone  one issue's trace line is missing: exit 1;
#   no-stored no Job of the record ran the sets beside the live sets: the report says FAIL, exit 1;
#   others    part a's Job, a re-run Job of part c (no SPLIT line) and the calibration's part c print
#             no UNFILLED-FIRST line and exit 0;
#   no-judge  every part of a role judged and no LOADGEN: exit 1, saying that no judge is named.
# Prints PASS or each FAIL; exits non-zero on any.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tools=$(cd "${1:-$(dirname "$here")}" && pwd)
export FROZEN=$tools
T=$(mktemp -d)
fails=()
f() { fails+=("$*"); }
cat > "$T/loadgen" << 'EOF'
#!/usr/bin/env bash
echo 'LIVE-SUMMARY role=record m=30 sets=30 pass=30 FAIL=0'
EOF
chmod +x "$T/loadgen"
issues='PRJA-1 PRJB-1 PRJC-1'
verdicts() { # verdicts: the set's lines as cshaped-v26.sh writes them, every one passing
  local k
  for k in $issues; do
    echo "X-VERDICT unfilled-stored-$k p90=15 bound=200 pass"
    echo "X-VERDICT unfilled-first-stored-$k p90=31 bound=200 pass"
    echo "X-VERDICT source unfilled-first-stored-$k want=none reads=1 other=0 pass"
  done
  for k in $issues; do echo "X-VERDICT trace unfilled-first-stored-$k issue-count-statement calls=0 want=0 pass"; done
}
job() { # job <run> <role> <part> <job> <split line or ''> [log lines]: an ended Job with its evidence
  local dir=$1/keep/$4
  mkdir -p "$dir/evidence" "$dir/pack"
  { echo "X-RUN role=$2 seed=7290"; [ -z "$5" ] || echo "$5"; [ -z "${6:-}" ] || printf '%s\n' "$6"; echo "X-LIVE-SUMMARY role=$2 m=30 sets=12 rerun_kinds=[] dry_run=false"; } > "$dir/pod.log"
  jq -nc --arg r "$2" '{role: $r, issues: ["PRJA-1", "PRJB-1", "PRJC-1"], m: 30}' > "$dir/pack/plan.json"
  : > "$dir/pack/live-starts.jsonl"
  : > "$dir/pack/live-reads.jsonl"
  tar -czf "$dir/evidence/evidence.tar.gz" -C "$dir/pack" plan.json live-starts.jsonl live-reads.jsonl
  jq -nc --arg p "$3" --arg r "$2" --arg j "$4" '{id: "cshaped-\($r)-\($p)", check: "c-shaped", role: $r, split_part: $p, job: $j, conditions: "Complete", render: "true"}' |
    tee "$1/ends/$4.json" >> "$1/submitted.jsonl"
}
analyze() { # analyze <run> <job>: the analyzer over the Job, its output kept; prints its exit status
  RUN=$1 JOB=$2 KEEP=$1/keep/$2 END=$1/ends/$2.json REQUESTS=$1/requests LOADGEN=${LOADGEN_OF_TEST-$T/loadgen} bash "$tools/analyze/cshaped.sh" > "$1/$2.out" 2>&1
  echo $?
}
split() { echo "X-SPLIT part=$1 kinds=k record_stored=$2 split={} sha256=0"; }
record() { # record <name> <part c's stored flag> <part c's verdict lines>: the run, its three parts analyzed in order; C is part c's status
  R=$T/$1
  mkdir -p "$R/ends" "$R/requests" "$R/keep"
  for p in a b c; do jq -nc --arg p "$p" '{id: "cshaped-record-\($p)", check: "c-shaped", role: "record"}'; done > "$R/manifest.jsonl"
  job "$R" record a job-a "$(split a 0)"
  job "$R" record b job-b "$(split b 0)"
  job "$R" record c job-c "$(split c "$2")" "$3"
  A=$(analyze "$R" job-a) B=$(analyze "$R" job-b) C=$(analyze "$R" job-c)
  [ "$A$B" = 00 ] || f "$1: parts a and b exit $A and $B, want 0"
  REPORT=$R/keep/cshaped-record-split.txt
}
failing() { # failing <name> <text>: part c failed, and its notes and the split report name the text
  [ "$C" = 1 ] || f "$1: part c exits $C, want 1"
  grep -F -- 'UNFILLED-FIRST FAIL' "$R/keep/cshaped-notes.txt" 2> /dev/null | grep -qF -- "$2" || f "$1: the notes do not name '$2': $(tail -2 "$R/keep/cshaped-notes.txt" | cut -c1-300 | paste -sd'|')"
  grep -F -- 'UNFILLED-FIRST FAIL' "$REPORT" 2> /dev/null | grep -qF -- "$2" || f "$1: the split report does not name '$2'"
}

record pass 1 "$(verdicts)"
[ "$C" = 0 ] || f "pass: part c exits $C, want 0: $(tail -1 "$R/job-c.out")"
grep -qF -- 'UNFILLED-FIRST pass' "$R/keep/cshaped-notes.txt" || f "pass: the notes do not say the set passed"
[ "$(grep -c '^UNFILLED-FIRST pass' "$REPORT")" = 1 ] && [ "$(grep -c 'VERDICT .*unfilled-first-stored-.* pass$' "$REPORT")" = 9 ] || f "pass: the split report holds not the set's nine lines and its pass"
grep -q '^LIVE-SUMMARY ' "$REPORT" || f "pass: the split report lost the split judge's lines"
[ "$(cat "$R/job-a.out" "$R/job-b.out" | grep -c UNFILLED-FIRST)" = 0 ] || f "others: a part that runs no such set prints an UNFILLED-FIRST line"

record over 1 "$(verdicts | sed 's/first-stored-PRJB-1 p90=31 bound=200 pass/first-stored-PRJB-1 p90=201 bound=200 FAIL/')"
failing over 'unfilled-first-stored-PRJB-1 p90=201 bound=200 FAIL'

record absent 1 "$(verdicts | grep -v unfilled-first)"
failing absent 'no line VERDICT unfilled-first-stored-PRJA-1'
[ "$(grep -c '^no line VERDICT' "$REPORT")" = 9 ] || f "absent: $(grep -c '^no line VERDICT' "$REPORT") missing lines named, want 9"

record source 1 "$(verdicts | sed 's/source unfilled-first-stored-PRJC-1 want=none reads=1 other=0 pass/source unfilled-first-stored-PRJC-1 want=none reads=1 other=1 FAIL/')"
failing source 'source unfilled-first-stored-PRJC-1 want=none reads=1 other=1 FAIL'

record one-gone 1 "$(verdicts | grep -v 'trace unfilled-first-stored-PRJB-1 ')"
failing one-gone 'no line VERDICT trace unfilled-first-stored-PRJB-1'

record no-stored 0 ''
failing no-stored 'no Job'

record others 1 "$(verdicts)"
job "$R" record c job-c-rerun ''
status=$(analyze "$R" job-c-rerun)
[ "$status" = 0 ] && ! grep -q "job-c-rerun.*UNFILLED-FIRST" "$R/job-c-rerun.out" || f "others: a re-run Job of part c exits $status: $(tail -1 "$R/job-c-rerun.out")"
jq -nc '{id: "cshaped-calibration-c", check: "c-shaped", role: "calibration"}' >> "$R/manifest.jsonl"
job "$R" calibration c job-cal "$(split c 0)"
status=$(analyze "$R" job-cal)
[ "$status" = 0 ] && ! grep -q UNFILLED-FIRST "$R/job-cal.out" "$R/keep/cshaped-calibration-split.txt" || f "others: the calibration's part c exits $status: $(tail -1 "$R/job-cal.out")"
status=$(LOADGEN_OF_TEST='' analyze "$R" job-cal)
[ "$status" = 1 ] && grep -q 'no split judgement: LOADGEN names no judge' "$R/job-cal.out" || f "no-judge: the calibration's part c exits $status: $(tail -1 "$R/job-cal.out")"

if [ "${#fails[@]}" = 0 ]; then
  echo "PASS cshaped-test: pass, over, absent, source, one-gone, no-stored, others, no-judge"
  rm -rf "$T"
  exit 0
fi
printf 'FAIL %s\n' "${fails[@]}"
echo "work dir $T"
exit 1
