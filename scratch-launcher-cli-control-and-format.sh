#!/usr/bin/env bash
set -euo pipefail
export GOMAXPROCS=4 GOMEMLIMIT=5GiB GOFLAGS=-p=2
scratch=$(mktemp -d "$RUNNER_TEMP/launcher-cli-control.XXXXXX")
trap 'rm -rf -- "$scratch"' EXIT
go -C packages/daemon build -o "$scratch/legion-control" ./cmd/legion
set +e
LEGION_SMOKE_BINARY="$scratch/legion-control" python3 scratch-launcher-cli-smoke.py >"$scratch/smoke.log" 2>&1
status=$?
set -e
cat "$scratch/smoke.log"
python3 - "$scratch/smoke.log" "$status" <<'PY'
import json
import sys
rows = [json.loads(line) for line in open(sys.argv[1])]
verdict = next((row for row in reversed(rows) if row.get('event') == 'verdict'), None)
failed = [row['name'] for row in rows if row.get('event') == 'check' and not row.get('passed')]
expected = 'cut to the first entry, generation 2: after the cut, the table holds exactly these source entries'
if sys.argv[2] != '1' or not verdict or verdict['passed'] or failed != [expected]:
    raise SystemExit('The source-property control did not fail its exact saved-list assertion.')
print('CLI_SOURCE_LOSS_CONTROL_OBSERVED', flush=True)
PY
cd "$RT_SECOND_ROOT"
bash scratch-launcher-package-format.sh
