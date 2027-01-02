#!/bin/bash
# usage: run-plays.sh <head> <second commit>   plays the old entries on both trees in one cluster run
O=/legion/scratch/tmp/impl/onequeue
P=$(cd $O && tar czf - -C driver plays.sh -C ../plays $(cd plays; ls *.append.ts) | base64 -w0)
cd $O/wt && exec "$LEGION_REMOTE_TEST" --ref "$1" --second-ref "$2" --class build-nosandbox-spot --cpus 16 --cpu-request 8 --mem 48Gi --sh "export DRV=\$(mktemp -d) && echo $P | base64 -d | tar xzf - -C \$DRV && bash \$DRV/plays.sh"
