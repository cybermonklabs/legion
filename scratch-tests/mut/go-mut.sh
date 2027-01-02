# go-mut.sh <log> <ref> <script> [names...]
set -euo pipefail
log=$1 ref=$2 script=$3; shift 3
pack=$(base64 -w0 "$TMPDIR/t10504/mut/$script")
"$LEGION_REMOTE_TEST" --ref "$ref" --owner engineering --project infra --out "$TMPDIR/t10504/$log" --deadline 3300 \
  --sh "mkdir -p /work/tmp/mut && printf %s '$pack' | base64 -d >/work/tmp/mut/m.py && python3 -I /work/tmp/mut/m.py $*" 2>&1 | grep -E "^(CLEAN|SKIP|CAUGHT|BUILD|SURVIVED)|LEGION_REMOTE_TEST_EXIT|exit " | cut -c1-900
