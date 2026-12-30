#!/bin/bash
# snap1.sh : builds the search on snap-1's library, then my own tree; the first one plays once per muted finding
cd /legion/scratch/tmp/infra9024-r12.Vz7asB/box/packages/envoy
flock --close /legion/scratch/tmp/infra9024-compile6.lock env GOFLAGS=-p=2 GOMEMLIMIT=2GiB go test -vet=off -c -gcflags=-e -overlay /legion/scratch/tmp/core62/gaps/v46/snap1/o.json -o /legion/scratch/tmp/core62/gaps/v46/snap1.test ./nativeclient; echo "compiled $?"
cd /legion/scratch/tmp/core62/gaps/v46
H='at log place'; A='^at_host names'; P='^the answered place is'; D='read to its end'
for only in "damaged copy|$H|$A|$P" "log place in handled|$A|$P|$D" "at_host|$H|$P|$D" "answered place|$H|$A|$D" "crash|$H|$A|$P|$D"; do
  name=${only%%|*}; mute=${only#*|}
  MUTE="$mute" python3 starts.py $PWD/snap1.test - | sed "s/^\[-\]/[$name]/"
done
echo done
