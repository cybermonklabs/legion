#!/bin/bash
# step.sh <deploys|acts> <head> <branch> <tag> <labels prefix> <route>... : generator, then, where it compiles, the own tests and the comparison with #22047's old head
cd /legion/scratch/tmp/i10462/f/hdeploys; w=$1 h=$2 b=$3 t=$4 l=$5; shift 5; BASE=a084ec06899e5d6d6c73d42a4ebb0f42b3af0288
./gen.sh $h $b gen-$t > gen-$t.out 2>&1; cat gen-$t.out; grep -q 'vet 0;vet hooks 0' gen-$t.out || { echo "does not compile: no further run"; exit 1; }
./runall.sh $h $b $t $l 0 1 > $t-all.out 2>&1 &
./sbs.sh $BASE $h $w sbs-$t "$@" > sbs-$t.out 2>&1 &
wait; echo "== tests"; cat $t-all.out; echo "== comparison"; cut -c1-400 sbs-$t.out | tail -12; grep -aohE '20270102T[0-9]{6}Z-[0-9a-f]{12}-[0-9a-f]{4}' gen-$t.log $t-0.log $t-1.log sbs-$t.log | sort -u
