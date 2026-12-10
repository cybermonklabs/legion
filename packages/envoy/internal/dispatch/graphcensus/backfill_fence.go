package graphcensus

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ownersRead reads on q the owner rows a backfill batch's transaction takes first: its documents'
// (documentOwners), its objects' (objectOwners), its comments' (commentOwners) or its stale
// lenses' issues. Each takes its owners off the rows themselves, so a row gone since its batch was
// read names no owner.
type ownersRead func(ctx context.Context, q store.Queryer) (events.OwnerRows, error)

// heldLock is a backfill batch's own first lock calls, run in its transaction: they read the
// batch's owner rows again in it and lock them (events.LockOwnerRows) only where held, the owners
// the transaction holds from before it began, names every one (lockHeld), and answer
// store.ErrHoldStale otherwise, having locked none.
type heldLock func(ctx context.Context, tx pgx.Tx, held events.OwnerRows) error

// heldBatchAttempts is how many transactions beginHeldBatch begins before it answers the last
// one's store.ErrHoldStale.
const heldBatchAttempts = 3

// beginHeldBatch begins a backfill batch's transaction holding, before it begins, the owner rows
// read answers on the pool (events.OwnerRows.Hold, store.Pool.BeginHolding), and runs lock in it,
// the batch's own first lock calls, which the hold grants at once: so the batch waits for no writer
// of an owner inside its transaction. A lock that finds an owner the hold does not cover - a
// document an issue took between the two reads - rolls the transaction back (store.ErrHoldStale),
// and the batch is read, held and locked again, at most heldBatchAttempts times in all. Any other
// error of the read, the begin or lock is answered as it is. A nil read begins a plain transaction,
// for a batch that takes no owner lock.
func beginHeldBatch(ctx context.Context, database *store.Store, read ownersRead, lock heldLock) (pgx.Tx, error) {
	if read == nil {
		return database.Pool.Begin(ctx)
	}
	for attempt := 1; ; {
		held, err := read(ctx, database.Pool)
		if err != nil {
			return nil, err
		}
		tx, err := database.Pool.BeginHolding(ctx, pgx.TxOptions{}, held.Hold())
		if err != nil {
			return nil, err
		}
		if err = lock(ctx, tx, held); err == nil {
			return tx, nil
		}
		_ = tx.Rollback(ctx)
		if busy, ok := store.BusyOf(ctx, err); ok {
			if err := busy.Wait(ctx, database.Pool); err != nil {
				return nil, err
			}
			continue
		}
		if attempt == heldBatchAttempts || !errors.Is(err, store.ErrHoldStale) {
			return nil, err
		}
		attempt++
	}
}

// holding begins each of its transactions on pool holding hold first (store.Pool.BeginHolding),
// for pgx.BeginFunc: a pass whose owner it knows from its own input, before it reads anything.
type holding struct {
	pool *store.Pool
	hold store.HoldStep
}

func (h holding) Begin(ctx context.Context) (pgx.Tx, error) {
	return h.pool.BeginHolding(ctx, pgx.TxOptions{}, h.hold)
}

// inHeldBatch runs write in a transaction of its own, as pgx.BeginFunc does, whose first locks are
// lock's, held before it begins (beginHeldBatch).
func inHeldBatch(ctx context.Context, database *store.Store, read ownersRead, lock heldLock, write func(pgx.Tx) error) error {
	tx, err := beginHeldBatch(ctx, database, read, lock)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := write(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// lockHeld takes the owner rows of owners, each once, in owner key order (events.LockOwnerRows),
// where held names every one of them, which a held transaction takes at once; otherwise it answers
// store.ErrHoldStale and locks none.
func lockHeld(ctx context.Context, tx pgx.Tx, held, owners events.OwnerRows) error {
	for key := range owners {
		if _, ok := held[key]; !ok {
			return fmt.Errorf("%w: the batch stands under the owners %v, and stood under %v before its transaction", store.ErrHoldStale, ownerKeys(owners), ownerKeys(held))
		}
	}
	return events.LockOwnerRows(ctx, tx, owners)
}

// ownerKeys is the owner keys of owners, sorted, as an error names them.
func ownerKeys(owners events.OwnerRows) []string {
	keys := make([]string, 0, len(owners))
	for key := range owners {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

// lockBlockDocuments takes the locks the fence's writers hold while they write a document's blocks
// or its block references, in the order R23 gives and docs' indexOwedDocument takes them for one
// document: the document's owner lock (store.LockOwner), then its document_block_versions row
// `for no key update`. The owners are held before the transaction begins (blockDocumentOwners,
// beginHeldBatch), and taken here only where held covers them (lockHeld).
//
// Over several documents it takes every owner lock first, each once, in the order of its owner
// key (events.LockOwnerRows): the one order over owners, in which events.Broker.LockOwners takes
// the owners of several events, "artifact:<id>" for a document no issue owns before
// "issue:<key>". Only then does it take each document's document_block_versions row, in document
// id order. Taking one document's owner lock and fence row before the next document's owner would
// put an issue at a different place for each set of its documents: a batch over two documents of
// two issues whose ids sort the other way round from their owner keys, and a transaction that
// appends events under both, could each hold the owner lock the other waits for.
//
// A document deleted since its batch was read has no owner left to read, and its block rows and
// its document_block_versions row went with it (each cascades from artifacts), so there is
// nothing of it to lock. It sorts documents in place but does not compact the slice: the owner
// read reuses every id on a retry, and compaction would zero duplicate entries in its tail.
func lockBlockDocuments(ctx context.Context, tx pgx.Tx, held events.OwnerRows, documents []string) error {
	slices.Sort(documents)
	if err := lockDocumentOwners(ctx, tx, held, `id = any($1::uuid[])`, documents); err != nil {
		return err
	}
	for index, document := range documents {
		if index > 0 && document == documents[index-1] {
			continue
		}
		if _, err := tx.Exec(ctx, `
			select 1 from document_block_versions where artifact_id = $1 for no key update
		`, document); err != nil {
			return fmt.Errorf("lock the block index row of document %s: %w", document, err)
		}
	}
	return nil
}

// blockDocumentOwners is the read of the owner rows lockBlockDocuments takes for documents, which
// the batch holds before its transaction begins (beginHeldBatch).
func blockDocumentOwners(documents []string) ownersRead {
	return func(ctx context.Context, q store.Queryer) (events.OwnerRows, error) {
		return documentOwners(ctx, q, `id = any($1::uuid[])`, documents)
	}
}

// heldBlockDocuments is lockBlockDocuments of documents, as a held batch's lock (beginHeldBatch).
// The captured slice keeps every id for the owner read on each retry (blockDocumentOwners).
func heldBlockDocuments(documents []string) heldLock {
	return func(ctx context.Context, tx pgx.Tx, held events.OwnerRows) error {
		return lockBlockDocuments(ctx, tx, held, documents)
	}
}

// lockDocumentOwners takes the owner row of each document whose artifacts row where picks, an SQL
// predicate over artifacts with $1 bound to documents: each once, in the order of its owner key
// (events.LockOwnerRows), the one order over owner rows, where held covers them (lockHeld). A
// document no row is left of has no owner row to take.
func lockDocumentOwners(ctx context.Context, tx pgx.Tx, held events.OwnerRows, where string, documents []string) error {
	owners, err := documentOwners(ctx, tx, where, documents)
	if err != nil {
		return err
	}
	return lockHeld(ctx, tx, held, owners)
}

// documentOwners is the owner row of each document whose artifacts row where picks, read on q, as
// lockDocumentOwners reads it.
func documentOwners(ctx context.Context, q store.Queryer, where string, documents []string) (events.OwnerRows, error) {
	rows, err := q.Query(ctx, `
		select id::text, coalesce(issue_key, '') from artifacts where `+where, documents)
	if err != nil {
		return nil, fmt.Errorf("load the owners of a batch's documents: %w", err)
	}
	owned, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([2]string, error) {
		var document [2]string
		err := row.Scan(&document[0], &document[1])
		return document, err
	})
	if err != nil {
		return nil, fmt.Errorf("load the owners of a batch's documents: %w", err)
	}
	owners := events.OwnerRows{}
	for _, document := range owned {
		owners.Add(document[1], document[0])
	}
	return owners, nil
}
