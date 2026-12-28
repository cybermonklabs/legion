#!/usr/bin/env bash
# run-order.sh <full head sha> <pos|ctl-cmd|ctl-rest>
set -euo pipefail
N=$(cat /legion/scratch/tmp/infra9586-tester-current); H=$1 P=$2; S=${H:0:8}; read -r R L M < $N/jobs/$S/inputs-$P; mkdir -p $N/logs
"$LEGION_REMOTE_TEST" --ref "$H" --input "order45.py=$R" --input "plan45.json=$L" --input "mut45.tar.gz=$M" --class build-nosandbox-spot --cpus 8 --mem 24Gi --work-disk 64Gi --artifacts /work/order-proof --out $N/logs/order-$S-$P.log --tail 200 --sh 'python3 "$RT_INPUTS/order45.py"'
