package store_test

// row_security_readers_test.go is how the row-security differential run reads through each read
// path of rsReadPaths: one reader per way a request reads, each sending the run's statements
// through the path under the caller's viewer and comparing what it read with the expected answer.

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// rsReader reads through one or more read paths under ctx, which carries caller's viewer.
type rsReader func(r *rsRun, ctx context.Context, caller rsCaller, index int)

// rsReaders is every reader of the run, each named by the read paths it calls.
var rsReaders = []rsReader{
	readQuery, readQueryRow, readExec, readSendBatch, readBegin, readBeginTx, readSideBySide,
	readLockOwnerAndRead, readRunWrite, readSendFailed, readAsOwner, readAsOwnerIn, readQueueAsOwner,
	readAsksOutsideIndex, readRepoRenames,
}

// takes reports whether the caller at place index of its world reads statement i through a reader
// that reads a share k of the statements: one whose path costs a round trip per statement and
// adds no mechanism per statement beyond (*Pool).Query's. Every statement goes through such a path
// under some caller of every world of more than k callers, and every caller reads every statement
// through (*Pool).Query, (*Pool).SendBatch, (*Pool).Begin and the write-phase batches.
func takes(index, i, k int) bool { return (index+i)%k == 0 }

// readQuery reads every statement through (*Pool).Query, and the keyword relation's
// (TextVersions.SQL) among them.
func readQuery(r *rsRun, ctx context.Context, caller rsCaller, index int) {
	for _, statement := range r.statements {
		got, err := collect(r.request.Query(ctx, statement.sql, statement.args...))
		if err != nil {
			r.fail(caller, "(*Pool).Query", statement.name, err)
			continue
		}
		paths := []string{"(*Pool).Query"}
		if statement.name == "the keyword relation (TextVersions.SQL)" {
			paths = append(paths, "TextVersions.SQL")
		}
		r.tally.call(len(got), paths...)
		r.compare(caller, paths[len(paths)-1], statement, got)
	}
}

// readQueryRow counts each secured table through (*Pool).QueryRow, and gets its sample rows, the
// ones the rule admits and the ones it hides, one at a time.
func readQueryRow(r *rsRun, ctx context.Context, caller rsCaller, index int) {
	for _, table := range r.securedTables() {
		list := r.listOf(table.name)
		var n int64
		if err := r.request.QueryRow(ctx, countStatement(table), r.baselineOf(table.name)).Scan(&n); err != nil {
			r.fail(caller, "(*Pool).QueryRow", "count "+table.name, err)
			continue
		}
		r.tally.call(1, "(*Pool).QueryRow")
		r.compareCount(caller, "(*Pool).QueryRow", list, n)
		for _, identity := range r.samples(caller, table.name) {
			var got string
			err := r.request.QueryRow(ctx, list.sql+" where "+table.identity+" = $1", identity).Scan(&got)
			var read []string
			switch {
			case errors.Is(err, pgx.ErrNoRows):
			case err != nil:
				r.fail(caller, "(*Pool).QueryRow", "get "+table.name, err)
				continue
			default:
				read = []string{got}
			}
			r.tally.call(len(read), "(*Pool).QueryRow")
			r.compareOne(caller, "(*Pool).QueryRow", list, identity, read)
		}
	}
}

// compareOne is compare for a get of one row: what the request role read of the row identity,
// against whether the rule admits it.
func (r *rsRun) compareOne(caller rsCaller, path string, list rsStatement, identity string, read []string) {
	owners, ok := r.record.ownersOf(list.table, identity)
	if !ok {
		r.noteUnknown(fmt.Sprintf("seed %d: the get of %s reads the row %q, which the generator recorded no projects of", r.world.seed, list.table, identity))
		return
	}
	want := r.world.admits(caller, owners)
	got := len(read) == 1 && read[0] == identity
	if want == got {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.findings = append(r.findings, rsFinding{seed: r.world.seed, caller: caller.name, path: path, statement: "get " + list.table, row: identity, owners: owners, want: want, got: got})
}

// readExec counts a share of the secured tables through (*Pool).Exec: a select's command tag
// counts the rows it read.
func readExec(r *rsRun, ctx context.Context, caller rsCaller, index int) {
	for i, table := range r.securedTables() {
		if !takes(index, i, 2) {
			continue
		}
		tag, err := r.request.Exec(ctx, execStatement(table), r.baselineOf(table.name))
		if err != nil {
			r.fail(caller, "(*Pool).Exec", "exec "+table.name, err)
			continue
		}
		r.tally.call(int(tag.RowsAffected()), "(*Pool).Exec")
		r.compareCount(caller, "(*Pool).Exec", r.listOf(table.name), tag.RowsAffected())
	}
}

// readSendBatch reads every statement through (*Pool).SendBatch, in one batch.
func readSendBatch(r *rsRun, ctx context.Context, caller rsCaller, index int) {
	batch := &pgx.Batch{}
	for _, statement := range r.statements {
		batch.Queue(statement.sql, statement.args...)
	}
	results := r.request.SendBatch(ctx, batch)
	for _, statement := range r.statements {
		got, err := collect(results.Query())
		if err != nil {
			r.fail(caller, "(*Pool).SendBatch", statement.name, err)
			break
		}
		r.tally.call(len(got), "(*Pool).SendBatch")
		r.compare(caller, "(*Pool).SendBatch", statement, got)
	}
	if err := results.Close(); err != nil {
		r.fail(caller, "(*Pool).SendBatch", "the batch", err)
	}
}

// readBegin reads every statement in one transaction (*Pool).Begin opens.
func readBegin(r *rsRun, ctx context.Context, caller rsCaller, index int) {
	tx, err := r.request.Begin(ctx)
	if err != nil {
		r.fail(caller, "(*Pool).Begin", "begin", err)
		return
	}
	defer tx.Rollback(ctx)
	for _, statement := range r.statements {
		got, err := collect(tx.Query(ctx, statement.sql, statement.args...))
		if err != nil {
			r.fail(caller, "(*Pool).Begin", statement.name, err)
			return
		}
		r.tally.call(len(got), "(*Pool).Begin")
		r.compare(caller, "(*Pool).Begin", statement, got)
	}
	if err := tx.Commit(ctx); err != nil {
		r.fail(caller, "(*Pool).Begin", "commit", err)
	}
}

// readBeginTx counts a share of the secured tables and reads each search in one read-only
// repeatable-read transaction (*Pool).BeginTx opens, the vector search with HNSW's iterative scan
// as search.go sets it.
func readBeginTx(r *rsRun, ctx context.Context, caller rsCaller, index int) {
	tx, err := r.request.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		r.fail(caller, "(*Pool).BeginTx", "begin", err)
		return
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "set local hnsw.iterative_scan = relaxed_order"); err != nil {
		r.fail(caller, "(*Pool).BeginTx", "set hnsw.iterative_scan", err)
		return
	}
	for i, table := range r.securedTables() {
		if !takes(index, i, 2) {
			continue
		}
		var n int64
		if err := tx.QueryRow(ctx, countStatement(table), r.baselineOf(table.name)).Scan(&n); err != nil {
			r.fail(caller, "(*Pool).BeginTx", "count "+table.name, err)
			return
		}
		r.tally.call(1, "(*Pool).BeginTx")
		r.compareCount(caller, "(*Pool).BeginTx", r.listOf(table.name), n)
	}
	for _, statement := range r.statements {
		if statement.kind != "search" {
			continue
		}
		got, err := collect(tx.Query(ctx, statement.sql, statement.args...))
		if err != nil {
			r.fail(caller, "(*Pool).BeginTx", statement.name, err)
			return
		}
		r.tally.call(len(got), "(*Pool).BeginTx")
		r.compare(caller, "(*Pool).BeginTx", statement, got)
	}
	if err := tx.Commit(ctx); err != nil {
		r.fail(caller, "(*Pool).BeginTx", "commit", err)
	}
}

// readSideBySide reads a share of the table statements two at a time through
// store.ReadSideBySide, each read on a context of its own that store.ForConcurrentRead marks, and
// another share on a context the run marks with store.ForConcurrentRead itself.
func readSideBySide(r *rsRun, ctx context.Context, caller rsCaller, index int) {
	var statements []rsStatement
	for i, statement := range r.tableStatements() {
		if takes(index, i, 3) {
			statements = append(statements, statement)
		}
	}
	for i := 0; i < len(statements); i += 2 {
		pair := statements[i:min(i+2, len(statements))]
		reads := make([]func(context.Context) error, 0, len(pair))
		for _, statement := range pair {
			reads = append(reads, func(readCtx context.Context) error {
				got, err := collect(r.request.Query(readCtx, statement.sql, statement.args...))
				if err != nil {
					return fmt.Errorf("%s: %w", statement.name, err)
				}
				r.tally.call(len(got), "ReadSideBySide")
				r.compare(caller, "ReadSideBySide", statement, got)
				return nil
			})
		}
		if err := store.ReadSideBySide(ctx, reads...); err != nil {
			r.fail(caller, "ReadSideBySide", "a pair of reads", err)
		}
	}
	marked, err := store.ForConcurrentRead(ctx)
	if err != nil {
		r.fail(caller, "ForConcurrentRead", "mark", err)
		return
	}
	for i, statement := range r.tableStatements() {
		if !takes(index+1, i, 3) {
			continue
		}
		got, err := collect(r.request.Query(marked, statement.sql, statement.args...))
		if err != nil {
			r.fail(caller, "ForConcurrentRead", statement.name, err)
			continue
		}
		r.tally.call(len(got), "ForConcurrentRead")
		r.compare(caller, "ForConcurrentRead", statement, got)
	}
}

// readLockOwnerAndRead gets a share of the secured tables' sample rows through
// store.LockOwnerAndRead and store.LockOwnersAndRead, in one transaction (*Pool).Begin opens, each
// read behind the lock of the world's first project, and of its first two.
func readLockOwnerAndRead(r *rsRun, ctx context.Context, caller rsCaller, index int) {
	if len(r.world.projects) == 0 {
		return
	}
	owners := []store.Owner{store.ProjectOwner(r.world.projects[0].key)}
	if len(r.world.projects) > 1 {
		owners = append(owners, store.ProjectOwner(r.world.projects[1].key))
	}
	tx, err := r.request.Begin(ctx)
	if err != nil {
		r.fail(caller, "LockOwnerAndRead", "begin", err)
		return
	}
	defer tx.Rollback(ctx)
	for i, table := range r.securedTables() {
		if !takes(index, i, 2) {
			continue
		}
		list := r.listOf(table.name)
		for sample, identity := range r.samples(caller, table.name) {
			path := "LockOwnerAndRead"
			var got string
			var err error
			if (sample+i/2)%2 == 0 {
				err = store.LockOwnerAndRead(ctx, tx, owners[0], list.sql+" where "+table.identity+" = $1", []any{identity}, &got)
			} else {
				path = "LockOwnersAndRead"
				err = store.LockOwnersAndRead(ctx, tx, owners, list.sql+" where "+table.identity+" = $1", []any{identity}, &got)
			}
			var read []string
			switch {
			case errors.Is(err, pgx.ErrNoRows):
			case err != nil:
				r.fail(caller, path, "get "+table.name, err)
				return
			default:
				read = []string{got}
			}
			r.tally.call(len(read), path)
			r.compareOne(caller, path, list, identity, read)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		r.fail(caller, "LockOwnerAndRead", "commit", err)
	}
}

// readRunWrite reads every statement, counts each secured table and runs each table's exec through
// a write phase: store.RunWrite, whose batch queues each statement (Queue, QueueBuilt) and reads it
// back (Queued.Query, Queued.QueryRow, Queued.Exec); then each table statement again through a
// batch of the run's own that (*WriteBatch).Send sends.
func readRunWrite(r *rsRun, ctx context.Context, caller rsCaller, index int) {
	tx, err := r.request.Begin(ctx)
	if err != nil {
		r.fail(caller, "RunWrite", "begin", err)
		return
	}
	defer tx.Rollback(ctx)
	err = store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		for _, statement := range r.statements {
			batch.Queue(statement.name, statement.sql, statement.args...).Query(func(rows pgx.Rows) error {
				got, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					return err
				}
				r.tally.call(len(got), "RunWrite", "(*WriteBatch).Queue", "Queued.Query")
				r.compare(caller, "Queued.Query", statement, got)
				return nil
			})
		}
		for _, table := range r.securedTables() {
			list := r.listOf(table.name)
			baseline := r.baselineOf(table.name)
			batch.QueueBuilt("count "+table.name, countStatement(table), func() ([]any, error) { return []any{baseline}, nil }).QueryRow(func(row pgx.Row) error {
				var n int64
				if err := row.Scan(&n); err != nil {
					return err
				}
				r.tally.call(1, "(*WriteBatch).QueueBuilt", "Queued.QueryRow")
				r.compareCount(caller, "Queued.QueryRow", list, n)
				return nil
			})
			batch.Queue("exec "+table.name, execStatement(table), baseline).Exec(func(tag pgconn.CommandTag) error {
				r.tally.call(int(tag.RowsAffected()), "Queued.Exec")
				r.compareCount(caller, "Queued.Exec", list, tag.RowsAffected())
				return nil
			})
		}
		return nil
	})
	if err != nil {
		r.fail(caller, "RunWrite", "the write phase", err)
		return
	}
	var batch store.WriteBatch
	for _, statement := range r.tableStatements() {
		batch.Queue(statement.name, statement.sql, statement.args...).Query(func(rows pgx.Rows) error {
			got, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			r.tally.call(len(got), "(*WriteBatch).Send")
			r.compare(caller, "(*WriteBatch).Send", statement, got)
			return nil
		})
	}
	if err := batch.Send(ctx, tx); err != nil {
		r.fail(caller, "(*WriteBatch).Send", "the batch", err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		r.fail(caller, "RunWrite", "commit", err)
	}
}

// errRSBuildFailed is the failure a batch's building meets in readSendFailed.
var errRSBuildFailed = errors.New("the run's batch failed to build on purpose")

// readSendFailed queues every table statement and ends the batch through (*WriteBatch).SendFailed,
// which sends what was queued and answers the building's failure.
func readSendFailed(r *rsRun, ctx context.Context, caller rsCaller, index int) {
	tx, err := r.request.Begin(ctx)
	if err != nil {
		r.fail(caller, "(*WriteBatch).SendFailed", "begin", err)
		return
	}
	defer tx.Rollback(ctx)
	var batch store.WriteBatch
	for _, statement := range r.tableStatements() {
		batch.Queue(statement.name, statement.sql, statement.args...).Query(func(rows pgx.Rows) error {
			got, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			r.tally.call(len(got), "(*WriteBatch).SendFailed")
			r.compare(caller, "(*WriteBatch).SendFailed", statement, got)
			return nil
		})
	}
	if err := batch.SendFailed(ctx, tx, errRSBuildFailed); !errors.Is(err, errRSBuildFailed) {
		r.fail(caller, "(*WriteBatch).SendFailed", "the batch", fmt.Errorf("answers %v, not the building's failure", err))
	}
}

// readAsOwner reads a share of the table statements through store.AsOwner, in a transaction
// (*Pool).Begin opens under the viewer: as the owner, every row.
func readAsOwner(r *rsRun, ctx context.Context, caller rsCaller, index int) {
	tx, err := r.request.Begin(ctx)
	if err != nil {
		r.fail(caller, "AsOwner", "begin", err)
		return
	}
	defer tx.Rollback(ctx)
	err = store.AsOwner(ctx, tx, func(tx pgx.Tx) error {
		for i, statement := range r.tableStatements() {
			if !takes(index, i, 3) {
				continue
			}
			got, err := collect(tx.Query(ctx, statement.sql, statement.args...))
			if err != nil {
				return fmt.Errorf("%s: %w", statement.name, err)
			}
			r.tally.call(len(got), "AsOwner")
			r.compare(caller, "AsOwner", statement, got)
		}
		return nil
	})
	if err != nil {
		r.fail(caller, "AsOwner", "the owner read", err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		r.fail(caller, "AsOwner", "commit", err)
	}
}

// readAsOwnerIn reads a share of the table statements through store.AsOwnerIn on the request
// pool: as the owner, every row.
func readAsOwnerIn(r *rsRun, ctx context.Context, caller rsCaller, index int) {
	err := store.AsOwnerIn(ctx, r.request, func(q store.Queryer) error {
		for i, statement := range r.tableStatements() {
			if !takes(index+1, i, 3) {
				continue
			}
			got, err := collect(q.Query(ctx, statement.sql, statement.args...))
			if err != nil {
				return fmt.Errorf("%s: %w", statement.name, err)
			}
			r.tally.call(len(got), "AsOwnerIn")
			r.compare(caller, "AsOwnerIn", statement, got)
		}
		return nil
	})
	if err != nil {
		r.fail(caller, "AsOwnerIn", "the owner read", err)
	}
}

// readQueueAsOwner reads every table statement in an owner section of a write phase
// (store.QueueAsOwner): as the owner, every row.
func readQueueAsOwner(r *rsRun, ctx context.Context, caller rsCaller, index int) {
	tx, err := r.request.Begin(ctx)
	if err != nil {
		r.fail(caller, "QueueAsOwner", "begin", err)
		return
	}
	defer tx.Rollback(ctx)
	err = store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		store.QueueAsOwner(batch, func(batch *store.WriteBatch) {
			for _, statement := range r.tableStatements() {
				batch.Queue(statement.name, statement.sql, statement.args...).Query(func(rows pgx.Rows) error {
					got, err := pgx.CollectRows(rows, pgx.RowTo[string])
					if err != nil {
						return err
					}
					r.tally.call(len(got), "QueueAsOwner")
					r.compare(caller, "QueueAsOwner", statement, got)
					return nil
				})
			}
		})
		return nil
	})
	if err != nil {
		r.fail(caller, "QueueAsOwner", "the owner section", err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		r.fail(caller, "QueueAsOwner", "commit", err)
	}
}

// readAsksOutsideIndex counts the asks outside asks_anchor_artifact_id through
// (*Store).AsksOutsideAnchorArtifactIndex on a store of the request pool.
func readAsksOutsideIndex(r *rsRun, ctx context.Context, caller rsCaller, index int) {
	n, err := (&store.Store{Pool: r.request}).AsksOutsideAnchorArtifactIndex(ctx)
	if err != nil {
		r.fail(caller, "(*Store).AsksOutsideAnchorArtifactIndex", "count", err)
		return
	}
	r.tally.call(int(n), "(*Store).AsksOutsideAnchorArtifactIndex")
	for _, statement := range r.statements {
		if statement.name == "asks outside asks_anchor_artifact_id" {
			r.compareCount(caller, "(*Store).AsksOutsideAnchorArtifactIndex", statement, n)
		}
	}
}

// readRepoRenames reads the rename pairs through store.ReadRepoRenames on the request pool, each
// pair's old name a repo_projects row's own.
func readRepoRenames(r *rsRun, ctx context.Context, caller rsCaller, index int) {
	pairs, err := store.ReadRepoRenames(ctx, r.request)
	if err != nil {
		r.fail(caller, "ReadRepoRenames", "read", err)
		return
	}
	r.tally.call(len(pairs), "ReadRepoRenames")
	got := make([]string, 0, len(pairs))
	for _, pair := range pairs {
		got = append(got, pair.From)
	}
	r.compare(caller, "ReadRepoRenames", rsStatement{name: "the rename pairs of repo_projects", table: "repo_projects"}, got)
}
