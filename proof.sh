#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}"; W=$(mktemp -d)
(cd packages/daemon && go build -o $W/nats-server github.com/nats-io/nats-server/v2 ); export TESTNATS_SERVER_2_15_4=$W/nats-server; (cd packages/envoy && go build -o $W/natsimage ./internal/testnats/cmd/natsimage) && export LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage
MAIN=eb6887722499639ba1970815b10a1d112ad97f96; X=${TMPDIR}/l10; mkdir -p $X
v() { echo "== vet $1 $2 $3"; (cd "$1" && go vet $2 $3 2>&1) | grep -vE '^#|downloading' | cut -c1-260 | head -30; echo "exit ${PIPESTATUS[0]}"; }
v packages/daemon "" "./..."; v packages/daemon "-tags e2e" "./..."; v packages/envoy "" "./..."; v packages/envoy "-tags testhooks" "./..."; v packages/envoy/infra "" "./..."; v tools "" "./..."
t() { side=$1 dir=$2 pkg=$3; shift 3; F=$X/$side.$(echo $pkg | tr '/' '_').txt; (cd "$dir" && go test -vet=off -count=1 -timeout 1500s -v "$@" $pkg > $F 2>&1); echo "PKG $side $pkg exit $? pass $(grep -acE '^--- PASS' $F) fail $(grep -acE '^--- FAIL' $F) skip $(grep -acE '^--- SKIP' $F)"
 comm -23 <(grep -aoE '^=== RUN +Test[A-Za-z0-9_]+$' $F | awk '{print $3}' | sort -u) <(grep -aoE '^--- (PASS|FAIL|SKIP): Test[A-Za-z0-9_]+' $F | awk '{print $3}' | sort -u) | sed "s/^/   NO LINE $side $pkg /"
 grep -aE '^--- FAIL' $F | sed "s/^/   $side $pkg /" | cut -c1-200; [ "$side" = head ] && grep -aE '^\s+[a-z_]+_test\.go:[0-9]+: ' $F | grep -aiE 'want|got|unexpected|timed out' | head -4 | cut -c1-240; true; }
echo "== daemon tests of the changed files"
R=$(grep -hoE '^func Test[A-Za-z0-9_]+' packages/daemon/internal/daemon/nats_permissions_test.go packages/daemon/internal/daemon/wake_report_test.go | sed 's/func //' | paste -sd'|')
t head packages/daemon ./internal/daemon -run "^($R|TestTheWorkflowConnectsThroughTheAuthServiceByItsServiceToken|TestABootedDaemonTakesTheScopedIntakeAcrossAReconnect|TestEachFreshGenerationsConnectionIsWatchedForItsReconnect)\$"
echo "== packages"; for p in intake workflow record config natsauth; do t head packages/daemon ./internal/$p; done
for p in ./natsgrant ./consumernames ./natslevel ./internal/cipher/natscallout; do t head packages/envoy $p; done; for p in ./core ./gcp; do t head packages/envoy/infra $p; done
D=$(mktemp -d); git fetch -q --depth 1 https://github.com/cybermonklabs/legion.git $MAIN && git archive $MAIN | tar -x -C $D || echo "no main tree"
echo "== main"; t main $D/packages/daemon ./internal/record; diff <(grep -aE '^--- FAIL' $X/head.*record.txt | awk '{print $3}' | sort) <(grep -aE '^--- FAIL' $X/main.*record.txt | awk '{print $3}' | sort) && echo "record: the same tests fail on both sides"
echo "== end"
