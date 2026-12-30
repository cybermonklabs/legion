#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}"; W=$(mktemp -d)
(cd packages/daemon && go build -o $W/nats-server github.com/nats-io/nats-server/v2 ); export TESTNATS_SERVER_2_15_4=$W/nats-server; (cd packages/envoy && go build -o $W/natsimage ./internal/testnats/cmd/natsimage) && export LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage
cd packages/daemon; echo "== vet"; go vet ./internal/intake ./internal/record ./internal/daemon ./internal/workflow 2>&1 | grep -vE '^#|downloading' | head -20; echo "exit ${PIPESTATUS[0]}"
f() { grep -v 'source caller=' | grep -aE '^\s*--- FAIL|^(ok|FAIL|panic)|_test\.go:[0-9]+: |cannot use|undefined' | cut -c1-300 | head -40; }
T='^TestAWakeOfASessionTheDaemonDoesNotKnowWaitsForNoProjectBarrier$'
echo "== daemon test, 5 times"; go test -vet=off -count=5 -timeout 900s ./internal/daemon -run "$T" 2>&1 | f
echo "== intake record workflow"; go test -vet=off -count=1 -timeout 1500s ./internal/intake ./internal/workflow 2>&1 | f; go test -vet=off -count=1 -timeout 900s ./internal/record -run 'Intake|GiveUp|Discard|EventEnds' 2>&1 | f
echo "== control: the session question is not wired"; sed -i '/spec.KnowsSession = w.engine.KnowsSession/d' internal/daemon/workflow_lifecycle.go; grep -c KnowsSession internal/daemon/workflow_lifecycle.go; go test -vet=off -count=1 -timeout 420s ./internal/daemon -run "$T" 2>&1 | f
git checkout -q internal/daemon/workflow_lifecycle.go
echo "== control: the discard is not read where a wake is applied"; python3 - <<'P'
p='internal/intake/copies.go'; s=open(p).read(); a='	return discarded, err\n'; assert s.count(a)==1; open(p,'w').write(s.replace(a,'	_ = discarded\n	return 0, err\n'))
P
go test -vet=off -count=1 -timeout 420s ./internal/intake -run '^(TestADiscardWhileACopyWaitsForTheBarrierHoldsThatCopy|TestAReplayAfterTheOtherCopyWasDiscarded|TestADiscardedWakeStaysDiscarded)$' 2>&1 | f; git checkout -q internal/intake/copies.go; echo "== end"
