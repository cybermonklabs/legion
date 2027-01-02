#!/usr/bin/env bash
. /legion/scratch/tmp/mirror.env
which=$1; H=$(cat $TMPDIR/pm/head.sha); D=$(cat $TMPDIR/pm/r2.dir); out=$D/$which-${H:0:8}.out
for n in 1 2 3 4 5 6 7 8; do
  r=$(bash $TMPDIR/pm/launch.sh $which 2>&1)
  if grep -q 'job builds/' $out; then echo "$r"; exit 0; fi
  echo "start $n of $which made no Job: $(grep -v '^$' $out | tail -1 | cut -c1-160)"; sleep 10
done
exit 1
