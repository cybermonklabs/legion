package store

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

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
