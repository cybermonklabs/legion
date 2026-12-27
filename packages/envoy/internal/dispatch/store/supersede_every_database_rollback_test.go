package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func supersedeRollbackModeCases() []supersedeCraftedCase {
	var cases []supersedeCraftedCase
	add := func(name, down string, want ...string) {
		files, entries := supersedePair()
		files["0003_new.down.sql"] = down
		cases = append(cases, supersedeCraftedCase{
			name: name, files: files, entries: entries,
			tests: map[string]supersedeTest{"0003_new.up.sql": supersedePairProof()}, want: want,
		})
	}
	const transactionalDown = `create temporary table rollback_notes on commit drop as select id from notes;
		delete from notes where id in (select id from rollback_notes);
		drop table notes;
		delete from schema_migrations where version = 3;`
	add("a rollback shares temporary rows until its single commit", transactionalDown)
	add("a rollback refuses VACUUM inside its single transaction",
		"drop table notes; delete from schema_migrations where version = 3; vacuum t;",
		"rollback", "0003_new.down.sql", "VACUUM", "transaction block")
	add("a rollback honors its own BEGIN and COMMIT", `BeGiN IsOlAtIoN LeVeL SeRiAlIzAbLe;
		do $$begin
			if current_setting('transaction_isolation') <> 'serializable' then
				raise exception 'rollback transaction isolation was ignored';
			end if;
		end$$;`+"\n"+transactionalDown+"\nCoMmIt;")

	files, entries := supersedePair()
	files["0001_rows.up.sql"] += " create table rollback_index_rows (id text primary key, body text);"
	files["0003_new.up.sql"] = supersedeDirective("0002_old.up.sql", files["0002_old.up.sql"]) +
		"create index rollback_body_index on rollback_index_rows(body);"
	files["0003_new.down.sql"] = "DrOp InDeX CoNcUrReNtLy If ExIsTs rollback_body_index;"
	cases = append(cases, supersedeCraftedCase{
		name: "a rollback drops its sole concurrent index outside a transaction", files: files, entries: entries,
		tests: map[string]supersedeTest{"0003_new.up.sql": supersedeSharedTableProof()},
	})
	return cases
}

func applySupersedeRollback(ctx context.Context, conn *pgx.Conn, sql string) error {
	tree, err := pgquery.Parse(sql)
	if err != nil {
		return fmt.Errorf("parse rollback: %w", err)
	}
	statements := pgmigrate.Statements(sql)
	parsed := tree.GetStmts()
	if len(parsed) == 1 {
		drop := parsed[0].GetStmt().GetDropStmt()
		if drop.GetRemoveType() == pg_query.ObjectType_OBJECT_INDEX && drop.GetConcurrent() &&
			drop.GetMissingOk() && len(drop.GetObjects()) == 1 && drop.GetBehavior() == pg_query.DropBehavior_DROP_RESTRICT {
			return applyStatements(ctx, conn, statements)
		}
	}
	if ownTransaction, err := rollbackUsesOwnTransaction(parsed); err != nil {
		return err
	} else if ownTransaction {
		defer func() {
			if conn.PgConn().TxStatus() != 'I' {
				_ = conn.Close(ctx)
			}
		}()
		return applyStatements(ctx, conn, statements)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin rollback transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := applyStatements(ctx, conn, statements); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit rollback transaction: %w", err)
	}
	return nil
}

func rollbackUsesOwnTransaction(parsed []*pg_query.RawStmt) (bool, error) {
	var boundaries []int
	for i, stmt := range parsed {
		if rollbackIsTransactionBoundary(stmt) {
			boundaries = append(boundaries, i)
		}
	}
	if len(boundaries) == 0 {
		return false, nil
	}
	if len(boundaries) == 2 && boundaries[0] == 0 && boundaries[1] == len(parsed)-1 {
		first := parsed[0].GetStmt().GetTransactionStmt()
		last := parsed[len(parsed)-1].GetStmt().GetTransactionStmt()
		starts := first.GetKind() == pg_query.TransactionStmtKind_TRANS_STMT_BEGIN ||
			first.GetKind() == pg_query.TransactionStmtKind_TRANS_STMT_START
		if starts && last.GetKind() == pg_query.TransactionStmtKind_TRANS_STMT_COMMIT && !last.GetChain() {
			return true, nil
		}
	}
	return false, fmt.Errorf("rollback transaction control must wrap the whole file in one BEGIN/COMMIT transaction")
}

func rollbackIsTransactionBoundary(stmt *pg_query.RawStmt) bool {
	tx := stmt.GetStmt().GetTransactionStmt()
	if tx == nil {
		return false
	}
	switch tx.GetKind() {
	case pg_query.TransactionStmtKind_TRANS_STMT_SAVEPOINT,
		pg_query.TransactionStmtKind_TRANS_STMT_RELEASE,
		pg_query.TransactionStmtKind_TRANS_STMT_ROLLBACK_TO:
		return false
	default:
		return true
	}
}
