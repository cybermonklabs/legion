//go:build testhooks

package store

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/clock/clocktest"

	"github.com/sjawhar/envoy/internal/testwait"
)

func openSessionTuplesStoreWithDeadlockTimeout(t *testing.T, timeout string) *Store {
	t.Helper()
	database, _ := withSessionTuples(t, openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["deadlock_timeout"] = timeout
	}))
	return database
}

type sessionStepResult struct {
	state SessionTuplesState
	err   error
}

func startSessionTupleStep(t *testing.T, database *Store, session string, ctx context.Context) (<-chan sessionStepResult, uint32) {
	t.Helper()
	one, pid := singleConnection(t, database)
	ctx, cancel := context.WithCancel(ctx)
	answered := make(chan sessionStepResult, 1)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		state, err := one.StepSessionTuples(ctx, session)
		answered <- sessionStepResult{state, err}
	}()
	t.Cleanup(func() {
		cancel()
		testwait.ReceiveInCleanup(t, "the session tuple step to stop", ended)
	})
	return answered, pid
}

const sessionTupleInsertIn = `insert into graph_tuples(from_kind,from_id,kind,to_kind,to_id,at,who,source_event)
	values('person','carol','mentions','session',$1,now(),'{"kind":"user","id":"carol"}',0)`

const sessionTupleInsertOut = `insert into graph_tuples(from_kind,from_id,kind,to_kind,to_id,at,who,source_event)
	values('session',$1,'mentions','person','carol',now(),'{"kind":"user","id":"carol"}',0)`

const sessionTuplePlaceFirst = `insert into agent_sessions(id, person, project_key, placed_by_broker, target_project_keys)
	values($1,'carol','ALPHA',true,'{ALPHA}')`

func TestSessionTuplesProof06ConcurrentInsertBothOrders(t *testing.T) {
	t.Parallel()
	phase := storeCasePhases(t)
	var subtestsReady time.Time
	for _, existing := range []string{"row", "absent", "node"} {
		for _, first := range []string{"tuple", "session"} {
			for _, count := range []int{0, 201} {
				t.Run(fmt.Sprintf("%s/%s/%d", existing, first, count), func(t *testing.T) {
					t.Parallel()
					storeCasePhaseDuration(t, "wait-for-parallel-slot", time.Since(subtestsReady))
					phase := storeCasePhases(t)
					database, _ := openSessionTuplesStore(t)
					phase("open-store-and-install-tuple-fixture")
					ctx := testwait.Context(t)
					session := "concurrent"
					if existing == "row" {
						changeRow(t, database, `insert into agent_sessions(id,person) values($1,'carol')`, session)
					}
					if existing == "node" {
						sessionTupleNode(t, database, "session", session)
					}
					sessionTupleSeed(t, database, session, count, 0, 0)
					phase("seed-session-node-and-tuples")
					insert := sessionTupleInsertIn
					if existing == "node" {
						insert = sessionTupleInsertOut
					}
					place := sessionTuplePlaceFirst
					if existing == "row" {
						place = `update agent_sessions set project_key='ALPHA' where id=$1`
					}
					firstTx, firstPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
					secondTx, secondPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
					firstSQL, secondSQL := insert, place
					if first == "session" {
						firstSQL, secondSQL = place, insert
					}
					if _, err := firstTx.Exec(ctx, firstSQL, session); err != nil {
						t.Fatal(err)
					}
					phase("open-transactions-and-write-first")
					written := startRowSecurityStatement(t, ctx, secondTx, secondSQL, session)
					if err, early := awaitBlockedBy(t, database, firstPID, secondPID, written); early {
						t.Fatalf("second write did not wait for %s: %v", first, err)
					}
					phase("observe-second-write-blocked")
					if err := firstTx.Commit(ctx); err != nil {
						t.Fatal(err)
					}
					if err := testwait.Receive(t, "the concurrent insert or session change", written); err != nil {
						t.Fatal(err)
					}
					if err := secondTx.Commit(ctx); err != nil {
						t.Fatal(err)
					}
					phase("release-first-and-commit-second")
					drainSessionTupleTest(t, database, session, 31)
					requireSessionTupleProject(t, database, session, "ALPHA")
					phase("drain-and-check-session-tuples")
				})
			}
		}
	}
	subtestsReady = time.Now()
	phase("register-subtests")
}

func TestSessionTuplesProof06InsertWaitsForFirstUseThenHoldsOnlyNode(t *testing.T) {
	for _, count := range []int{0, 201} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			database, _ := openSessionTuplesStore(t)
			ctx := testwait.Context(t)
			sessionTupleNode(t, database, "session", "node-only")
			sessionTupleSeed(t, database, "node-only", count, 0, 0)
			use, usePID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			if _, err := use.Exec(ctx, `insert into agent_sessions(id,person) values('node-only','carol')`); err != nil {
				t.Fatal(err)
			}
			tuple, tuplePID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			inserted := startRowSecurityStatement(t, ctx, tuple, sessionTupleInsertOut, "node-only")
			if err, early := awaitBlockedBy(t, database, usePID, tuplePID, inserted); early {
				t.Fatalf("tuple did not wait for first use: %v", err)
			}
			if err := use.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the tuple after first use", inserted); err != nil {
				t.Fatal(err)
			}
			change, changePID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			changed := startRowSecurityStatement(t, ctx, change, `update agent_sessions set project_key='ALPHA' where id='node-only'`)
			if err, early := awaitBlockedBy(t, database, tuplePID, changePID, changed); early {
				t.Fatalf("placement did not wait at the node: %v", err)
			}
			if err := tuple.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "placement after the node-only insert", changed); err != nil {
				t.Fatal(err)
			}
			if err := change.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			drainSessionTupleTest(t, database, "node-only", 31)
			requireSessionTupleProject(t, database, "node-only", "ALPHA")
		})
	}
}

func TestSessionTuplesProof05ChangeWaitsForFinalDeletingStep(t *testing.T) {
	database := openSessionTuplesStoreWithDeadlockTimeout(t, "1min")
	ctx := testwait.Context(t)
	sessionTupleSeed(t, database, "final-step", 201, 0, 0)
	changeRow(t, database, `insert into agent_sessions(id,person) values('final-step','carol')`)
	drain := WithSessionStepRowsForTest(ctx, 37)
	for done := int64(0); done < 201; {
		state, err := database.StepSessionTuples(drain, "final-step")
		if err != nil {
			t.Fatal(err)
		}
		if !state.Marked || state.Updated == 0 {
			t.Fatalf("setup ended before the final deleting step: %+v", state)
		}
		done = state.Done
	}
	gate, gatePID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock(99301)`); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `create function session_mark_delete_gate() returns trigger language plpgsql as $$ begin perform pg_advisory_xact_lock(99301); return old; end $$;
		create trigger session_mark_delete_gate before delete on session_tuple_marks for each row execute function session_mark_delete_gate()`)
	step, stepPID := startSessionTupleStep(t, database, "final-step", ctx)
	if answer, early := awaitBlockedBy(t, database, gatePID, stepPID, step); early {
		t.Fatalf("final step did not stop in its deletion: %+v", answer)
	}
	change, changePID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	changed := startRowSecurityStatement(t, ctx, change, `update agent_sessions set project_key='ALPHA' where id='final-step'`)
	if err, early := awaitBlockedBy(t, database, stepPID, changePID, changed); early {
		t.Fatalf("change did not wait on final step: %v", err)
	}
	if err := gate.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if result := testwait.Receive(t, "the final deleting step", step); result.err != nil || result.state.Marked {
		t.Fatalf("final step: %+v", result)
	}
	if err := testwait.Receive(t, "the upsert after its mark disappeared", changed); err != nil {
		t.Fatal(err)
	}
	if err := change.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if !sessionTupleMarked(t, database, "final-step") {
		t.Fatal("upsert lost the mark deleted while it waited")
	}
	drainSessionTupleTest(t, database, "final-step", 37)
	requireSessionTupleProject(t, database, "final-step", "ALPHA")
}

func TestSessionTuplesProof05StepWaitsForChange(t *testing.T) {
	database := openSessionTuplesStoreWithDeadlockTimeout(t, "1min")
	ctx := testwait.Context(t)
	sessionTupleSeed(t, database, "step-waits", 201, 0, 0)
	changeRow(t, database, `insert into agent_sessions(id,person) values('step-waits','carol')`)
	change, changePID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	if _, err := change.Exec(ctx, `update agent_sessions set project_key='BETA' where id='step-waits'`); err != nil {
		t.Fatal(err)
	}
	step, stepPID := startSessionTupleStep(t, database, "step-waits", ctx)
	if result, early := awaitBlockedBy(t, database, changePID, stepPID, step); early {
		t.Fatalf("step did not wait for change: %+v", result)
	}
	if err := change.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if result := testwait.Receive(t, "step after change", step); result.err != nil || !result.state.Marked || result.state.Updated == 0 {
		t.Fatalf("step after change: %+v", result)
	}
	drainSessionTupleTest(t, database, "step-waits", 31)
	requireSessionTupleProject(t, database, "step-waits", "BETA")
}

func TestSessionTuplesProof09StepGivesWayBeforeDeadlock(t *testing.T) {
	database := openSessionTuplesStoreWithDeadlockTimeout(t, "8s")
	ctx := testwait.Context(t)
	sessionTupleSeed(t, database, "circle", 201, 0, 0)
	sessionTupleUse(t, database, "circle", "ALPHA")
	sessionTupleNode(t, database, "session", "circle-source")
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into graph_tuples(from_kind,from_id,kind,to_kind,to_id,at,who,source_event)
			values('session','circle-source','aaa','session','circle',now(),'{"kind":"user","id":"carol"}',0)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var seq int64
	if err := database.Pool.QueryRow(ctx, `select seq from graph_tuples where from_id='circle-source'`).Scan(&seq); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `create function session_circle_gate() returns trigger language plpgsql as $$ begin
		if new.seq=`+fmt.Sprint(seq)+` then perform pg_advisory_xact_lock(99302); end if; return new; end $$;
		create trigger aaa_session_circle_gate before update on graph_tuples for each row execute function session_circle_gate()`)
	gate, gatePID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock(99302)`); err != nil {
		t.Fatal(err)
	}
	writer, writerPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	if _, err := writer.Exec(ctx, `select from graph_nodes where kind='session' and id='circle-source' for update`); err != nil {
		t.Fatal(err)
	}
	step, stepPID := startSessionTupleStep(t, database, "circle", WithSessionStepRowsForTest(ctx, 1))
	if result, early := awaitBlockedBy(t, database, gatePID, stepPID, step); early {
		t.Fatalf("step did not hold tuple before its source read: %+v", result)
	}
	written := startRowSecurityStatement(t, ctx, writer, `update graph_tuples set source_event=source_event where seq=$1`, seq)
	if err, early := awaitBlockedBy(t, database, stepPID, writerPID, written); early {
		t.Fatalf("graph write did not wait for step's tuple: %v", err)
	}
	if err := gate.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	result := testwait.Receive(t, "step to give way", step)
	if result.err == nil || ReadSQLState(result.err).Is("40P01") || !ReadSQLState(result.err).Is("55P03", "57014", "25P04") {
		t.Fatalf("step error=%v, want bounded give-way and never 40P01", result.err)
	}
	if err := testwait.Receive(t, "graph write after step gives way", written); err != nil {
		t.Fatalf("graph write error=%v, want no deadlock", err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	drainSessionTupleTest(t, database, "circle", 31)
	requireSessionTupleProject(t, database, "circle", "ALPHA")
}

func TestSessionTuplesProof16WaitsForConcurrentTupleVersionBySeq(t *testing.T) {
	database := openSessionTuplesStoreWithDeadlockTimeout(t, "1min")
	ctx := testwait.Context(t)
	sessionTupleSeed(t, database, "versioned", 201, 0, 0)
	changeRow(t, database, `insert into agent_sessions(id,person) values('versioned','carol')`)
	var seq int64
	var before string
	if err := database.Pool.QueryRow(ctx, `select seq,ctid::text from graph_tuples where to_id='versioned' order by kind,at desc,seq desc limit 1`).Scan(&seq, &before); err != nil {
		t.Fatal(err)
	}
	writer, writerPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	if _, err := writer.Exec(ctx, `update graph_tuples set project_key=project_key where seq=$1`, seq); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `update agent_sessions set project_key='ALPHA' where id='versioned'`)
	step, stepPID := startSessionTupleStep(t, database, "versioned", WithSessionStepRowsForTest(ctx, 1))
	if result, early := awaitBlockedBy(t, database, writerPID, stepPID, step); early {
		t.Fatalf("step did not wait for tuple version: %+v", result)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	result := testwait.Receive(t, "step after tuple version commits", step)
	if result.err != nil || result.state.Updated != 1 {
		t.Fatalf("step skipped the tuple's new ctid: %+v", result)
	}
	var after string
	var projects []string
	if err := database.Pool.QueryRow(ctx, `select ctid::text,target_project_keys from graph_tuples where seq=$1`, seq).Scan(&after, &projects); err != nil {
		t.Fatal(err)
	}
	if before == after || len(projects) != 1 || projects[0] != "ALPHA" {
		t.Fatalf("tuple version %s -> %s projects=%v; want moved ctid and new project", before, after, projects)
	}
	drainSessionTupleTest(t, database, "versioned", 31)
	requireSessionTupleProject(t, database, "versioned", "ALPHA")
}

func TestSessionTuplesProof13CommitAcrossALimitingSeesUrgency(t *testing.T) {
	database, _ := openSessionTuplesStore(t)
	ctx := testwait.Context(t)
	sessionTupleSeed(t, database, "limiting", 201, 0, 0)
	change, _ := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	if _, err := change.Exec(ctx, sessionTuplePlaceFirst, "limiting"); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `insert into people (email, member_kind) values ('limited@example.com', 'restricted')`)
	if err := change.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var calls int
	clock := clocktest.New(time.Unix(0, 0))
	clock.MoveAtEachArm(t)
	if err := database.DrainSessionTuplesInBackground(ctx, discardLog, clock, func(float64, int64, time.Duration, int64) time.Duration { calls++; return time.Hour }); err != nil {
		t.Fatal(err)
	}
	if calls != 0 || sessionTupleMarked(t, database, "limiting") {
		t.Fatalf("a mark committed after a person was limited: paced=%d mark=%t", calls, sessionTupleMarked(t, database, "limiting"))
	}
	requireSessionTupleProject(t, database, "limiting", "ALPHA")
}
