#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" GOFLAGS=-mod=readonly
W=$(mktemp -d)
(cd packages/daemon && go build -o $W/nats-server github.com/nats-io/nats-server/v2 ); export TESTNATS_SERVER_2_15_4=$W/nats-server; (cd packages/envoy && go build -o $W/natsimage ./internal/testnats/cmd/natsimage) && export LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage
# compares named daemon tests between K's base and K: NAMES, TRIES
B=d049be96c1ace6b59e310960da7f9a65db94f540; K=086a27494f87121fba56f8eac1e07589aa784d2b; TRIES=60
export GOFLAGS=-mod=readonly
for i in $(seq 0 7); do mkdir -p $W/js$i; $W/nats-server -js -a 127.0.0.1 -p $((4300+i)) -m $((8300+i)) -sd $W/js$i > $W/nats$i.log 2>&1 & done
for s in base k; do c=$B; [ $s = k ] && c=$K; D=$W/tree-$s; mkdir -p $D; git fetch -q --depth 1 https://github.com/cybermonklabs/legion.git $c && git archive $c | tar -x -C $D || { echo "NOTREE $s"; exit 7; }; (cd $D/packages/daemon && go test -race -c -o $W/$s ./internal/daemon) || { echo "NOBUILD $s"; exit 9; }; done
echo "== built"
one() { cd $W/tree-$1/packages/daemon/internal/daemon; i=${SLOT:-0}; export LEGION_TEST_NATS_URL=nats://127.0.0.1:$((4300+i)) LEGION_TEST_NATS_MONITOR_URL=http://127.0.0.1:$((8300+i)); timeout 300 $W/$1 -test.run "^$2\$" -test.timeout 280s -test.v > $W/o.$1.$2.$3 2>&1; r=$?; echo "CMP $2 $1 try $3 exit $r $(grep -aE '^\s*[a-z_0-9]+_test\.go:[0-9]+: ' $W/o.$1.$2.$3 | grep -vE 'healthz|testnats: waiting' | head -1 | cut -c1-230)"; { [ $r = 0 ] && [ $3 -gt 2 ]; } || { [ $r != 0 ] && [ $(ls $W/kept.$1.* 2>/dev/null | wc -l) -ge 3 ]; } || cp $W/o.$1.$2.$3 $W/kept.$1.$r.$3; rm -f $W/o.$1.$2.$3; }
export -f one; export W
{ for t in TestADaemonRestartMakesNoGitHubCallsBeyondItsCount; do for n in $(seq $TRIES); do echo "base $t $n"; echo "k $t $n"; done; done; } | xargs --process-slot-var=SLOT -P 8 -L1 bash -c 'one $0 $1 $2'
for f in $W/kept.*; do echo "== log $(basename $f)"; grep -vE "^\s*$" $f | cut -c1-500 | tail -260; echo "== logend"; done; echo "== end"
