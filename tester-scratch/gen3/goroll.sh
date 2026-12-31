#!/usr/bin/env bash
# goroll.sh <head> <base commit> <suffix>: the roll of two real builds of c-order, and control 27.
G=$(cd "$(dirname "$0")" && pwd); D=$(gzip -c $G/roll/driver.py | base64 -w0)
cd /legion/workspaces/cybermonklabs/legion/infra-9586; "$LEGION_REMOTE_TEST" --ref $1 --class build-nosandbox --cpus 8 --mem 24Gi --work-disk 60Gi --artifacts /work/tester-proof --small-artifacts --title "INFRA-9586 roll and control 27$3" --out $G/logs/roll$3.log --tail 60 --sh "set -euo pipefail; mkdir -p /work/tmp; printf %s $D | base64 -d | gunzip > /work/tmp/roll-driver.py; python3 /work/tmp/roll-driver.py $1 $2" > $G/logs/roll$3.launch 2>&1; echo "roll$3 exit $?"
