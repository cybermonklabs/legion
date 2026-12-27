#!/usr/bin/env bash
# compile.sh <names...>: builds each control's packages as an overlay, one at a time.
N=$(cat /legion/scratch/tmp/infra9586-tester-current); C=$N/clone/packages/envoy; cd $C; export GOWORK=off GOFLAGS=-p=2 GOMEMLIMIT=2GiB
for m in "$@"; do
  python3 - $N/mut/$m $C <<'PY'
import json,sys,os
d,c=sys.argv[1:]; f=json.load(open(d+'/files.json'))['files']; json.dump({'Replace':{c+'/'+x:d+'/'+x for x in f}},open(d+'/overlay.json','w'))
PY
  out=$(go vet -overlay=$N/mut/$m/overlay.json ./internal/bus/ ./internal/dispatch/duty/ ./internal/dispatch/outbox/ 2>&1 | grep -v downloading | head -4); echo "$m ${out:-ok}"
done; echo COMPILE_DONE
