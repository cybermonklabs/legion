#!/usr/bin/env bash
# submit_h.sh HEAD LAB: create and follow one Job prepare_h.sh dry-ran, with the same flags and size.
set -uo pipefail
H=${1:?head} LAB=${2:?label}
S=/legion/scratch/tmp/tester-abc.APCpb4
R=/legion/scratch/tmp/tester-newsctl.t7Frlo/repo
short=${H:0:8}
[[ -s $S/$LAB.$short.cmd && -s $S/$LAB.$short.server.json && -s $S/$LAB.$short.size ]] || { echo "not prepared: $LAB at $short"; exit 2; }
read -r _ mem disk deadline <"$S/$LAB.$short.size"
cmd=$(<"$S/$LAB.$short.cmd")
cd "$R" || exit 2
bash "$S/runner/legion-remote-test.sh" --ref "$H" --cpus 2 --mem "$mem" --work-disk "$disk" --deadline "$deadline" \
  --title "INFRA-4113 tester $LAB at $short" --artifacts /work/artifacts \
  --out "$S/$LAB.$short.log" --sh "$cmd"
echo "SUBMIT-EXIT $LAB $short $?"
