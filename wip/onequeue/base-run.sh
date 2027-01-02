#!/bin/bash
# usage: base-run.sh <dir> <bun test args...>   runs with the base's product files, then restores HEAD's
W=/legion/scratch/tmp/impl/onequeue/wt; B=620f9152d74423dca539e7005dc5f2a3ddc50c8c
F="packages/claude-envoy/src/envoy-channel-server.ts packages/envoy-client/src/host/followed-topics.ts packages/envoy-client/src/host/native-removals.ts packages/envoy-client/src/host/removals.ts packages/pi-envoy/extensions/envoy.ts packages/pi-envoy/src/follow-saves.ts"
S=/legion/scratch/tmp/impl/onequeue/saved-src; mkdir -p $S
cd $W; for f in $F; do cp "$f" "$S/$(echo $f | tr / _)"; git show $B:$f > $f; done
D=$1; shift
(cd $W/$D && timeout -s KILL ${LIMIT:-50} bun test "$@")
cd $W; for f in $F; do cp "$S/$(echo $f | tr / _)" "$f"; done
