#!/bin/bash
# pairs.sh <out> <part file or seed> <count>: before -> now, and #22544 -> #22544 with this change
cd $TMPDIR/el; PE=$PWD/tree/packages/proof-editor; n=$(basename $2 .json)
bun s/many.ts $PWD/tree/packages $2 $3 $PE/src-base $PE/src-fin > $1/$n.a.txt 2> $1/$n.a.err
bun s/many.ts $PWD/tree/packages $2 $3 $PE/src-j22544 $PE/src-jboth > $1/$n.b.txt 2> $1/$n.b.err
