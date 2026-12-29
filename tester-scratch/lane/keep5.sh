#!/usr/bin/env bash
# keep5.sh <full head> <full main> <8 digits of the old head>: never more than four places: the old head's parts, the merger's build at the new head (its place is kept until its output says that it ended), ours. One part until the file go-all is there. Then the drive, once every part has started and a place is free.
W=$(cat /legion/scratch/tmp/infra9586-tester-current); H=$1 M=$2 S=${1:0:8}; D=$W/lane/$S OLD=$W/lane/$3
build() { local n=1 f=/legion/scratch/tmp/m-build-final-all.out; [ -e $f ] && grep -qE 'legion-remote-test: (exit [0-9]+|deleted job)' $f && n=0; f=/legion/scratch/tmp/m-own-final.out; [ -e $f ] && ! grep -qE 'legion-remote-test: (exit [0-9]+|deleted job)' $f && n=$((n+1)); echo $n; }
parts() { local n=0 f; for f in $1/logs/*.launch; do [ -e "$f" ] && ! tail -1 "$f" | grep -q '^exit ' && n=$((n+1)); done; echo $n; }
while :; do b=$(build); o=$(parts $OLD); if [ -e $D/go-all ]; then s=$((4-b-o)); [ $s -lt 1 ] && s=1; else s=1; fi
  [ "$(cat $D/slots)" = $s ] || { echo $s > $D/slots; echo "$(date -u +%T) places for parts: $s (old parts $o, build $b)" >> $D/starts; }
  left=0; while read -r p; do [ -e $D/logs/$p.launch ] || left=$((left+1)); done < $D/order
  if [ $left = 0 ] && [ $(($(parts $D)+b+o)) -lt 4 ]; then echo "$(date -u +%T) start drive" >> $D/starts; exec bash $W/dr/launch.sh $H $M; fi; sleep 8; done
