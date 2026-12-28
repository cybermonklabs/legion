#!/usr/bin/env bash
# six.sh <packages/envoy of a checkout> [out dir]: the tester's controls (1) to (5) and (7) of c-order as overlays on that checkout, each on its named tests, each judged by the failure it must show. Needs DISPATCH_TEST_DATABASE_URL or LEGION_TEST_PG_DSN. Run it under: flock /legion/scratch/tmp/infra9586/go.lock
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd); C=$(cd "$1" && pwd); O=${2:-$(mktemp -d "$TMPDIR/six-XXXX")}; mkdir -p "$O"
export GOWORK=off GOMEMLIMIT=3GiB DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
python3 "$HERE/mk45.py" "$C" "$O/mut" | grep -E 'MISS (c01|c02|c03|c04|c05|c07) ' && { echo "a control no longer fits"; exit 2; }
K=TestALaneWindowKeepsItsOrderThroughAFailedSend; S=TestAStoppedLaneRunReplaysItsSuffixBeforeTheNextRunBatches
for c in c01 c02 c03 c04 c05 c07; do
  case $c in c01) t="$K|$S";; c02|c03) t=$S;; *) t=$K;; esac
  python3 - "$O/mut/$c" "$C" > "$O/$c.overlay.json" <<'PY'
import json,sys
d,c=sys.argv[1:]; print(json.dumps({'Replace':{f'{c}/{f}':f'{d}/{f}' for f in json.load(open(d+'/files.json'))['files']}}))
PY
  (cd "$C" && GOFLAGS="-p=2 -overlay=$O/$c.overlay.json" go test -count=1 -json -timeout 300s -run "^($t)\$" ./internal/dispatch/outbox/ > "$O/$c.jsonl" 2> "$O/$c.stderr")
  echo "== $c exit $?"; jq -r 'select(.Action=="fail" and .Test!=null)|"  FAIL "+.Test' "$O/$c.jsonl" | sort
  jq -r 'select(.Action=="output")|.Output' "$O/$c.jsonl" | grep -E '_test\.go:[0-9]+: ' | grep -vE 'cloned from|storetest' | cut -c1-230
done
python3 "$HERE/judge45.py" "$O" | grep -E 'c01|c02|c03|c04|c05|c07'
echo "logs: $O"
