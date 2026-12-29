#!/usr/bin/env bash
# keep6.sh <full head> <full main>: c-stream's two Jobs at that head: the drive (with the 2.10.29 control and the import rule's controls) once one part has ended, the ten cases with s1 to s3 once two have, so that all of ours stay within 12 beside the build's four.
W=$(cat /legion/scratch/tmp/infra9586-tester-current); H=$1 M=$2 S=${1:0:8}; D=$W/lane/$S; export LEGION_REMOTE_TEST_SRC_BUNDLE=off
ended() { local n=0 f; for f in $D/logs/*.launch; do [ -e "$f" ] && tail -1 "$f" | grep -qE '^exit [0-9]+' && ! tail -1 "$f" | grep -qE '^exit (70|143) ' && n=$((n+1)); done; echo $n; }
until [ "$(ended)" -ge 2 ]; do [ -e $D/stopE ] && exit 0; sleep 5; done; echo "$(date -u +%T) start drive" >> $D/starts; bash $W/dr/launch.sh $H $M > $D/drive.out 2>&1 &
until [ "$(ended)" -ge 3 ]; do [ -e $D/stopE ] && exit 0; sleep 5; done; echo "$(date -u +%T) start c-stream's cases" >> $D/starts; bash $W/launch-a.sh $S rest > $D/rest.out 2>&1 &
wait; echo "$(date -u +%T) both ended"; cat $D/drive.out $D/rest.out | cut -c1-260
