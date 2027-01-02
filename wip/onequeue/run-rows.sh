#!/bin/bash
# usage: run-rows.sh <head> <base or -> <detail lines> <file...>
R=$1; B=$2; N=$3; shift 3; P=$(base64 -w0 < /legion/scratch/tmp/impl/onequeue/driver/rows.sh)
S=(); [ "$B" != - ] && S=(--second-ref "$B")
cd /legion/scratch/tmp/impl/onequeue/wt && exec "$LEGION_REMOTE_TEST" --ref "$R" "${S[@]}" --class build-nosandbox-spot --cpus 16 --cpu-request 8 --mem 48Gi --sh "export DRV=\$(mktemp -d) && echo $P | base64 -d > \$DRV/rows.sh && DETAIL=$N FILES='$*' bash \$DRV/rows.sh"
