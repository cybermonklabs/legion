//go:build testhooks

package store

import (
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

const countedComment = "c1000000-0000-4000-8000-000000000001"

func openCountedVectors(t *testing.T) *Store {
	t.Helper()
	database := openTestStore(t)
	facts.LoadHandWrittenRows(t, database.Pool)
	seedContentProjects(t, database)
	contentExec(t, database, `insert into comments (id, issue_key, author, body) values ('`+countedComment+`', 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'words')`)
	contentExec(t, database, `insert into embeddings (kind, id, text_snapshot, content_hash) values ('comment_block', 'comment/`+countedComment+`#b1', 'words', 'hash')`)
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		t.Fatal(err)
	}
	return database
}

func beginStepAgain(t *testing.T, database *Store, table string) {
	t.Helper()
	_, keys := rowSecurityStoredProtection(t, database, table)
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		return inReplicaRole(t.Context(), tx, `update public.`+table+` set `+strings.Join(keys, " = null, ")+` = null`,
			`update public.key_fills set next_block = 0, stale = 0, done_at = null where table_name = '`+table+`'`)
	}); err != nil {
		t.Fatal(err)
	}
}

// TestTheKeyFillLeavesTheCountsThatTheServersTriggersAdd: each issue has a vector too, so the step of the vectors writes
// three, and the step of the comments passes its keys on to one.
func TestTheKeyFillLeavesTheCountsThatTheServersTriggersAdd(t *testing.T) {
	t.Parallel()
	for step, counted := range map[string]string{"embeddings": "update_keep 3", "comments": "update_keep 1"} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			database := openCountedVectors(t)
			if _, created, err := InstallEmbeddingsWriteCountsTriggers(t.Context(), database.Pool); err != nil || !created {
				t.Fatalf("install the server's triggers: %t, %v", created, err)
			}
			beginStepAgain(t, database, step)
			if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
				t.Fatalf("the step %s, which writes a vector whose writes the server counts: %v", step, err)
			}
			contentWant(t, database, `select project_key from comments`, "SEEDA")
			contentWant(t, database, `select string_agg(kind || ' ' || coalesce(subject_project, 'none'), ', ' order by kind, id) from embeddings`,
				"comment_block SEEDA, issue SEEDA, issue SEEDB")
			contentWant(t, database, `select string_agg(class || ' ' || n, ', ') from embeddings_write_counts`, counted)
		})
	}
}

// TestTheKeyFillStopsWhereMoreThanTheServersTriggersChangesTheCounts: only the rows that the server's own triggers add are
// no fault of a batch.
func TestTheKeyFillStopsWhereMoreThanTheServersTriggersChangesTheCounts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, table, does string }{
		{"a count that is changed", "embeddings", `update embeddings_write_counts set n = n + 1;`},
		{"a count that is deleted", "embeddings", `delete from embeddings_write_counts;`},
		{"a count that a step without vectors adds", "handoffs", `insert into embeddings_write_counts (class, n) values ('insert', 1);`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := openCountedVectors(t)
			contentExec(t, database, `insert into embeddings_write_counts (class, n) values ('insert', 7)`)
			contentExec(t, database, `insert into handoffs (issue_key, phase, version, body, author) values ('KEYCASE-1', 'plan', 1, 'words', '{"kind":"user","id":"carol"}')`)
			changeRow(t, database, plantedTrigger(row.table, "trigger planted after update", row.does+` return null;`))
			beginStepAgain(t, database, row.table)
			err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills())
			if !errors.Is(err, ErrKeyFillStrayed) || !strings.Contains(err.Error(), "embeddings_write_counts") {
				t.Errorf("the fill ends with %v, want it to refuse its batch and name embeddings_write_counts", err)
			}
			contentWant(t, database, `select string_agg(class || ' ' || n, ', ') from embeddings_write_counts`, "insert 7")
		})
	}
}
