#!/usr/bin/env bash
# Scratch, never merged (INFRA-9656, #14581): the mutation rows that scripts/rr/rows6.txt names, over tools/testkeys
# of this tree, each one edit given to go test by -overlay, with the tests run with no edit first and last.
# Usage: rr-mutate.sh [workers]
set -euo pipefail
mkdir -p /work/out/mut
go version
echo "MUT at $(git rev-parse HEAD), the change $(git rev-parse HEAD^); $(grep -c . scripts/rr/rows6.txt) rows"
MUTATE_ROWS=$PWD/scripts/rr/rows6.txt MUTATE_WORKERS=${1:-7} python3 -I scripts/rr/mutate.py "$PWD" /work/out/mut | tee /work/out/mutate.out
