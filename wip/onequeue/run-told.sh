#!/bin/bash
# usage: run-told.sh <head>
O=/legion/scratch/tmp/impl/onequeue
P=$(cd $O && tar czf - -C driver told-plays.sh -C ../plays e10t.append.ts e10u.append.ts | base64 -w0)
cd $O/wt && exec "$LEGION_REMOTE_TEST" --ref "$1" --class build-nosandbox-spot --cpus 16 --cpu-request 8 --mem 48Gi --sh "export DRV=\$(mktemp -d) && echo $P | base64 -d | tar xzf - -C \$DRV && bash \$DRV/told-plays.sh"
