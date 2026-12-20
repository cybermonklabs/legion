package docs

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// historyFloorOf is the SQL expression for the floor of the document whose id the SQL expression
// artifact names: the lowest version of its stored history a reader reads, 0 where no rebuild set
// one (doc_history_floors, 20261220170000_doc_history_floors). A rebuild writes its seed at a
// version above every stored one and sets the floor to it (RebuildTx), so the rows below it are
// the history it replaced, which stand until the deleter reaches them (deleteSupersededHistory).
// Every statement that reads a document's doc_updates rows reads only those at or above it.
func historyFloorOf(artifact string) string {
	return `coalesce((select f.floor from doc_history_floors f where f.artifact_id = ` + artifact + `), 0)`
}

// historyFloor is historyFloorOf the document $1 names, as a constant for the statements that are.
const historyFloor = `coalesce((select f.floor from doc_history_floors f where f.artifact_id = $1), 0)`

// supersededHistoryBatchBytes and supersededHistoryBatchRows bound one batch of the deleter of the
// history rebuilds supersede (deleteSupersededBatch). A delete reads and deletes every TOAST chunk
// of a row's bytes, and cold that costs about what reading them does: the delete of a decode-cap
// history of 126 rows and 27,967,738 bytes, its shared buffers emptied first, read 3,598 pages and
// ran 241 ms, 2.712 s charged at 687 us a page read, about 97 ms a MB. A batch of 16 MiB is then
// about 1.6 s charged, and its row bound keeps the heap pages and index entries of many small rows
// to at most 1,000 pages, 0.7 s, so a batch stays well within 5 s cold. A row larger than the byte
// bound is a batch alone.
const (
	supersededHistoryBatchBytes = 16 << 20
	supersededHistoryBatchRows  = 1000
)

// supersededDocumentsPage bounds a page of supersededDocumentsStatement: its floors' rows and one
// index probe of doc_updates each, about 1,000 pages cold at most, 0.7 s charged at 687 us a page,
// since a floor stays once its document's superseded rows are gone and the table grows with every
// document ever rebuilt.
const supersededDocumentsPage = 1000

// supersededDocumentsStatement is the page of the floors after the document $1, in document
// order, at most $2 of them, each with whether its document still has stored rows below it: the
// documents whose superseded history the deleter has not yet deleted whole.
const supersededDocumentsStatement = `
	select f.artifact_id::text, f.floor,
		exists (select 1 from doc_updates u where u.artifact_id = f.artifact_id and u.version < f.floor)
	from doc_history_floors f
	where f.artifact_id > $1::uuid
	order by f.artifact_id
	limit $2`

// deleteSupersededBatchStatement deletes one batch of the rows of the document $1 below the floor
// $2: of its at most $4 lowest such rows, the first and as many more as keep the batch within $3
// bytes, by primary key, so the batch reads its own rows alone. It answers how many rows and bytes
// it deleted. It takes its rows with FOR UPDATE SKIP LOCKED, so two deleters at once delete apart
// and neither waits for the other's rows. octet_length reads a TOASTed update's size from its
// pointer, so choosing the batch reads none of its bytes. Every row below a floor is a version no
// reader reads and no writer writes (historyFloorOf), so no row it takes is one another
// transaction holds but a deleter's.
const deleteSupersededBatchStatement = `
	with locked as (
		select version, octet_length(update)::bigint as bytes
		from doc_updates
		where artifact_id = $1 and version <= $2
		order by version
		limit $4
		for update skip locked
	), chosen as (
		select version from (
			select version, bytes, sum(bytes) over (order by version) - bytes as before from locked
		) sized
		where before = 0 or before + bytes <= $3
	), deleted as (
		delete from doc_updates
		where artifact_id = $1 and version <= $2 and version = any(array(select version from chosen))
		returning octet_length(update)::bigint as bytes
	)
	select count(*), coalesce(sum(bytes), 0)::bigint from deleted`

// deleteSupersededBatch deletes one batch of the history below artifactID's floor on pool
// (deleteSupersededBatchStatement), in a transaction of its own, and answers how many rows and
// bytes it deleted: no row when none was left to it.
func deleteSupersededBatch(ctx context.Context, pool *pgxpool.Pool, artifactID string, floor, bytes int64) (int64, int64, error) {
	var rows, deleted int64
	if err := pool.QueryRow(ctx, deleteSupersededBatchStatement, artifactID, floor, bytes, supersededHistoryBatchRows).Scan(&rows, &deleted); err != nil {
		return 0, 0, fmt.Errorf("delete a batch of superseded document history: %w", err)
	}
	return rows, deleted, nil
}

// supersededDocument is a document with rows below its floor (supersededDocumentsStatement).
type supersededDocument struct {
	artifactID string
	floor      int64
}

// deleteSupersededHistory deletes the history rebuilds superseded, document after document and
// batch after batch (deleteSupersededBatch) on the compaction pool, until none is left, ctx ends or
// the service stops accepting work, and answers how many rows and bytes it deleted. A batch that
// does not commit, its process ended or its statement failed, deletes nothing, and every row a pass
// leaves stays below its floor, which no reader reads, until the next pass: the next rebuild's
// (deleteSupersededLater), the next compaction sweep's (compactionSweepPass), which runs as a
// process starts, or the rollback's (DrainHistoryFloors).
func (s *Service) deleteSupersededHistory(ctx context.Context) (int64, int64, error) {
	pool, err := s.store.Pool.Compaction()
	if err != nil {
		return 0, 0, err
	}
	budget := s.supersededBatchBytes
	if budget <= 0 {
		budget = supersededHistoryBatchBytes
	}
	return deleteSuperseded(ctx, pool, budget, func() bool { return s.stopping.Load() })
}

// deleteSuperseded is deleteSupersededHistory on pool, with batches of budget bytes, until stop
// answers true.
func deleteSuperseded(ctx context.Context, pool *pgxpool.Pool, budget int64, stop func() bool) (int64, int64, error) {
	var deletedRows, deletedBytes int64
	after := "00000000-0000-0000-0000-000000000000"
	for {
		documents, read, err := supersededDocuments(ctx, pool, after)
		if err != nil {
			return deletedRows, deletedBytes, err
		}
		for _, document := range documents {
			for !stop() && ctx.Err() == nil {
				batchRows, batchBytes, err := deleteSupersededBatch(ctx, pool, document.artifactID, document.floor, budget)
				if err != nil {
					return deletedRows, deletedBytes, err
				}
				if batchRows == 0 {
					break
				}
				deletedRows += batchRows
				deletedBytes += batchBytes
			}
		}
		if read < supersededDocumentsPage || stop() || ctx.Err() != nil {
			return deletedRows, deletedBytes, ctx.Err()
		}
		after = documents[len(documents)-1].artifactID
	}
}

// supersededDocuments reads the page of floors after the document after
// (supersededDocumentsStatement), and answers the documents of that page with rows below their
// floor, the page's last document always among them so the next page reads on from it, and how
// many floors the page read.
func supersededDocuments(ctx context.Context, pool *pgxpool.Pool, after string) ([]supersededDocument, int, error) {
	rows, err := pool.Query(ctx, supersededDocumentsStatement, after, supersededDocumentsPage)
	if err != nil {
		return nil, 0, fmt.Errorf("list the documents with superseded history: %w", err)
	}
	defer rows.Close()
	var documents []supersededDocument
	read := 0
	for rows.Next() {
		var document supersededDocument
		var superseded bool
		if err := rows.Scan(&document.artifactID, &document.floor, &superseded); err != nil {
			return nil, 0, fmt.Errorf("read a document with superseded history: %w", err)
		}
		read++
		if superseded || read == supersededDocumentsPage {
			documents = append(documents, document)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("list the documents with superseded history: %w", err)
	}
	return documents, read, nil
}

// DrainHistoryFloors deletes every row below a document's floor on pool, batch after batch, until
// none is left or ctx ends, and answers how many rows and bytes it deleted. It is the rollback's
// step (envoy-dispatch history-floor-drain), run with the application stopped before a release
// that reads no floor starts: that release reads every stored row of a document, and once this
// has ended no row below a floor is left for it to read. A run that ctx or a failure ends deletes
// whole batches only, and the next run goes on from what it left.
func DrainHistoryFloors(ctx context.Context, pool *pgxpool.Pool) (int64, int64, error) {
	var rows, bytes int64
	for {
		passRows, passBytes, err := deleteSuperseded(ctx, pool, supersededHistoryBatchBytes, func() bool { return false })
		rows += passRows
		bytes += passBytes
		if err != nil || passRows == 0 {
			return rows, bytes, err
		}
	}
}

// deleteSupersededLater runs deleteSupersededHistory on a goroutine of its own, outside every
// transaction and lock, once a rebuild's transaction has committed (Ledger.Commit). One runs at a
// time in a process: a rebuild that commits while it runs has it make one more pass, which finds
// that rebuild's rows. It is counted in supersededDeletes, which Shutdown joins, and stops at its
// batch once the service stops accepting work.
func (s *Service) deleteSupersededLater() {
	s.supersededMu.Lock()
	defer s.supersededMu.Unlock()
	if s.holdSupersededDeletes {
		return
	}
	if s.supersededRunning {
		s.supersededAgain = true
		return
	}
	if !s.admit(&s.supersededDeletes) {
		return
	}
	s.supersededRunning = true
	go s.runSupersededDeletes()
}

func (s *Service) runSupersededDeletes() {
	defer s.supersededDeletes.Done()
	for {
		s.logSupersededDeletes(s.deleteSupersededHistory(context.Background()))
		s.supersededMu.Lock()
		if !s.supersededAgain || s.stopping.Load() {
			s.supersededRunning = false
			s.supersededMu.Unlock()
			return
		}
		s.supersededAgain = false
		s.supersededMu.Unlock()
	}
}

// logSupersededDeletes logs what a pass of deleteSupersededHistory deleted, and its failure.
func (s *Service) logSupersededDeletes(rows, bytes int64, err error) {
	if rows > 0 {
		s.log().Info("dispatch: deleted the history rebuilds superseded", "rows", rows, "bytes", bytes)
	}
	if err != nil {
		s.log().Warn("dispatch: the history rebuilds superseded stays below its floors for the next pass", "error", LoggedFault(err))
	}
}
