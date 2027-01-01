//go:build testhooks

package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestSessionTuplesProof10WorkerRunsAfterFillsAndWhilePausedBesideALimitedMember(t *testing.T) {
	database, classes := openSessionTuplesStore(t)
	if err := database.FillKeys(t.Context(), discardLog); err != nil {
		t.Fatal(err)
	}
	clock := clocktest.New(time.Unix(0, 0))
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		database.RunSessionTuplesInBackground(ctx, discardLog, clock, func(float64, int64, time.Duration, int64) time.Duration {
			t.Error("the worker kept the pace beside a limited member")
			return 0
		})
	}()
	t.Cleanup(func() {
		cancel()
		testwait.ReceiveInCleanup(t, "the persistent session worker to stop", ended)
	})
	testwait.Until(t, "the worker to look after all finite fills ended", func() (bool, bool) {
		armed := len(clock.Armed()) > 0
		return armed, armed
	})
	changeRow(t, database, `update key_fill_control set paused=true; update projects set visibility='private' where key='ALPHA';
		insert into people (email, member_kind) values ('limited@example.com', 'restricted')`)
	sessionTupleSeed(t, database, "orphaned-request", 201, 0, 0)
	sessionTupleUse(t, database, "orphaned-request", "ALPHA")
	if _, err := database.StepSessionTuples(WithSessionStepRowsForTest(t.Context(), 13), "orphaned-request"); err != nil {
		t.Fatal(err)
	}
	clock.Set(clock.Armed()[0])
	testwait.Until(t, "the job to finish a request that never returned", func() (bool, bool) {
		done := !sessionTupleMarked(t, database, "orphaned-request")
		return done, done
	})
	for _, full := range []bool{false, true} {
		predicate, err := RowSecurityPredicate(classes, "graph_tuples", "t", RowSecurityViewer{Projects: "'{}'::text[]", Open: fmt.Sprint(full), Parties: "'{person:dave}'::text[]"})
		if err != nil {
			t.Fatal(err)
		}
		var readable int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from graph_tuples t where to_kind='session' and to_id='orphaned-request' and (`+predicate+`)`).Scan(&readable); err != nil || readable != 0 {
			t.Fatalf("outside full=%t reader sees %d private tuples: %v", full, readable, err)
		}
	}
}

type sessionTuplePlan struct {
	NodeType  string             `json:"Node Type"`
	Relation  string             `json:"Relation Name"`
	Index     string             `json:"Index Name"`
	Condition string             `json:"Index Cond"`
	Rows      float64            `json:"Actual Rows"`
	Loops     float64            `json:"Actual Loops"`
	Removed   float64            `json:"Rows Removed by Filter"`
	Children  []sessionTuplePlan `json:"Plans"`
}

func sessionTuplePlanReads(t *testing.T, node sessionTuplePlan, index string) float64 {
	t.Helper()
	var reads float64
	if node.Relation == "graph_tuples" {
		if node.NodeType == "Seq Scan" || node.Index != index || !strings.Contains(node.Condition, "_id") {
			t.Errorf("step has an unkeyed or wrong-index read: %+v", node)
		}
		reads += (node.Rows + node.Removed) * node.Loops
	}
	for _, child := range node.Children {
		reads += sessionTuplePlanReads(t, child, index)
	}
	return reads
}

//nolint:paralleltest // it seeds up to 14,000 tuples and runs beside no other test so that it keeps its 60 s in a busy run.
func TestSessionTuplesProof14EachStepReadsOnlyItsOwnIndexRangeTo(t *testing.T) {
	eachSessionTuplesStepReadsOnlyItsOwnIndexRange(t, "to")
}

//nolint:paralleltest // it seeds up to 14,000 tuples and runs beside no other test so that it keeps its 60 s in a busy run.
func TestSessionTuplesProof14EachStepReadsOnlyItsOwnIndexRangeFrom(t *testing.T) {
	eachSessionTuplesStepReadsOnlyItsOwnIndexRange(t, "from")
}

func eachSessionTuplesStepReadsOnlyItsOwnIndexRange(t *testing.T, list string) {
	for _, size := range []int{1000, 14000} {
		t.Run(fmt.Sprintf("%d/%s", size, list), func(t *testing.T) {
			database, _ := openSessionTuplesStore(t)
			incoming, outgoing := size, 0
			if list == "from" {
				incoming, outgoing = 0, size
			}
			sessionTupleSeed(t, database, "cost", incoming, outgoing, 0)
			changeRow(t, database, `analyze graph_tuples`)
			var kind string
			var at time.Time
			var seq int64
			column, index := "to", "graph_tuples_as_of_in"
			if list == "from" {
				column, index = "from", "graph_tuples_as_of_out"
			}
			query := `select kind,at,seq from graph_tuples where ` + column + `_kind='session' and ` + column + `_id='cost' and to_kind<>'value' order by kind,at desc,seq desc offset $1 limit 1`
			if err := database.Pool.QueryRow(t.Context(), query, size/2).Scan(&kind, &at, &seq); err != nil {
				t.Fatal(err)
			}
			var encoded []byte
			if err := database.Pool.QueryRow(t.Context(), "explain (analyze,format json) "+sessionTupleBatchSQL(list, true), "cost", 7, kind, at, seq).Scan(&encoded); err != nil {
				t.Fatal(err)
			}
			var plans []struct {
				Plan sessionTuplePlan `json:"Plan"`
			}
			if err := json.Unmarshal(encoded, &plans); err != nil || len(plans) != 1 {
				t.Fatalf("plan=%s error=%v", encoded, err)
			}
			if reads := sessionTuplePlanReads(t, plans[0].Plan, index); reads > 14 {
				t.Fatalf("step of 7 read %.0f rows among %d tuples", reads, size)
			}
		})
	}
}

func TestSessionTuplesFillSkipsOnlyExistingUnfilledSessionBeforeTupleFill(t *testing.T) {
	database, _ := openSessionTuplesStore(t)
	sessionTupleSeed(t, database, "unfilled", 201, 0, 0)
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `insert into agent_sessions(id,person) values('unfilled','carol')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `update agent_sessions set project_key=project_key where id='unfilled'`)
	if sessionTupleMarked(t, database, "unfilled") {
		t.Fatal("pre-fill existing row's first keys opened a tuple mark")
	}
	changeRow(t, database, `insert into key_fills(table_name,started_at) values('graph_tuples',now())`)
	sessionTupleSeed(t, database, "unfilled-started", 201, 0, 0)
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `insert into agent_sessions(id,person) values('unfilled-started','carol')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `update agent_sessions set project_key=project_key where id='unfilled-started'`)
	if !sessionTupleMarked(t, database, "unfilled-started") {
		t.Fatal("started tuple fill lost existing row's first-key mark")
	}
}

func TestSessionTuplesNoGraphColumnsDoesNotOpenMarks(t *testing.T) {
	database := openTestStore(t)
	classes := contentSQLRegistry()
	table := classes["graph_tuples"]
	table.Unkeyed, table.Activated, table.TargetOnly = true, false, false
	classes["graph_tuples"] = table
	installPropagation(t, database, classes)
	sessionTupleSeed(t, database, "no-graph-contract", 201, 0, 0)
	if _, err := RecordSessionUse(t.Context(), database.Pool, SessionUse{Session: "no-graph-contract", Person: "carol"}); err != nil {
		t.Fatal(err)
	}
	if sessionTupleMarked(t, database, "no-graph-contract") {
		t.Fatal("content-only registry opened marks for an uninstalled graph tuple contract")
	}
}

func TestSessionTuplesResetWaitHoldsNoNode(t *testing.T) {
	database, _ := openSessionTuplesStore(t)
	ctx := testwait.Context(t)
	sessionTupleNode(t, database, "session", "mark-first")
	sessionTupleSeed(t, database, "mark-first", 201, 0, 0)
	changeRow(t, database, `insert into agent_sessions(id,person) values('mark-first','carol')`)
	holder, holderPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	if _, err := holder.Exec(ctx, `select from session_tuple_marks where session_id='mark-first' for update`); err != nil {
		t.Fatal(err)
	}
	writer, writerPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	written := startRowSecurityStatement(t, ctx, writer, `update agent_sessions set project_key='ALPHA' where id='mark-first'`)
	if err, early := awaitBlockedBy(t, database, holderPID, writerPID, written); early {
		t.Fatalf("session change did not wait for mark: %v", err)
	}
	if _, err := holder.Exec(ctx, `select from graph_nodes where kind='session' and id='mark-first' for update nowait`); err != nil {
		t.Fatalf("session change held node before mark: %v", err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "session change after mark released", written); err != nil {
		t.Fatal(err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}
