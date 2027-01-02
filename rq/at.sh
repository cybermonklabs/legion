#!/bin/bash
# at.sh <name> <commit> <label> <test regexp>: one target's named tests at any pushed commit
export REF=$2; echo "ref $REF"; exec /legion/scratch/tmp/rq/rt.sh $1 --tail 300 --bazel "$3" --test-arg "-test.run=$4" --test-arg -test.v
