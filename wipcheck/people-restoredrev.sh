#!/usr/bin/env bash
# people-restoredrev.sh: the vets, the extended live test five times, its faults, every fault's context, Gazelle, and both packages whole
set -uo pipefail
export GOMAXPROCS=8 PYTHONDONTWRITEBYTECODE=1
bad=0
report() { printf 'RESTORED_%s_EXIT %d\n' "$1" "$2"; [ "$2" = 0 ] || bad=1; }
P=(./cmd/cipherd/ ./internal/login/people/)
go -C packages/envoy vet -tags '' "${P[@]}" 2>&1 | grep -v '^go: downloading'; report VET_none "${PIPESTATUS[0]}"
go -C packages/envoy vet -tags testhooks "${P[@]}" 2>&1 | grep -v '^go: downloading'; report VET_testhooks "${PIPESTATUS[0]}"
go -C packages/envoy test -tags testhooks -count=5 -v -timeout 20m -run '^TestOneLostProjectGetsNewAuthority$' ./cmd/cipherd/ >/tmp/restored-five.log 2>&1; rc=$?
grep -E '^(ok|FAIL|panic)|^ *--- |was cut [0-9]' /tmp/restored-five.log | cut -c1-240; report FIVE $rc
bash wipcheck/why.sh nats-people-older-revision-is-no-loss nats-people-project-loss-not-queued nats-people-dropped-name-not-queued; report FAULTS $?
python3 -I - <<'X'
import pathlib, re
packages = re.compile(r"^NATS_MUTANT_PACKAGES=\(\n.*?^\)\n", re.M | re.S)
ours = packages.search(pathlib.Path("packages/envoy/scripts/airlock-mutants.sh").read_text())[0]
runner = pathlib.Path("wipcheck/people-rejoin-applyrunner.sh").read_text()
pathlib.Path("packages/envoy/scripts/airlock-mutants-apply.sh").write_text(packages.sub(lambda _: ours, runner))
X
bash packages/envoy/scripts/airlock-mutants-apply.sh --apply-only >/tmp/restored-apply.log 2>&1; rc=$?
grep -vE '^APPLIES: ' /tmp/restored-apply.log | cut -c1-400 | tail -20
echo "RESTORED_APPLIES $(grep -c '^APPLIES: ' /tmp/restored-apply.log) of $(git ls-files 'packages/envoy/**/testdata/mutants/*.patch' | wc -l)"; report APPLY $rc
bash wipcheck/people-each-gazelle.sh; report GAZELLE $?
go -C packages/envoy test -tags testhooks -count=1 -v -timeout 40m "${P[@]}" >/tmp/restored-whole.log 2>&1; rc=$?
grep -E '^(ok|FAIL|panic)|^ *--- (FAIL|SKIP)|^--- PASS: Test(OneLostProject|HeldPersonCuts|DispatchLossCuts|LimitedMemberLoss)' /tmp/restored-whole.log | cut -c1-240
echo "RESTORED_WHOLE passed $(grep -c '^--- PASS' /tmp/restored-whole.log) failed $(grep -c '^--- FAIL' /tmp/restored-whole.log) skipped $(grep -c -- '--- SKIP' /tmp/restored-whole.log)"
report WHOLE $rc
printf 'RESTORED_ALL_EXIT %d\n' "$bad"
exit "$bad"
