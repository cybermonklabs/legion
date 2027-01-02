#!/bin/bash
# usage: run-orders.sh <head commit> <base commit> "<host:length> ..."
D=/legion/scratch/tmp/impl/onequeue/driver
P=$(cd $D && tar czf - orders.sh one-queue-orders.test.ts one-queue-orders-claude.test.ts $(cd $D; ls one-queue-orders-codex.test.ts 2>/dev/null) | base64 -w0)
cd /legion/scratch/tmp/impl/onequeue/wt && exec "$LEGION_REMOTE_TEST" --ref "$1" --second-ref "$2" --class build-nosandbox-spot --cpus ${CPUS:-16} --cpu-request 8 --mem 48Gi --sh "export DRV=\$(mktemp -d) && echo $P | base64 -d | tar xzf - -C \$DRV && SHARDS=${SHARDS:-7} ORDERS='$3' bash \$DRV/orders.sh"
