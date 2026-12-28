#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=v36-forward-repair-judges-harness.sh
. "$lib/v36-forward-repair-judges-harness.sh"

usage_status=0
usage_said=$(bash "$lib/../v36-forward-repair.sh" --contract not-a-pair-s3cr3t 2>&1) || usage_status=$?
expect 'a malformed flag is a usage error' "$usage_status" 2
expect 'a usage error does not repeat the value it was given' "$([[ $usage_said == *s3cr3t* ]] && echo repeated || echo withheld)" withheld
usage_status=0
usage_said=$(bash "$lib/../v36-forward-repair.sh" --old-commit a --repair-commit b --pg-bin "$scratch" --evidence "$scratch/ev" 2>&1) || usage_status=$?
expect 'a run without --repair-expects is a usage error' "$usage_status" 2
expect 'the usage error names --repair-expects' "$([[ $usage_said == *'--repair-expects is required'* ]] && echo named || echo silent)" named

expect 'a reported case is named in the receipts a daemon-go-job.sh script step reads' \
  "$( (work=$scratch/rc evidence=$scratch/rc-ev; mkdir -p "$work/cases/census" "$evidence/cases"
    : >"$work/cases/census/checks.jsonl"; : >"$work/cases/census/observed.jsonl"; now >"$work/cases/census/started"; : >"$work/verdicts"
    LEGION_E2E_CASE_RECEIPTS=$scratch/rc-receipts finish_case census 0 >/dev/null; cat "$scratch/rc-receipts") )" census

judges_wrong
