#!/usr/bin/env bash
# submit.sh HEAD LAB: create and follow one prepared tasks-driver Job (prepare.sh HEAD first) through the
# fetched runner, with the same flags its dry run used. The runner keeps an unfinished Job when an
# outside signal kills one of its children, and prints how to read its result.
set -uo pipefail
H=${1:?head} LAB=${2:?label}
S=/legion/scratch/tmp/tester-abc.APCpb4
R=/legion/scratch/tmp/tester-newsctl.t7Frlo/repo
short=${H:0:8}
[[ -s $S/$LAB.$short.cmd && -s $S/$LAB.$short.server.json ]] || { echo "not prepared: $LAB at $short"; exit 2; }
cmd=$(<"$S/$LAB.$short.cmd")
cd "$R" || exit 2
bash "$S/runner/legion-remote-test.sh" --ref "$H" --cpus 2 --mem 7Gi --work-disk 12Gi --deadline 7200 \
  --title "INFRA-4113 tester $LAB at $short" --artifacts /work/artifacts \
  --out "$S/$LAB.$short.log" --sh "$cmd"
echo "SUBMIT-EXIT $LAB $short $?"
