#!/usr/bin/env bash
# keep4.sh <full head> <full main>: never more than four places at that head, the merger's build among them; starts the drive with the 2.10.29 control once every part has started and one place is free.
W=$(cat /legion/scratch/tmp/infra9586-tester-current); H=$1 M=$2; S=${H:0:8}; D=$W/lane/$S; B=/legion/scratch/tmp/m-build-${S:0:4}-all.out
build() { grep -qE 'legion-remote-test: (exit [0-9]+|deleted job)' $B 2>/dev/null && echo 0 || echo 1; }
parts() { local n=0 f; for f in $D/logs/*.launch; do [ -e "$f" ] && ! tail -1 "$f" | grep -q '^exit ' && n=$((n+1)); done; echo $n; }
while :; do b=$(build); s=$((4-b)); [ "$(cat $D/slots)" = $s ] || { echo $s > $D/slots; echo "$(date -u +%T) places for parts: $s" >> $D/starts; }
  left=0; while read -r p; do [ -e $D/logs/$p.launch ] || left=$((left+1)); done < $D/order
  if [ $left = 0 ] && [ $(($(parts)+b)) -lt 4 ]; then echo "$(date -u +%T) start drive" >> $D/starts; exec bash $W/dr/launch.sh $H $M; fi; sleep 10; done
