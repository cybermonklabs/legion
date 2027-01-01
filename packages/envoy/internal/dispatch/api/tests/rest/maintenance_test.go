//go:build testhooks

package rest_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/usecases"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/facts"
)

func TestTheMaintenanceLoopSweepsOncePerPeriodAcrossTwoRunners(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	second := storetest.SecondProcess(t, database)
	const keySweep = "delete from request_keys"
	var recorders [2]storetest.StatementRecorder
	start := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	timing := maintenanceTickClock{Fake: clocktest.New(start), deadlines: clocktest.New(start)}
	ticks := timing.Fake
	for i, process := range []*store.Store{database, second} {
		pool := storetest.Traced(t, process.Pool, &recorders[i], nil)
		leases := apitest.SweepLeases(t, process)
		apitest.RunSweep(t, func(ctx context.Context) {
			usecases.RunMaintenanceSweepOnForTest(ctx, timing, pool, usecases.MaintenanceSweepInterval, leases)
		})
	}

	const periods = 6
	for period := 1; period <= periods; period++ {
		due := start.Add(time.Duration(period) * usecases.MaintenanceSweepInterval)
		ticks.AwaitArmedCountAt(t, fmt.Sprintf("both runners' ticks of period %d", period), due, 2)
		ticks.Set(due)
		ticks.AwaitArmedCountAt(t, fmt.Sprintf("both runners' ticks after period %d", period), due.Add(usecases.MaintenanceSweepInterval), 2)
		sweeps := countStatements(recorders[0].Statements(), keySweep) + countStatements(recorders[1].Statements(), keySweep)
		if sweeps != period {
			t.Fatalf("%d sweeps across the two runners after %d periods; want %d", sweeps, period, period)
		}
	}
}

type maintenanceTickClock struct {
	*clocktest.Fake
	deadlines *clocktest.Fake
}

func (c maintenanceTickClock) WithDeadline(ctx context.Context, at time.Time) (context.Context, context.CancelFunc) {
	return c.deadlines.WithDeadline(ctx, at)
}

func TestAMaintenancePassStartsNoSweepStatementAfterItsCutoff(t *testing.T) {
	t.Parallel()
	for _, after := range []string{"delete from request_keys", "delete from request_invocation_steps", "delete from request_invocations", "delete from dpop_proofs", "from going_requests r", "delete from going_requests"} {
		t.Run(after, func(t *testing.T) {
			t.Parallel()
			_, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
			rig := testserver.SweepRig{T: t, Database: database}
			rig.Exec(apitest.SeedExpiredSweepKeys, 1)
			rig.Exec(`insert into dpop_proofs values ('gone', 'https://dispatch.test/', now() - interval '1 hour')`)
			facts.Exec(t, database.Pool, `insert into going_requests (author, project, words, ends_at)
				values ('{"kind":"user","id":"alice"}', 'OPEN', 'answer this', now() - interval '1 second')`)
			facts.Exec(t, database.Pool, seedGoingRunsPastTheHour, 1)
			record := apitest.SeedSearchRecords(t, database, apitest.SeededSearchRecord{CallerID: "alice"})[0]
			apitest.AgeSearchRecord(t, database, record, "91 days")
			ticks := clocktest.New(time.Now())
			var crossed atomic.Bool
			var late []string
			trace := &apitest.SweepQueryTrace{
				Match: func(_ context.Context, sql string) bool {
					return strings.HasPrefix(sql, "delete from ") || strings.HasPrefix(sql, "with doomed as (") || strings.Contains(sql, "from going_requests r") ||
						strings.HasPrefix(sql, "insert into going_events")
				},
				Start: func(sql string) {
					if crossed.Load() {
						late = append(late, sql)
					}
				},
				End: func(sql string, data pgx.TraceQueryEndData) {
					if strings.Contains(sql, after) && data.Err == nil && crossed.CompareAndSwap(false, true) {
						ticks.Advance(usecases.MaintenanceSweepInterval)
					}
				},
			}
			testserver.OneTickOfMaintenance(t, ticks, storetest.Traced(t, database.Pool, trace, nil), apitest.SweepLeases(t, database))
			if !crossed.Load() || len(late) != 0 {
				t.Errorf("cutoff crossed=%t; statements started after it: %v", crossed.Load(), late)
			}
			if left := testserver.SearchRecordsLeft(t, database); len(left) != 1 || left[0] != record {
				t.Errorf("search records after the cutoff: %v, want [%s]", left, record)
			}
		})
	}
}

func TestAFullRepeatQueueLeavesEveryOtherSweepItsTime(t *testing.T) {
	t.Parallel()
	_, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	rig := testserver.SweepRig{T: t, Database: database}
	records := apitest.SeedSearchRecords(t, database, apitest.SeededSearchRecord{CallerID: "alice"}, apitest.SeededSearchRecord{CallerID: "alice"})
	apitest.AgeSearchRecord(t, database, records[0], "91 days")
	rig.Exec(`insert into embeddings_write_counts (class, n, at) values ('insert', 7, now() - interval '36 days')`)
	rig.Exec(`insert into meaning_vectors (project_key, kind, id, owner_id, model, embedding)
		values ('GONE', 'document_block', 'gone#b1', 'gone', 'test', array_fill(0.01::real, array[1536])::halfvec(1536))`)
	rig.Exec(`delete from meaning_vectors_repeat_queue`)
	const queued, perPass = 150, 3
	rig.Exec(`insert into meaning_vectors_repeat_queue (kind, owner_id)
		select 'document_block', gen_random_uuid()::text from generate_series(1, $1)`, queued)
	ticks := clocktest.New(time.Now())
	marked := 0
	trace := &apitest.SweepQueryTrace{
		Match: func(_ context.Context, sql string) bool {
			return strings.HasPrefix(sql, "delete from public.meaning_vectors_repeat_queue ")
		},
		End: func(string, pgx.TraceQueryEndData) {
			marked++
			ticks.Advance(usecases.MaintenanceSweepInterval / perPass)
		},
	}
	pass, stop := core.WithSweepCutoffForTest(t.Context(), ticks, usecases.MaintenanceSweepInterval)
	defer stop()
	usecases.MaintenancePassForTest(pass, storetest.Traced(t, database.Pool, trace, nil))
	if left := rig.Count(`select count(*) from meaning_vectors_repeat_queue where owner_id <> 'gone'`); marked != perPass || pass.Err() == nil || left < queued-perPass {
		t.Fatalf("control: the pass marked %d owners, ended with %v and left %d queued; want %d, its cutoff, and a queue still full",
			marked, pass.Err(), left, perPass)
	}
	if left := testserver.SearchRecordsLeft(t, database); !slices.Equal(left, records[1:]) {
		t.Errorf("the pass left the search records %v, want the one of today alone, %s", left, records[1])
	}
	if left := rig.Count(`select count(*) from meaning_vectors`); left != 0 {
		t.Errorf("the pass left %d stale meaning vector copies, want none", left)
	}
	if left := rig.Count(`select count(*) from embeddings_write_counts`); left != 0 {
		t.Errorf("the pass left %d write counts of 36 days ago, want none", left)
	}
}

//nolint:paralleltest // it swaps the default logger (apitest.CaptureLog, logtest.SetDefault).
func TestEachSweepThatTheEndOfItsPassCutsOffIsNamedInTheLogOnce(t *testing.T) {
	for _, test := range []struct {
		name     string
		shutdown bool
		want     []string
	}{
		{name: "the end of the pass", want: []string{
			"idempotency keys", "invocations", "DPoP proofs", "issue continuations", "going requests",
			"command-bar run recovery", "command-bar run retention", "meaning vector owner repair",
			"stale meaning vector copies", "search records", "embeddings write counts", "unlisted recipients",
			"meaning vector repeats",
		}},
		{name: "a shutdown", shutdown: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
			rig := testserver.SweepRig{T: t, Database: database}
			rig.Exec(apitest.SeedExpiredSweepKeys, core.MaintenanceSweepBatchForTest+1)
			ticks := clocktest.New(time.Now())
			process, shutDown := context.WithCancel(t.Context())
			defer shutDown()
			pass, stop := core.WithSweepCutoffForTest(process, ticks, usecases.MaintenanceSweepInterval)
			defer stop()
			trace := &apitest.SweepQueryTrace{
				Match: func(_ context.Context, sql string) bool { return strings.HasPrefix(sql, "delete from request_keys ") },
				End: func(string, pgx.TraceQueryEndData) {
					if test.shutdown {
						shutDown()
					} else {
						ticks.Advance(usecases.MaintenanceSweepInterval)
					}
				},
			}
			logged := apitest.CaptureLog(t)
			usecases.MaintenancePassForTest(pass, storetest.Traced(t, database.Pool, trace, nil))
			if left := rig.Count(`select count(*) from request_keys`); left != 1 {
				t.Fatalf("control: the pass left %d expired keys, want the 1 behind the batch it ended in", left)
			}
			if named := apitest.SweepsCutOff(t, logged); !slices.Equal(named, test.want) {
				t.Errorf("the log names the cut-off sweeps %q, want %q", named, test.want)
			}
			if strings.Contains(logged.String(), " failed") {
				t.Errorf("the pass logged a stop as a failure:\n%s", logged)
			}
		})
	}
}

//nolint:paralleltest // it swaps the default logger (apitest.CaptureLog, logtest.SetDefault).
func TestAnOwnerRepairWithTooLittleOfItsPassLeftIsNamedInTheLog(t *testing.T) {
	_, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	pass, stop := context.WithTimeout(t.Context(), 4*time.Second)
	defer stop()
	logged := apitest.CaptureLog(t)
	usecases.MaintenancePassForTest(pass, database.Pool)
	if named := apitest.SweepsCutOff(t, logged); !slices.Contains(named, "meaning vector owner repair") {
		t.Errorf("a pass that began 4 s before its end names the cut-off sweeps %q, want the owner repair among them:\n%s", named, logged)
	}
}

func TestEachSweepDeletesAtMostOneThousandRowsAStatement(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ table, seed string }{
		{"request_keys", apitest.SeedExpiredSweepKeys},
		{"dpop_proofs", `insert into dpop_proofs
			select n::text, 'https://dispatch.test/', now() - interval '1 hour' from generate_series(1, $1) n`},
		{"event_recipients", `with published as (
				insert into events (type, actor, payload, notify, created_at, seq)
				select 'issue.updated', '{"kind":"session","id":"session-writer"}', '{}', false, now() - interval '2 days', 0
				from generate_series(1, $1)
				returning id, created_at
			), published_delivery as (
				insert into event_delivery_state (id, published_at) select id, created_at from published
			) insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
			select id, 'session', 'session-reader', 'route', 1, false, true, created_at from published`},
		{"request_invocations", `insert into request_invocations (login, invocation_id, generation, digest, created_at)
			select 'alice', 'call-' || n, gen_random_uuid(), repeat('a', 64), now() - interval '25 hours' from generate_series(1, $1) n`},
		{"request_invocation_steps", apitest.SeedExpiredInvocationSteps},
	} {
		t.Run(test.table, func(t *testing.T) {
			t.Parallel()
			_, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
			rig := testserver.SweepRig{T: t, Database: database}
			rig.Exec(test.seed, 2500)
			ticks := clocktest.New(time.Now())
			var batches []int64
			trace := &apitest.SweepQueryTrace{
				Match: func(_ context.Context, sql string) bool { return strings.Contains(sql, "delete from "+test.table+" ") },
				End: func(_ string, data pgx.TraceQueryEndData) {
					deleted := data.CommandTag.RowsAffected()
					if deleted == 0 {
						return
					}
					batches = append(batches, deleted)
					if len(batches) == 1 {
						ticks.Advance(usecases.MaintenanceSweepInterval)
					}
				},
			}
			pool := storetest.Traced(t, database.Pool, trace, nil)
			testserver.OneTickOfMaintenance(t, ticks, pool, apitest.SweepLeases(t, database))
			if len(batches) != 1 || batches[0] != 1000 {
				t.Errorf("rows deleted per statement in the stopped pass: %v, want [1000]", batches)
			}
			if left := rig.Count("select count(*) from " + test.table); left != 1500 {
				t.Errorf("rows left in the database after the cutoff: %d, want 1500", left)
			}
			usecases.MaintenancePassForTest(context.Background(), pool)
			if len(batches) != 3 || batches[1] != 1000 || batches[2] != 500 {
				t.Errorf("rows deleted per statement across both passes: %v, want [1000 1000 500]", batches)
			}
			if left := rig.Count("select count(*) from " + test.table); left != 0 {
				t.Errorf("rows left after the next pass: %d, want 0", left)
			}
		})
	}
}

const seedGoingRunsPastTheHour = `
	with made as (
		insert into going_requests (author, project, words, created_at, ends_at)
		select '{"kind":"user","id":"alice"}', 'OPEN', 'answer this',
		       now() - interval '2 days', now() - interval '2 days'
		from generate_series(1, $1) returning id
	) insert into going_events (request_id, sequence, name, data) select id, 1, 'end', '{}' from made`

func TestTheGoingSweepRemovesOneRunAStatementAndAtMostABatchAPass(t *testing.T) {
	t.Parallel()
	_, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	rig := testserver.SweepRig{T: t, Database: database}
	const backlog = going.GoingGoneBatchForTest + 50
	facts.Exec(t, database.Pool, seedGoingRunsPastTheHour, backlog)
	var batches []int64
	trace := &apitest.SweepQueryTrace{
		Match: func(_ context.Context, sql string) bool { return strings.HasPrefix(sql, "delete from going_requests ") },
		End: func(_ string, data pgx.TraceQueryEndData) {
			batches = append(batches, data.CommandTag.RowsAffected())
		},
	}
	usecases.MaintenancePassForTest(context.Background(), storetest.Traced(t, database.Pool, trace, nil))
	if len(batches) != going.GoingGoneBatchForTest {
		t.Errorf("the pass ran %d deletes of going_requests, want %d, one a run of its batch", len(batches), going.GoingGoneBatchForTest)
	}
	for index, rows := range batches {
		if rows != 1 {
			t.Errorf("delete %d of going_requests removed %d rows, want the 1 of its run", index+1, rows)
		}
	}
	if left := rig.Count("select count(*) from going_requests"); left != backlog-going.GoingGoneBatchForTest {
		t.Errorf("runs left after one pass: %d, want %d", left, backlog-going.GoingGoneBatchForTest)
	}
}
