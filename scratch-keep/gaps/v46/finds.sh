#!/bin/bash
# finds.sh : which broken builds of the review the search finds by itself, from each start, on my own tree
cd /legion/scratch/tmp/core62/gaps/v46
for id in rec-49 rev-1 rev-2 rev-5 rev-7 rev-8 rec-44 rec-45 rec-46 rec-50 rev-3 rev-4 rev-6 rev-16 rec-47 rec-53; do python3 starts.py $PWD/part.test $id; done
echo done
