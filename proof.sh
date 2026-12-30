#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}"; W=$(mktemp -d)
(cd packages/daemon && go build -o $W/nats-server github.com/nats-io/nats-server/v2 ); export TESTNATS_SERVER_2_15_4=$W/nats-server
cd packages/daemon; sed -i '/spec.KnowsSession = w.engine.KnowsSession/d' internal/daemon/workflow_lifecycle.go
python3 - <<'P'
p='internal/daemon/wake_report_test.go'; s=open(p).read()
a='''		return wakeAcked(testwait.Context(t), r.js, r.cfg.Project, sequence)
	})
}
'''
assert s.count(a)==1
s=s.replace(a,'''		return wakeAcked(testwait.Context(t), r.js, r.cfg.Project, sequence)
	})
	var held int
	err = r.st.Pool().QueryRow(t.Context(), "select count(*) from pg_locks where locktype = 'advisory' and granted and mode = 'ExclusiveLock'").Scan(&held)
	t.Logf("DBG exclusive advisory locks held at the ack: %d, %v", held, err)
	t.Logf("DBG holder: %v", holder.QueryRow(t.Context(), "select 1").Scan(&held))
	t.Log("DBG logs\\n" + r.logs.String())
	t.Fail()
}
'''); open(p,'w').write(s)
P
grep -n 'logs' internal/daemon/readback_bus_rig_test.go | head -4
echo "== debug"; go test -vet=off -count=1 -timeout 420s ./internal/daemon -run '^TestAWakeOfASessionTheDaemonDoesNotKnowWaitsForNoProjectBarrier$' -v 2>&1 | grep -aE 'DBG|undefined|wake|intake|barrier|lock|--- |level=(WARN|ERROR)' | cut -c1-420 | tail -60; echo "== end"
