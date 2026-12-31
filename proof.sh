#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" GOFLAGS=-mod=readonly
W=$(mktemp -d)
(cd packages/daemon && go build -o $W/nats-server github.com/nats-io/nats-server/v2 ); export TESTNATS_SERVER_2_15_4=$W/nats-server; (cd packages/envoy && go build -o $W/natsimage ./internal/testnats/cmd/natsimage) && export LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage
# compares named daemon tests between K's base and K: NAMES, TRIES
export GOFLAGS=-mod=readonly
for i in $(seq 0 7); do mkdir -p $W/js$i; $W/nats-server -js -a 127.0.0.1 -p $((4300+i)) -m $((8300+i)) -sd $W/js$i > $W/nats$i.log 2>&1 & done
CS=" 77562df47d3d6e505590e8c01e60311ddacd43a1 fcea5dfccc50f3f15ab4c7782707e7fa2077ff0c ea6bee48b68b7577d151e8cb8f807af80e6618e1 e41ba50a5599577a11c818ee3e44120612819892 91515c1d3ed10ceb2c7858ba90ec8611348c8244 ea3f139248fb885a3f54d30ee945e9381089fb6b 3c3ca369c4f57fec5530b881c38edede8c4a0304 da42f4f9896da0ad2757c7407c0168e6f7adb7e7"
cd $PWD
for c in $CS; do D=$W/t-${c:0:9}; mkdir -p $D; (git fetch -q --depth 1 https://github.com/cybermonklabs/legion.git $c && git archive $c | tar -x -C $D) || { echo "NOTREE $c"; continue; }; (cd $D/packages/daemon && go test -c -vet=off -o $W/b-${c:0:9} ./internal/daemon) || echo "NOBUILD $c"; done
echo "== built"
one() { cd $W/t-$1/packages/daemon/internal/daemon || exit; i=${SLOT:-0}; export LEGION_TEST_NATS_URL=nats://127.0.0.1:$((4300+i)) LEGION_TEST_NATS_MONITOR_URL=http://127.0.0.1:$((8300+i)); timeout 200 $W/b-$1 -test.run "^$2\$" -test.timeout 180s > $W/o.$1.$2.$3 2>&1; echo "BIS $1 $2 exit $?"; rm -f $W/o.$1.$2.$3; }
export -f one; export W
{ for c in $CS; do for t in TestNoticeMatrixDelayedNotice TestNoticeMatrixMissedNotice; do for n in 1 2 3; do echo "${c:0:9} $t $n"; done; done; done; } | xargs --process-slot-var=SLOT -P 8 -L1 bash -c 'one $0 $1 $2' | sort | uniq -c
echo "== end"
