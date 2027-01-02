# go-cluster.sh <log> <ref> <base> "<ENV=...>" [runner args]
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
log=$1 ref=$2 base=$3 vars=$4; shift 4
pack=$(tar -C "$here" -cz --exclude='*.log' . | base64 -w0)
"$LEGION_REMOTE_TEST" --ref "$ref" --owner engineering --project infra --out "$TMPDIR/t10504/$log" \
  --postgres-data-disk 30Gi --postgres-mem 10Gi --postgres-cpus 4 --postgres-setting fsync=on --postgres-setting synchronous_commit=on --postgres-setting full_page_writes=on \
  --cpus 7 --mem 16Gi --work-disk 40Gi "$@" \
  --sh "mkdir -p /work/tmp/drive && printf %s '$pack' | base64 -d | tar -xz -C /work/tmp/drive && $vars bash /work/tmp/drive/cluster.sh $base" 2>&1 | tail -60 | cut -c1-1800
