#!/bin/bash
# read.sh <run name>: fetches the stored test logs of a --bazel run and prints the lines that count
set -e; D=/legion/scratch/tmp/t3/batch/runs; n=$1
u=$(grep -o 'gs://[^ ,]*/artifacts.tar.gz' $D/$n.out | tail -1); mkdir -p $D/$n.art
gcloud storage cp -q "$u" $D/$n.art/a.tgz 2>&1 | tail -1; tar -xzf $D/$n.art/a.tgz -C $D/$n.art
find $D/$n.art -name test.log | while read -r f; do
  echo "#### $f ($(wc -l < $f) lines)"
  grep -vE '_test\.go:[0-9]+: > ' $f | grep -nE '^(---|===|ok|FAIL|PASS|panic)|RESULT|zz_[a-z_]+\.go:[0-9]+: ' | cut -c1-${2:-900}
done
