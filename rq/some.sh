#!/bin/bash
# some.sh <name> <label>…: the named targets at the head
export REF=$(cat /legion/scratch/tmp/rq/head); n=$1; shift; a=(); for l in "$@"; do a+=(--bazel "$l"); done
echo "ref $REF targets $#"; exec /legion/scratch/tmp/rq/rt.sh $n --tail 300 "${a[@]}"
