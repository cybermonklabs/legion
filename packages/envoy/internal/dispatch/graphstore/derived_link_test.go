//go:build testhooks

package graphstore

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// TestAWriterStatesALinkToWhatTheyDoNotSeeOnlyWhereTheServerDerivedIt: the server writes the link of a text and its
// author's session for a writer who sees neither, and refuses the same link where the writer states it.
func TestAWriterStatesALinkToWhatTheyDoNotSeeOnlyWhereTheServerDerivedIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	storetest.CloseTables(t, database, "issues", "graph_nodes", "graph_tuples")
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('OWN', 'Own', 'alice'), ('HID', 'Hidden', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values
			('OWN-1', 'OWN', 1, 'Own', '{"kind":"user","id":"alice"}', 'U'), ('HID-1', 'HID', 1, 'Hidden', '{"kind":"user","id":"alice"}', 'U')`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("prepare the store with %s: %v", statement, err)
		}
	}
	at, writer := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), model.Actor{Kind: "user", ID: "alice"}
	hidden := IssueNode("HID-1", "HID", writer, at)
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error { return Write(t.Context(), tx, []Node{hidden}, nil) }); err != nil {
		t.Fatalf("write the hidden issue's node: %v", err)
	}
	request := storetest.Request(t, database).Pool
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: "alice", Sees: []string{"OWN"}})
	state := func(session string, derived bool) error {
		own, author := IssueNode("OWN-1", "OWN", writer, at), SessionNode(session, writer, at, NoEvent)
		write := PlanUncaused([]Node{own, author}, []Tuple{
			{FromKind: KindIssue, FromID: own.ID, Kind: "mentions", ToKind: KindIssue, ToID: hidden.ID, At: at, Who: writer, Asserted: true},
			{FromKind: KindIssue, FromID: own.ID, Kind: TupleAuthoredBy, ToKind: KindSession, ToID: session, At: at, Who: writer, Asserted: true},
		})
		write.Tuples[0].Derived = derived
		return pgx.BeginFunc(ctx, request, func(tx pgx.Tx) error {
			if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error { QueueNodes(b, write); return nil }); err != nil {
				return err
			}
			return Caused(ctx, tx, write, NoEvent)
		})
	}
	if err := state("ses_stated", false); !store.ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) || !strings.Contains(err.Error(), "graph_tuples") {
		t.Errorf("a link that the writer states answers %v, want it refused", err)
	}
	if err := state("ses_derived", true); err != nil {
		t.Fatalf("write a derived link: %v", err)
	}
	var written int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from graph_tuples where from_id = 'OWN-1' and to_id in ('HID-1', 'ses_derived')`).Scan(&written); err != nil || written != 2 {
		t.Errorf("the store holds %d of the derived link and its author (%v), want 2", written, err)
	}
}
