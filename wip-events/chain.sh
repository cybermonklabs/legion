#!/bin/bash
# chain.sh <n>: the round <n> (push, vets, documents, own tests), and where it is green the three label lists and the comparison
cd /legion/scratch/tmp/i10462/f/events; n=$1
BRK="$2" ./runs.sh $n > runs$n.out 2>&1; cut -c1-500 runs$n.out; date -u +%H:%MZ
if grep -q 'EV vet \[testhooks\] exit=0' regen$n.res && grep -q 'EV vet \[\] exit=0' regen$n.res && [ ! -s regen$n.patch ] && [ "$(grep -cE 'EV (whole (routes|sight|rest)|kit) exit=0' mine$n.res)" = 4 ]; then
  ./heads.sh $n > heads$n.out 2>&1 & ./more.sh $n > more$n.out 2>&1 & bash biome.sh $(cat WIP) > biome$n.out 2>&1 & ./save.sh > save$n.out 2>&1 & wait
  cut -c1-500 heads$n.out more$n.out biome$n.out save$n.out
else echo "NOT GREEN: no long run"; fi; date -u +%H:%MZ
