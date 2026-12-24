#!/usr/bin/env bash
# attribution-scripts-test.sh: submit-attribution.sh's and follow-attribution.sh's argument handling
# and their parses, with a stand-in kubectl first on PATH, so nothing reaches a cluster; and the pair
# study's reader rules in rowbench.py, over a stand-in Postgres log and stand-in judgements:
#   submit  no manifest, a manifest that is no Job, a dry run that names another manager, a Job that
#           lost CPU request = limit (deleted, exit 1), and a kept Job printed as place-attribution.sh
#           reads it; job_of and cpu_guaranteed on kubectl's outputs;
#   follow  no Job, a name that is no Job's, FOLLOW_OUT unset or no directory; ended on the manager's
#           conditions; evidence_lines on the run script's EVIDENCE-SMALL and EVIDENCE lines, bare,
#           after kubectl's timestamps and after another prefix, beside lines it must not take;
#   capture reader B's base statement binding its viewer elsewhere than $2, its head statement
#           without the stored count or binding its viewer elsewhere than $7, each refused; a prev
#           that sends reader B no statement for a viewer leaves reader B no prev unit;
#   verdicts without a prev no SLOWER line, with one a SLOWER line for each reader.
# Prints PASS or each FAIL; exits non-zero on any.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
T=$(mktemp -d)
fails=()
f() { fails+=("$*"); }
mkdir -p "$T/bin"
cat > "$T/bin/kubectl" <<'KUBECTL'
#!/usr/bin/env bash
echo "kubectl $*" >> "$STUB_DIR/calls.log"
case "$*" in
  *--dry-run=server*) printf '%s' "$STUB_MANAGED" ;;
  *"create -f"*) echo job.batch/infra-7290-rowbench-pair-not-a-reading-x7k2q ;;
  *"get job "*) printf '%b' "$STUB_CPU" ;;
  *"delete job "*) echo "job.batch \"${*##*delete job }\" deleted" ;;
  *) exit 1 ;;
esac
KUBECTL
chmod +x "$T/bin/kubectl"
export PATH="$T/bin:$PATH" STUB_DIR=$T TMPDIR=$T
echo '{"apiVersion": "batch/v1", "kind": "Job"}' > "$T/job.json"
echo '{"kind": "Pod"}' > "$T/pod.json"

# ---- submit: arguments and the flow over the stand-in
submit() { STUB_MANAGED=$1 STUB_CPU=$2 bash "$here/submit-attribution.sh" "${@:3}" > "$T/out" 2> "$T/err"; }
submit kueue.x-k8s.io/multikueue 'run 16 16\n'
[ "$?" = 1 ] && grep -q '^usage: submit-attribution.sh <job.json>' "$T/err" || f "submit with no manifest: $(cat "$T/err")"
submit kueue.x-k8s.io/multikueue 'run 16 16\n' "$T/missing.json"
[ "$?" = 1 ] && grep -q "no such manifest '$T/missing.json'" "$T/err" || f "submit of a missing manifest: $(cat "$T/err")"
submit kueue.x-k8s.io/multikueue 'run 16 16\n' "$T/pod.json"
[ "$?" = 1 ] && grep -q 'is no Job manifest' "$T/err" || f "submit of a Pod manifest: $(cat "$T/err")"
: > "$T/calls.log"
submit batch/job-controller 'run 16 16\n' "$T/job.json"
[ "$?" = 1 ] && grep -q "names 'batch/job-controller' as the Job's manager" "$T/err" && ! grep -q 'create -f' "$T/calls.log" ||
  f "submit with a dry run naming another manager: $(cat "$T/err"), calls $(paste -sd'|' "$T/calls.log")"
: > "$T/calls.log"
submit kueue.x-k8s.io/multikueue 'run 16 8\n' "$T/job.json"
[ "$?" = 1 ] && grep -q 'did not keep CPU request = limit (run 16 8;); deleted' "$T/err" &&
  grep -q 'delete job infra-7290-rowbench-pair-not-a-reading-x7k2q' "$T/calls.log" || f "submit of a Job that lost its CPU guarantee: $(cat "$T/err")"
submit kueue.x-k8s.io/multikueue 'run 16 16\n' "$T/job.json"
rc=$?
[ "$rc" = 0 ] && [ "$(cat "$T/out")" = 'infra-7290-rowbench-pair-not-a-reading-x7k2q cpu: run 16 16;' ] &&
  [ "$(awk '{print $1}' "$T/out")" = infra-7290-rowbench-pair-not-a-reading-x7k2q ] || f "submit of a kept Job: exit $rc, printed '$(cat "$T/out")'"
grep -q -- '--dry-run=server -f' "$T/calls.log" || f "submit: no server dry run before the create"

# ---- submit: its parses
# shellcheck source=submit-attribution.sh
. "$here/submit-attribution.sh"
[ "$(job_of job.batch/infra-7290-rowbench-pair-not-a-reading-x7k2q)" = infra-7290-rowbench-pair-not-a-reading-x7k2q ] || f "job_of: a created Job's name"
for out in '' 'job.batch/' 'pod/infra-7290-x' 'job.batch/Bad_Name' $'job.batch/a\njob.batch/b'; do
  got=$(job_of "$out") && f "job_of '$out': took '$got', want nothing"
done
for c in 'run 16 16|0' 'run 16000m 16|0' 'run 1.5 1500m|0' $'init 2 2\nrun 16 16|0' 'run 16 8|1' 'run 16|1' 'run 16 sixteen|1' '|1' $'init 2 4\nrun 16 16|1'; do
  cpu_guaranteed <<< "${c%|*}"
  [ "$?" = "${c##*|}" ] || f "cpu_guaranteed '${c%|*}': exit $?, want ${c##*|}"
done

# ---- follow: arguments
# follow <env arguments...> -- <follow-attribution.sh arguments...>
follow() {
  local envs=()
  while [ "$1" != -- ]; do envs+=("$1"); shift; done
  shift
  env "${envs[@]}" bash "$here/follow-attribution.sh" "$@" > "$T/out" 2> "$T/err"
}
mkdir -p "$T/follow"
follow FOLLOW_OUT="$T/follow" --
[ "$?" = 1 ] && grep -q "^usage: follow-attribution.sh <job>: '' is no Job name" "$T/err" || f "follow with no Job: $(cat "$T/err")"
follow FOLLOW_OUT="$T/follow" -- Bad_Job
[ "$?" = 1 ] && grep -q "'Bad_Job' is no Job name" "$T/err" || f "follow of a name that is no Job's: $(cat "$T/err")"
follow FOLLOW_OUT="$T/follow" -- a-job b-job
[ "$?" = 1 ] && grep -q '^usage:' "$T/err" || f "follow of two Jobs: $(cat "$T/err")"
follow -u FOLLOW_OUT -- infra-7290-rowbench-pair-not-a-reading-x7k2q
[ "$?" = 1 ] && grep -q "FOLLOW_OUT='' is no directory" "$T/err" || f "follow with no FOLLOW_OUT: $(cat "$T/err")"
follow FOLLOW_OUT="$T/none" -- infra-7290-rowbench-pair-not-a-reading-x7k2q
[ "$?" = 1 ] && grep -q "FOLLOW_OUT='$T/none' is no directory" "$T/err" && [ ! -e "$T/none" ] || f "follow into a missing FOLLOW_OUT: $(cat "$T/err")"
[ -z "$(ls -A "$T/follow")" ] || f "follow: a refused call wrote $(ls "$T/follow")"

# ---- follow: its parses
# shellcheck source=follow-attribution.sh
. "$here/follow-attribution.sh"
record() { jq -n --argjson c "$1" '{status: {conditions: $c}}'; }
[ "$(ended "$(record '[{"type": "Complete", "status": "True"}]')")" = 'Complete -' ] || f "ended: a Complete Job"
[ "$(ended "$(record '[{"type": "FailureTarget", "status": "True", "reason": "DeadlineExceeded"}, {"type": "Failed", "status": "True", "reason": "DeadlineExceeded"}]')")" = 'Failed DeadlineExceeded' ] ||
  f "ended: a Failed Job"
[ -z "$(ended "$(record '[{"type": "Suspended", "status": "False"}, {"type": "Complete", "status": "False"}]')")" ] || f "ended: a Job that has not ended"
[ -z "$(ended '{"status": {}}')" ] || f "ended: a Job with no conditions"
a=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
b=fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210
o=out/infra/infra-7290/shaped/infra-7290-rowbench-pair-not-a-reading-x7k2q-abcde
cat > "$T/log" <<LOG
ROWBENCH-JOB pod=infra-7290-rowbench-pair-not-a-reading-x7k2q-abcde node=n nproc=16
ROWBENCH-EVIDENCE-SMALL FAILED upload
ROWBENCH-EVIDENCE-SMALL gs://theorem-build-io/$o/rowbench-small.tar.gz generation=1798077834272685 sha256=$a bytes=91234 files=rowbench-head-row.sql rowbench-judgement.txt
ROWBENCH-CHECK a line that names ROWBENCH-EVIDENCE gs://theorem-build-io/x generation=1 sha256=short
ROWBENCH-EVIDENCE FAILED archive
2026-12-24T02:04:10.123456789Z ROWBENCH-EVIDENCE gs://theorem-build-io/$o/evidence.tar.gz generation=1798077836357883 sha256=$b bytes=27000000 script_exit=0
CSHAPED-V26-EVIDENCE gs://theorem-build-io/out/other/evidence.tar.gz generation=7 sha256=$a bytes=1 script_exit=1
LOG
want="small theorem-build-io $o/rowbench-small.tar.gz 1798077834272685 $a
evidence theorem-build-io $o/evidence.tar.gz 1798077836357883 $b
evidence theorem-build-io out/other/evidence.tar.gz 7 $a"
got=$(evidence_lines "$T/log")
[ "$got" = "$want" ] || f "evidence_lines: got
$got
want
$want"

# ---- rowbench.py capture: each reader's statement
# capture <side>:<db>:<count|nocount>:<the viewer's parameter number|none>...: rowbench.py capture
# over a log that holds, for each side, one read's bind of a row statement on db, with the stored
# count column or without, binding a viewer (access.VisibilityArgument's JSON) there or none.
capture() {
  rm -rf "$T/capture" && mkdir "$T/capture" &&
    python3 - "$T/capture" "$@" << 'PY' && P=ROWBENCH python3 "$here/rowbench.py" capture "$T/capture/pg.log" "$T/capture/reads.tsv" "$T/capture" > "$T/out" 2>&1
import hashlib, sys
d, log, tsv = sys.argv[1], b'', ''
for pid, spec in enumerate(sys.argv[2:], 100):
    side, db, count, viewer = spec.split(':')
    text = ('with recursive subjects as (select $1::text as key) select s.key'
            + (', (select c.count from public.issue_backlink_counts c where c.issue_key = s.key and c.definition_id = $2)' if count == 'count' else '')
            + (f', ${viewer}::jsonb' if viewer != 'none' else '') + ' from subjects s')
    params = [f"'{i}'" for i in range(1, 8)]
    params[0] = "'PRJC-1'"
    if viewer != 'none':
        params[int(viewer) - 1] = '\'{"sees": ["PRJC"], "person": "rowbench-scoped"}\''
    at = f'2026-12-24 08:00:00.{pid:03d} UTC [{pid}] {db} 00000 '
    record = (f'{at}LOG:  duration: 0.100 ms  bind stmtcache_{hashlib.sha256(text.encode()).hexdigest()[:48]}: {text}\n'
              f'{at}DETAIL:  Parameters: ' + ', '.join(f'${i} = {v}' for i, v in enumerate(params, 1)) + '\n').encode()
    tsv += f'{side}\tPRJC-1\tnoform\t{db}\t{len(log)}\t{len(log) + len(record)}\t200\n'
    log += record
open(f'{d}/pg.log', 'wb').write(log)
open(f'{d}/reads.tsv', 'w').write(tsv)
PY
}
readers='head:rb:count:none base:rb_base:nocount:none'
capture $readers head_scoped:rb:count:7 base_scoped:rb_base:nocount:2
[ "$?" = 0 ] && grep -q '^ROWBENCH-CAPTURE-STATEMENT side=base_scoped .* binds_viewer=\$2 stored_count_column=false$' "$T/out" &&
  grep -q '^ROWBENCH-CAPTURE-STATEMENT side=head_scoped .* binds_viewer=\$7 stored_count_column=true$' "$T/out" ||
  f "capture of both readers' statements: $(cat "$T/out")"
for viewer in none 3; do
  capture $readers head_scoped:rb:count:7 base_scoped:rb_base:nocount:$viewer
  [ "$?" = 1 ] && grep -q "^ROWBENCH-FAILED capture: reader B on the base sent a statement that binds .*, not main's visible statement (its viewer at \$2)" "$T/out" ||
    f "capture of reader B's base statement with viewer $viewer: $(cat "$T/out")"
done
capture $readers head_scoped:rb:nocount:7 base_scoped:rb_base:nocount:2
[ "$?" = 1 ] && grep -q '^ROWBENCH-FAILED capture: the head_scoped text must carry the stored count column' "$T/out" ||
  f "capture of reader B's head statement without the stored count: $(cat "$T/out")"
for viewer in none 2; do
  capture $readers head_scoped:rb:count:$viewer base_scoped:rb_base:nocount:2
  [ "$?" = 1 ] && grep -q '^ROWBENCH-FAILED capture: reader B on the head sent a statement that binds .*, not the visible stored-count statement (its viewer at \$7)' "$T/out" ||
    f "capture of reader B's head statement with viewer $viewer: $(cat "$T/out")"
done
capture $readers head_scoped:rb:count:7 base_scoped:rb_base:nocount:2 prev:rb_prev:count:none prev_scoped:rb_prev:count:none
[ "$?" = 0 ] && grep -q '^ROWBENCH-CAPTURE-UNIT side=prev_scoped reader=B none: .*same_as_reader_A_prev=true.* reader B has no prev of its kind$' "$T/out" &&
  [ "$(jq -c '.no_unit | keys' "$T/capture/rowbench-capture.json")" = '["prev_scoped"]' ] ||
  f "capture of a prev that sends reader B the statement for every row: $(cat "$T/out")"
capture $readers head_scoped:rb:count:7 base_scoped:rb_base:nocount:2 prev:rb_prev:count:none prev_scoped:rb_prev:count:7
[ "$?" = 0 ] && ! grep -q 'CAPTURE-UNIT' "$T/out" && [ "$(jq -c .no_unit "$T/capture/rowbench-capture.json")" = '{}' ] ||
  f "capture of a prev that sends reader B a statement for a viewer: $(cat "$T/out")"

# ---- rowbench.py pair_verdicts: the SLOWER line of each reader
# verdicts <state> <prev units> [<reader B's no-unit reason>]: pair_verdicts' lines for both readers'
# base and head, and the prev units given, each head 2 µs over its prev and its base everywhere.
verdicts() {
  python3 - "$here" "$@" << 'PY' > "$T/out" 2>&1
import sys
sys.path.insert(0, sys.argv[1])
import rowbench
state, prevs = sys.argv[2], sys.argv[3].split(',') if sys.argv[3] else []
no_unit = {'prev_scoped': sys.argv[4]} if len(sys.argv) > 4 else {}
units = ['base', 'base_on_head_schema', 'head', 'base_scoped', 'base_on_head_schema_scoped', 'head_scoped'] + prevs
timed = [u for u in units if not u.startswith('base_on')]
entry = {'median_vs_base': {'hl_us': 2.0, 'ci95_us': [1.0, 3.0]}, **({'median_vs_prev': {'hl_us': 2.0, 'ci95_us': [1.0, 3.0]}} if prevs else {})}
heads = [u for u in units if u.startswith('head')]
res = {'steady': {h: entry for h in heads}, 'fresh': {h: {str(p): entry for p in range(1, 7)} for h in heads}}
print('\n'.join(rowbench.pair_verdicts(state, 's0', res, timed, {u: 'rb' for u in units}, no_unit)))
PY
}
verdicts miss ''
[ "$?" = 0 ] && ! grep -q SLOWER "$T/out" && [ "$(grep -c '^VERDICT-WORKS state=miss reader=[AB] set=s0 head_minus_base' "$T/out")" = 2 ] ||
  f "verdicts without a prev: $(cat "$T/out")"
for state in miss hit; do
  verdicts $state prev,prev_scoped
  [ "$?" = 0 ] && [ "$(grep -c "^VERDICT-SLOWER state=$state reader=[AB] set=s0 head_minus_prev stat=median intervals_wholly_above_0_us=7_of_7" "$T/out")" = 2 ] &&
    grep -q "^VERDICT-SLOWER state=$state reader=B " "$T/out" || f "verdicts with both readers' prev in the $state state: $(cat "$T/out")"
done
verdicts miss prev 'the head before the fix sends reader B the statement for every row'
[ "$?" = 0 ] && grep -q '^VERDICT-SLOWER state=miss reader=A set=s0 head_minus_prev stat=median intervals_wholly_above_0_us=7_of_7' "$T/out" &&
  grep -q '^VERDICT-SLOWER state=miss reader=B set=s0 none: the head before the fix sends reader B the statement for every row$' "$T/out" ||
  f "verdicts with a prev that left reader B no unit: $(cat "$T/out")"

if [ "${#fails[@]}" = 0 ]; then
  echo "PASS attribution-scripts-test: submit (6 calls, job_of, cpu_guaranteed), follow (5 refused calls, ended, evidence_lines), capture (5 refused, 3 kept), verdicts (4)"
  rm -rf "$T"
  exit 0
fi
printf 'FAIL %s\n' "${fails[@]}"
echo "work dir $T"
exit 1
