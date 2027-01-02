#!/usr/bin/env bash
D=$TMPDIR/ds; K=$(cat $D/merge.commit)
for i in 1 2 3; do
  echo "try $i starts $(date -u +%T)"
  "$LEGION_REMOTE_TEST" --ref $K --out $D/check.log --keep-job --cpus 8 --mem 14Gi --sh "$(cat $D/cluster-check.sh)" > $D/check.out 2>&1; rc=$?
  echo "try $i exit $rc $(date -u +%T)"
  grep -qE 'job builds/legion-rt-[a-z0-9]{5}' $D/check.out && break
  grep -iE 'killed|cannot|refus|usage|needs' $D/check.out | tail -3 | cut -c1-240
  [ $rc = 70 ] || [ $rc = 137 ] || break
  sleep 10
done
tail -60 $D/check.log 2>/dev/null | cut -c1-420
