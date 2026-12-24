#!/usr/bin/env bash
# attribution-scripts-test.sh: submit-attribution.sh's and follow-attribution.sh's argument handling
# and their parses, with a stand-in kubectl first on PATH, so nothing reaches a cluster:
#   submit  no manifest, a manifest that is no Job, a dry run that names another manager, a Job that
#           lost CPU request = limit (deleted, exit 1), and a kept Job printed as place-attribution.sh
#           reads it; job_of and cpu_guaranteed on kubectl's outputs;
#   follow  no Job, a name that is no Job's, FOLLOW_OUT unset or no directory; ended on the manager's
#           conditions; evidence_lines on the run script's EVIDENCE-SMALL and EVIDENCE lines, bare,
#           after kubectl's timestamps and after another prefix, beside lines it must not take.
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

if [ "${#fails[@]}" = 0 ]; then
  echo "PASS attribution-scripts-test: submit (6 calls, job_of, cpu_guaranteed), follow (5 refused calls, ended, evidence_lines)"
  rm -rf "$T"
  exit 0
fi
printf 'FAIL %s\n' "${fails[@]}"
echo "work dir $T"
exit 1
