package store

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAVectorIsStoredUnderReadCommittedAlone(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	execFixture(t, ctx, db, "queue the text", `insert into embedding_queue (kind, id, text_snapshot, content_hash) values ('issue', 'LABL-1', 'test', 'v1') on conflict do nothing`)
	store := func(isolation pgx.TxIsoLevel) error {
		return pgx.BeginTxFunc(ctx, db.Pool, pgx.TxOptions{IsoLevel: isolation}, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `select from embeddings_store(array['issue'], array['LABL-1'], array[(`+readableCopiesVector+`)::text], 'test')`)
			return err
		})
	}
	stored := func() (texts, vectors int) {
		t.Helper()
		if err := db.Pool.QueryRow(ctx, `select (select count(*) from embeddings where kind = 'issue' and id = 'LABL-1'),
			(select count(*) from meaning_vectors where kind = 'issue' and id = 'LABL-1')`).Scan(&texts, &vectors); err != nil {
			t.Fatal(err)
		}
		return texts, vectors
	}
	for _, isolation := range []pgx.TxIsoLevel{pgx.RepeatableRead, pgx.Serializable} {
		if err := store(isolation); !ReadSQLState(err).Is(pgerrcode.ActiveSQLTransaction) {
			t.Fatalf("a store at %s returned %v, want SQLSTATE %s", isolation, err, pgerrcode.ActiveSQLTransaction)
		}
		if texts, vectors := stored(); texts != 0 || vectors != 0 {
			t.Fatalf("the refused store at %s left %d texts and %d vectors, want none", isolation, texts, vectors)
		}
	}
	if err := store(pgx.ReadCommitted); err != nil {
		t.Fatalf("a store at read committed: %v", err)
	}
	if texts, vectors := stored(); texts != 1 || vectors != 1 {
		t.Fatalf("the store at read committed left %d texts and %d vectors, want one of each", texts, vectors)
	}
}

// A removal at a fixed snapshot does not see the vector that a repair has just put under the owner's new project, and
// would leave it there with no text. The repair here has committed the copy and not yet the delete of the vector
// under the project before, as a repair does whose batch ends between the two.
func TestMeaningVectorFixedSnapshotRemovalDuringRepairIsRefused(t *testing.T) {
	t.Parallel()
	const guard = `if current_setting('transaction_isolation') <> 'read committed' then`
	for _, operation := range []struct{ name, function, sql string }{
		{"delete", "meaning_vectors_embedding_delete_stmt()", `delete from embeddings where kind='issue' and id='LABL-1'`},
		{"clear", "meaning_vectors_embedding_clear_stmt()", `update embeddings set embedded_hash = null, model = null, embedded_at = null where kind='issue' and id='LABL-1'`},
	} {
		for _, mode := range []struct {
			name      string
			iso       pgx.TxIsoLevel
			unguarded bool
		}{
			{"fixed snapshot", pgx.RepeatableRead, false},
			{"control without the guard", pgx.RepeatableRead, true},
			{"read committed control", pgx.ReadCommitted, false},
		} {
			t.Run(operation.name+"/"+mode.name, func(t *testing.T) {
				t.Parallel()
				db := openProjectMoveTestStore(t)
				ctx := testwait.Context(t)
				if mode.unguarded {
					var definition string
					if err := db.Pool.QueryRow(ctx, `select pg_get_functiondef($1::regprocedure)`, "public."+operation.function).Scan(&definition); err != nil {
						t.Fatal(err)
					}
					if strings.Count(definition, guard) != 1 {
						t.Fatalf("%s does not hold the isolation guard once:\n%s", operation.function, definition)
					}
					execFixture(t, ctx, db, "take the guard away", strings.Replace(definition, guard, "if false then", 1))
				}
				execFixture(t, ctx, db, "make the destination", `insert into projects (key, name, default_assignee) values ('MVTO', 'Destination', 'alice@example.test')`)
				execFixture(t, ctx, db, "embed the issue", `insert into embeddings_given (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
					values ('issue', 'LABL-1', 'test', 'v1', 'v1', `+readableCopiesVector+`, 'first', now())`)
				execFixture(t, ctx, db, "move the issue", `update issues set project_key = 'MVTO' where key = 'LABL-1'`)

				writer, err := db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: mode.iso})
				if err != nil {
					t.Fatal(err)
				}
				defer writer.Rollback(context.Background())
				if _, err := writer.Exec(ctx, `select from embeddings where kind='issue' and id='LABL-1'`); err != nil {
					t.Fatal(err)
				}
				repair, err := db.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer repair.Rollback(context.Background())
				for _, step := range []string{
					`select pg_advisory_xact_lock(hashtextextended('meaning_vectors:issue/LABL-1', 0))`,
					`select meaning_vectors_owner_copy('issue', 'LABL-1', 'LABL-1')`,
				} {
					if _, err := repair.Exec(ctx, step); err != nil {
						t.Fatalf("%s: %v", step, err)
					}
				}
				done := make(chan error, 1)
				go func() { _, err := writer.Exec(ctx, operation.sql); done <- err }()
				var writeErr error
				refused := mode.iso == pgx.RepeatableRead && !mode.unguarded
				if refused {
					writeErr = testwait.Receive(t, "the refusal while the repair runs", done)
				} else if err, early := awaitBlockedBy(t, db, BackendPID(repair), BackendPID(writer), done); early {
					t.Fatalf("the removal ended with %v before it waited for the repair", err)
				}
				if err := repair.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				if !refused {
					writeErr = testwait.Receive(t, "the removal after the repair commits", done)
				}
				switch {
				case refused && !ReadSQLState(writeErr).Is(pgerrcode.ActiveSQLTransaction):
					t.Fatalf("the %s at a fixed snapshot returned %v, want SQLSTATE %s", operation.name, writeErr, pgerrcode.ActiveSQLTransaction)
				case refused:
					err = writer.Rollback(ctx)
				case writeErr != nil:
					t.Fatal(writeErr)
				default:
					err = writer.Commit(ctx)
				}
				if err != nil {
					t.Fatal(err)
				}
				var embedded, before, after int
				if err := db.Pool.QueryRow(ctx, `select (select count(embedded_hash) from embeddings where kind='issue' and id='LABL-1'),
					count(*) filter (where project_key = 'LABL'), count(*) filter (where project_key = 'MVTO')
					from meaning_vectors where kind='issue' and id='LABL-1'`).Scan(&embedded, &before, &after); err != nil {
					t.Fatal(err)
				}
				wantEmbedded, wantBefore, wantAfter := 0, 0, 0
				switch {
				case refused:
					wantEmbedded, wantBefore, wantAfter = 1, 1, 1
				case mode.unguarded:
					wantAfter = 1
				}
				if embedded != wantEmbedded || before != wantBefore || after != wantAfter {
					t.Fatalf("%d embedded texts, %d vectors under the project before and %d under the new one; want %d, %d, %d", embedded, before, after, wantEmbedded, wantBefore, wantAfter)
				}
			})
		}
	}
}

func TestMeaningVectorFixedSnapshotWriteOfNoVectorIsAllowed(t *testing.T) {
	t.Parallel()
	const earlyReturn = "    return null;\n  end if;"
	statements := []string{
		`delete from embeddings where false`,
		`delete from embeddings where kind='issue' and id='LABL-9'`,
		`update embeddings set text_snapshot='edited' where kind='issue' and id='LABL-8'`,
		`update embeddings set embedded_hash = null, model = null, embedded_at = null where kind='issue' and id='LABL-9'`,
	}
	for _, control := range []bool{false, true} {
		t.Run(map[bool]string{false: "early return", true: "control without the early return"}[control], func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			if _, err := db.Pool.Exec(ctx, `insert into embeddings_given (kind,id,text_snapshot,content_hash,embedded_hash,embedding,model,embedded_at)
				values ('issue','LABL-8','test','v1','v1',('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::vector,'first',now()),
				       ('issue','LABL-9','test','v1',null,null,null,null)`); err != nil {
				t.Fatal(err)
			}
			if control {
				for _, function := range []string{"meaning_vectors_embedding_delete_stmt()", "meaning_vectors_embedding_clear_stmt()"} {
					var def string
					if err := db.Pool.QueryRow(ctx, `select pg_get_functiondef($1::regprocedure)`, "public."+function).Scan(&def); err != nil {
						t.Fatal(err)
					}
					if !strings.Contains(def, earlyReturn) {
						t.Fatalf("%s has no early return to remove", function)
					}
					if _, err := db.Pool.Exec(ctx, strings.Replace(def, earlyReturn, "    null;\n  end if;", 1)); err != nil {
						t.Fatal(err)
					}
				}
			}
			for _, statement := range statements {
				tx, err := db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
				if err != nil {
					t.Fatal(err)
				}
				_, writeErr := tx.Exec(ctx, statement)
				if err := tx.Rollback(context.Background()); err != nil {
					t.Fatal(err)
				}
				refused := ReadSQLState(writeErr).Is(pgerrcode.ActiveSQLTransaction)
				if control && !refused {
					t.Fatalf("control: %q returned %v, want SQLSTATE %s", statement, writeErr, pgerrcode.ActiveSQLTransaction)
				}
				if !control && writeErr != nil {
					t.Fatalf("%q at repeatable read returned %v, want no error", statement, writeErr)
				}
			}
		})
	}
}
