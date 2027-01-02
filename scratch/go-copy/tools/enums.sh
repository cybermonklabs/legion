#!/usr/bin/env bash
# enums.sh <head|base> <kinds...>
cd $TMPDIR/gocopy; C=/legion/workspaces/cybermonklabs/legion/infra-10563.go-copy; side=$1; shift
for k in "$@"; do PROBE_BINARY=$PWD/$side.test bash tools/go-side.sh $C ed/$k.jsonl $side/$k.jsonl; done
