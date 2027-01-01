//go:build testhooks

package store

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAGraphRowOfAServerThatLocksNoSourcesKeepsNoOldKey writes a row in plain SQL, as a server does that never calls
// QueueGraphSourceLocks, beside a move of the row's document. The stamp of each table locks the document itself, so the
// second transaction waits. The control takes that lock out of the stamps, and then the row keeps the project that the
// document left. Two cases stay right in the control: a copied value keeps its key by design, and the foreign key of a
// block's link locks the document too.
func TestAGraphRowOfAServerThatLocksNoSourcesKeepsNoOldKey(t *testing.T) {
	t.Parallel()
	const writer = `'{"kind":"user","id":"carol"}'::jsonb`
	const node = `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('artifact', $1::text, 'artifact', 'project', 'live', now(), ` + writer + `, 0)`
	tuple := func(kind, toKind, toID string) string {
		return fmt.Sprintf(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('artifact', $1::text, '%s', '%s', '%s', now(), %s, 0, true)`, kind, toKind, toID, writer)
	}
	for _, row := range []struct {
		name, insert, key         string
		ofNode, copied, foreignly bool
	}{
		{name: "a node", insert: node, key: `select subject_project from graph_nodes where kind = 'artifact'`},
		{name: "a link", insert: tuple("mentions", "issue", "GAMMA-1"), key: `select project_key from graph_tuples where kind = 'mentions'`, ofNode: true},
		{name: "a value", insert: tuple("title", "value", "words"), key: `select project_key from graph_tuples where kind = 'title'`, ofNode: true, copied: true},
		{name: "a reference", insert: `insert into refs (from_kind, from_id, to_kind, to_id) values ('artifact', $1::text, 'issue', 'GAMMA-1')`,
			key: `select project_key from refs`},
		{name: "a block's link", insert: `insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version)
			values ($1::uuid, 'b1', $1::text || '#b1', 'issue', 'GAMMA-1', 1)`, key: `select project_key from block_refs`, foreignly: true},
	} {
		for _, locked := range []bool{true, false} {
			for _, rowFirst := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s/stamps lock=%t/row first=%t", row.name, locked, rowFirst), func(t *testing.T) {
					t.Parallel()
					ctx := testwait.Context(t)
					database := openTestStore(t)
					seedRowSecurityFile(t, database)
					plant(t, database, "projects", map[string]any{"key": "GAMMA"})
					plant(t, database, "issues", map[string]any{"key": "GAMMA-1", "project_key": "GAMMA", "number": 1})
					if row.ofNode {
						changeRow(t, database, node, rowSecurityFile)
					}
					if !locked {
						for _, table := range []string{"graph_nodes", "graph_tuples", "refs", "block_refs"} {
							takeKeyShareOutOfStamp(t, database, table)
						}
					}
					child, childPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
					mover, moverPID := beginCredentialTransaction(t, ctx, database, "carol", "BETA")
					first, second := mover, child
					firstPID, secondPID := moverPID, childPID
					firstWrite, secondWrite := rowSecurityNewVersion, row.insert
					if rowFirst {
						first, second = child, mover
						firstPID, secondPID = childPID, moverPID
						firstWrite, secondWrite = row.insert, rowSecurityNewVersion
					}
					if _, err := first.Exec(ctx, firstWrite, rowSecurityFile); err != nil {
						t.Fatal(err)
					}
					written := startRowSecurityStatement(t, ctx, second, secondWrite, rowSecurityFile)
					err, early := awaitBlockedBy(t, database, firstPID, secondPID, written)
					if locked && early {
						t.Error("the second transaction did not wait for the first")
					}
					if commitErr := first.Commit(ctx); commitErr != nil {
						t.Fatal(commitErr)
					}
					if !early {
						err = testwait.Receive(t, "the second write", written)
					}
					if err != nil {
						t.Fatalf("the second write: %v", err)
					}
					if err := second.Commit(ctx); err != nil {
						t.Fatal(err)
					}
					want := "BETA"
					if rowFirst && row.copied || !locked && !(rowFirst && row.foreignly) {
						want = "ALPHA"
					}
					var source, key string
					if err := database.Pool.QueryRow(ctx, `select (select subject_project from artifacts where id = $1::uuid), (`+row.key+`)`, rowSecurityFile).Scan(&source, &key); err != nil {
						t.Fatal(err)
					}
					if source != "BETA" || key != want {
						t.Errorf("the document is in %s and the row has %s, want BETA and %s", source, key, want)
					}
				})
			}
		}
	}
}

func takeKeyShareOutOfStamp(t *testing.T, database *Store, table string) {
	t.Helper()
	changeRow(t, database, fmt.Sprintf(`do $do$
		declare
			stamp text := pg_get_functiondef('public.%s_row_security_stamp()'::regprocedure);
		begin
			if position(' for key share' in stamp) = 0 then
				raise exception 'the stamp of %s locks no source';
			end if;
			execute replace(stamp, ' for key share', '');
		end $do$`, table, table))
}
