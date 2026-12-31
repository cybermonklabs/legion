#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" GOFLAGS=-mod=readonly
W=$(mktemp -d)
(cd packages/daemon && go build -o $W/nats-server github.com/nats-io/nats-server/v2 ); export TESTNATS_SERVER_2_15_4=$W/nats-server; (cd packages/envoy && go build -o $W/natsimage ./internal/testnats/cmd/natsimage) && export LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage
# compares named daemon tests between K's base and K: NAMES, TRIES
export GOFLAGS=-mod=readonly
for i in $(seq 0 7); do mkdir -p $W/js$i; $W/nats-server -js -a 127.0.0.1 -p $((4300+i)) -m $((8300+i)) -sd $W/js$i > $W/nats$i.log 2>&1 & done
CS=" 317a83efc4990fe5ee756bf7a90645b64844479a 7910192928e445f1779ac1a6faec5c8af7e79496 69f44edf349a66e17288a498003c72bf79435164 2c810698c63a5ce97f0d8d775d6737f082415f67"
cd $PWD
for c in $CS; do D=$W/t-${c:0:9}; mkdir -p $D; (git fetch -q --depth 1 https://github.com/cybermonklabs/legion.git $c && git archive $c | tar -x -C $D) || { echo "NOTREE $c"; continue; }; (cd $D/packages/daemon && go test -c -vet=off -o $W/b-${c:0:9} ./internal/daemon) || echo "NOBUILD $c"; done
echo "== built"
one() { cd $W/t-$1/packages/daemon/internal/daemon || exit; i=${SLOT:-0}; export LEGION_TEST_NATS_URL=nats://127.0.0.1:$((4300+i)) LEGION_TEST_NATS_MONITOR_URL=http://127.0.0.1:$((8300+i)); timeout 200 $W/b-$1 -test.run "^$2\$" -test.timeout 180s > $W/o.$1.$2.$3 2>&1; echo "BIS $1 $2 exit $?"; rm -f $W/o.$1.$2.$3; }
export -f one; export W
{ for c in $CS; do for t in TestNoticeMatrixDelayedNotice TestNoticeMatrixMissedNotice; do for n in 1 2 3; do echo "${c:0:9} $t $n"; done; done; done; } | xargs --process-slot-var=SLOT -P 8 -L1 bash -c 'one $0 $1 $2' | sort | uniq -c
echo "== end"
