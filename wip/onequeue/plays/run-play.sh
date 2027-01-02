#!/bin/bash
# usage: run-play.sh <tree> <package dir> <test file> <append file> [limit]   plays an appendix to a copy of a test file, and takes the copy out again
T=$1; D=$2; F=$3; A=$4; L=${5:-120}
C=$T/$D/$(dirname $F)/zz-play-$(basename $A .append.ts).test.ts
cat $T/$D/$F /legion/scratch/tmp/impl/onequeue/plays/$A > $C
N=$(grep -o 'describe("ENTRY[0-9A-Z]*' /legion/scratch/tmp/impl/onequeue/plays/$A | head -1 | sed 's/describe("//')
(cd $T/$D && timeout -s KILL $L bun test --timeout 60000 "$(dirname $F)/$(basename $C)" -t "$N" 2>&1 | grep -v "^ *at \|^(skip)")
rm -f $C
