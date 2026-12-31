#!/usr/bin/env bash
# Each line: what is taken away, the file, the sed program that takes it away, and the words of the failure that must follow.
set -uo pipefail
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
TRIAL_TEST_LOADGEN=$(realpath -- "$TRIAL_TEST_LOADGEN"); export TRIAL_TEST_LOADGEN
bad=0
one() {
  local what=$1 file=$2 change=$3 want=$4 dir out
  dir=$(mktemp -d); mkdir "$dir/cluster"; cp -r "$here"/. "$dir/cluster/"; cp "$here/../common.sh" "$dir/"
  sed -i -E "$change" "$dir/cluster/$file"
  if cmp -s "$here/$file" "$dir/cluster/$file"; then echo "NO CHANGE: $what"; bad=1; return; fi
  if out=$(timeout 100 bash "$dir/cluster/trial.test.sh" 2>&1); then echo "STAYS GREEN: $what"; bad=1
  elif grep -qE "FAIL: .*$want" <<<"$out"; then echo "red as wanted: $what: $(grep -m1 '^FAIL' <<<"$out" | cut -c1-140)"
  else echo "RED FOR ANOTHER REASON: $what: $(grep -v loadtest-file <<<"$out" | head -5 | cut -c1-200)"; bad=1; fi
}
one "a: the run's step goes to the load step of the same name" trial.sh 's/^  begin_step (shape|prewarm-stop) /  run_step \1 /' "the first run ended with|the calls differ from the closed list"
one "a: the run also reads its pods" trial.sh 's/^  begin_step prewarm-stop/  kube get pods >\/dev\/null 2>\&1 || true\n&/' "the calls differ from the closed list"
one "a: the copy calls a tool of Google" trial.sh 's/^  names=\$\(trial_files/  gcloud sql instances list >\/dev\/null 2>\&1 || true\n&/' "the calls differ from the closed list"
one "a: the runner stays" trial.sh "s/^  trap 'kube delete job.*/  :/" "the calls differ from the closed list"
one "a: the step comes at once" trial.sh 's/^TRIAL_HOLD_SECONDS=1800/TRIAL_HOLD_SECONDS=60/' "hold its prewarm step back"
one "b: a Job of c0a03 may run any command" trial.sh 's/^  \[\[ \$RUN_NAME != "\$TRIAL_CAMPAIGN"-\* \]\] \|\| \[ "\$1" = trial \] \|\|/  true ||/' "prepare .*c0a03-d1-c1"
one "b: trial for another campaign" trial.sh 's/^  \[\[ \$RUN_NAME == "\$TRIAL_CAMPAIGN"-\* \]\] \|\|/  true ||/' "trial prepare as c9502"
one "b: the wrapper leaves the word out" cluster-trial.sh 's/ -- trial "/ -- "/' "the wrapper made no prepare Job|the prepare Jobs run"
one "b: the wrapper goes on where the real form is admitted" cluster-trial.sh '0,/^  exit 1$/s//  exec "$here\/cluster.sh" "${before[@]}" -- trial "${after[@]}"/' "where the cluster"
one "b: the wrapper takes any refusal" cluster-trial.sh "s/^\[\[ \\\$refusal == .*/true || {/" "where the cluster role"
one "d: a real word in a file" trial.sh 's/project: "ACME"/project: "OTHER"/' "hold other words"
one "d: the manifest's own words" trial.sh 's/seed_dump_sha256: \$m\.seed\.dump_sha256/seed_dump_sha256: $m.project/' "hold other words"
exit "$bad"
