#!/bin/bash
# retry the production read while the role's two connections are taken
for i in $(seq 1 20); do
  out=$(QFILE=$1 bash /legion/scratch/tmp/rq/prod.sh 2>&1); rc=$?
  case "$out" in *"too many connections"*) sleep 2;; *) printf '%s\n' "$out"; exit $rc;; esac
done
echo "still too many connections"; exit 1
