#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" GOFLAGS=-mod=readonly
W=$(mktemp -d)
(cd packages/daemon && go build -o $W/nats-server github.com/nats-io/nats-server/v2 ); export TESTNATS_SERVER_2_15_4=$W/nats-server; (cd packages/envoy && go build -o $W/natsimage ./internal/testnats/cmd/natsimage) && export LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage
f() { grep -aE '^\s*--- (FAIL|PASS)|^(ok|FAIL|panic)|_test\.go:[0-9]+: |cannot use|undefined' | cut -c1-330 | sort | uniq -c | sort -rn | head -${1:-14}; }
cd packages/daemon
echo "== vet"; go vet ./... ; echo "exit $?"; go vet -tags e2e ./internal/daemon ./internal/intake; echo "exit $?"
echo "== the restored test, 20 times"; go test -race -vet=off -count=20 -timeout 900s ./internal/daemon -run '^TestASupersededCatchUpWhoseSendFailedHandsOverWhatItNamed$' -v 2>&1 | f
echo "== mutant: a superseded catch-up hands nothing over"
python3 - <<'P'
p='internal/daemon/outbox.go'; s=open(p).read(); a='if payload.CatchUp.Kept != nil {\n\t\t\t\t_, told := payload.Published(row.ID)'; assert s.count(a)==1
open(p,'w').write(s.replace(a,'if false && payload.CatchUp.Kept != nil {\n\t\t\t\t_, told := payload.Published(row.ID)'))
P
go test -vet=off -count=3 -timeout 600s ./internal/daemon -run '^TestASupersededCatchUpWhoseSendFailedHandsOverWhatItNamed$' 2>&1 | f; git checkout -q -- internal/daemon/outbox.go
echo "== what covers the hand-over without it"; go test -vet=off -count=1 -timeout 900s ./internal/daemon -run '^(TestARecopiedNoticeStartsAtItsAttemptsKey|TestACatchUp.*|TestTheDaemonEndsAnExpiredOrARefusedNotice)$' 2>&1 | f 30
echo "== intake"; go test -race -vet=off -count=1 -timeout 1500s ./internal/intake 2>&1 | f 20
echo "== boot over a held fixed name: the message"; go test -vet=off -count=1 ./internal/intake -run 'Convert|Replace|Stream|Checkpoint' -v 2>&1 | grep -aE 'does not start until|has a command that' | grep -oE '"error":"[^"]*"' | sort -u | cut -c1-600 | head -6
echo "== end"
