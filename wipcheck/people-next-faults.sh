#!/usr/bin/env bash
# people-next-faults.sh FAULT...: the callout's table, the named faults caught, and each planted fault of the tree applies
set -uo pipefail
export GOMAXPROCS=8 PYTHONDONTWRITEBYTECODE=1
go -C packages/envoy test -tags testhooks -count=1 -run '^TestEveryMailPathIsJudgedByTheAppliedList$' -v ./internal/cipher/natscallout/ >/tmp/n.log 2>&1; rc=$?
grep -E '^(ok|FAIL|panic)' /tmp/n.log | cut -c1-200; grep -c 'PASS: .*a_machine_under_the_name_of_a_person_before' /tmp/n.log; echo "NEXT_TABLE_EXIT $rc"
bash packages/envoy/scripts/airlock-mutants.sh "$@" 2>&1 | grep -E '^(PASS|FAIL|UNKNOWN|SKIPPED|airlock-mutants|[A-Z ]+:)' | cut -c1-300; echo "NEXT_FAULTS_EXIT ${PIPESTATUS[0]} of $#"
python3 -I - <<'P'
import pathlib, re
packages = re.compile(r"^NATS_MUTANT_PACKAGES=\(\n.*?^\)\n", re.M | re.S)
ours = packages.search(pathlib.Path("packages/envoy/scripts/airlock-mutants.sh").read_text())[0]
runner = pathlib.Path("wipcheck/people-rejoin-applyrunner.sh").read_text()
pathlib.Path("packages/envoy/scripts/airlock-mutants-apply.sh").write_text(packages.sub(lambda _: ours, runner))
P
bash packages/envoy/scripts/airlock-mutants-apply.sh --apply-only >/tmp/apply.log 2>&1; rc=$?
grep -vE '^APPLIES: ' /tmp/apply.log | cut -c1-400 | tail -20; echo "NEXT_APPLIES $(grep -c '^APPLIES: ' /tmp/apply.log) of $(git ls-files 'packages/envoy/**/testdata/mutants/*.patch' | wc -l)"; echo "NEXT_APPLY_EXIT $rc"
