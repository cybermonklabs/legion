#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" GOFLAGS=-mod=readonly
W=$(mktemp -d)
(cd packages/daemon && go build -o $W/nats-server github.com/nats-io/nats-server/v2 ); export TESTNATS_SERVER_2_15_4=$W/nats-server; (cd packages/envoy && go build -o $W/natsimage ./internal/testnats/cmd/natsimage) && export LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage
for i in $(seq 0 7); do mkdir -p $W/js$i; $W/nats-server -js -a 127.0.0.1 -p $((4300+i)) -m $((8300+i)) -sd $W/js$i > $W/nats$i.log 2>&1 & done
cd packages/daemon
python3 - <<'P'
p='internal/daemon/task_reconcile.go'; s=open(p).read()
a='func (q *taskIssueQueue) readRoster(ctx context.Context) error {\n'; assert s.count(a)==1
s=s.replace(a,a+'''	q.mu.Lock()
	later := q.bootPass == 0
	q.mu.Unlock()
	if later {
		_, _ = store.ReadOnly(ctx, q.work.pool, "planted", func(context.Context, pgx.Tx) (bool, error) {
			time.Sleep(300 * time.Millisecond)
			return true, nil
		})
	}
''')
a='		pass.offered.Wait()\n'; assert s.count(a)==1
s=s.replace(a,a+'		q.requestRoster()\n		time.Sleep(100 * time.Millisecond)\n')
open(p,'w').write(s)
fix='		ctx := pg.Worker(ctx, pg.ClassSupervise)\n'; assert s.count(fix)==1
open(p+'.old','w').write(s.replace(fix,''))
P
go test -race -vet=off -c -o $W/new ./internal/daemon || exit 9
mv internal/daemon/task_reconcile.go.old internal/daemon/task_reconcile.go; go test -race -vet=off -c -o $W/old ./internal/daemon || exit 9
echo "== built"; cd internal/daemon
one() { i=${SLOT:-0}; export LEGION_TEST_NATS_URL=nats://127.0.0.1:$((4300+i)) LEGION_TEST_NATS_MONITOR_URL=http://127.0.0.1:$((8300+i)); timeout 120 $W/$1 -test.run "^$2\$" -test.timeout 100s -test.v > $W/o.$1.$2.$3 2>&1; r=$?; echo "TRY $1 $2 exit $r"; [ $r = 0 ] || { grep -aE 'could not mark the end|_test\.go:[0-9]+: ' $W/o.$1.$2.$3 | grep -v healthz | cut -c1-330 | head -3 | sed "s/^/WHY $1 /"; }; rm -f $W/o.$1.$2.$3; }
export -f one; export W
{ for n in 1 2 3 4 5 6; do echo "old TestADaemonRestartMakesNoGitHubCallsBeyondItsCount $n"; echo "new TestADaemonRestartMakesNoGitHubCallsBeyondItsCount $n"; done; } | xargs --process-slot-var=SLOT -P 6 -L1 bash -c 'one $0 $1 $2' > $W/tries; grep -a '^TRY' $W/tries | sort | uniq -c; grep -a '^WHY' $W/tries | cut -c1-330 | sort | head -8
echo "== end"
