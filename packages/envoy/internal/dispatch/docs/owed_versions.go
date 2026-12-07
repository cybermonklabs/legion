package docs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// OwedIndexAttempts is how many tries of its transaction a version write makes
// (WriteAfterPayingOwedBlockIndex), the first included, before it refuses with ErrBlockIndexOwed.
const OwedIndexAttempts = 3

// KeptDebt is the block index a version write's payment left owed on purpose, as the block-index
// reconciliation leaves it (WriteAfterPayingOwedBlockIndex): the document and its version whose
// index the pass left owed. The zero KeptDebt keeps none.
type KeptDebt struct {
	ArtifactID string
	Version    int
}

// ErrBlockIndexOwed refuses a version write whose document's latest version still owes its block
// index and which could not pay it first (BlockIndexOwedError): the payment failed, its read of
// whether the document owes an index or its pass, or each of OwedIndexAttempts tries found under
// its owner lock a version another write left owed. The requested next version was not written,
// and the same write is worth sending again; api answers it 409 EARLIER_VERSION_INDEX_OWED with
// Retry-After.
var ErrBlockIndexOwed = errors.New("an earlier version of the document still owes its block index")

// BlockIndexOwedError is ErrBlockIndexOwed for one document. A failed pass carries ArtifactID,
// Version and Cause, and a failed read of whether the document owes an index carries ArtifactID
// and Cause, with Version 0, since no version is known then; Cause is kept for Unwrap and operator
// logs and never rendered in Error. Raced tries that ran out carry ArtifactID alone: the document
// the last of OwedIndexAttempts tries found owing.
type BlockIndexOwedError struct {
	ArtifactID string
	Version    int
	Cause      error
}

func (e *BlockIndexOwedError) Error() string {
	switch {
	case e.Cause != nil && e.Version > 0:
		return fmt.Sprintf("version %d of document %s still owes its block index, which this write pays before it writes the next version, and the payment failed, so the next version was not written: send the write again",
			e.Version, e.ArtifactID)
	case e.Cause != nil:
		return fmt.Sprintf("this write could not read whether an earlier version of document %s still owes its block index, which it pays before it writes the next version, so the next version was not written: send the write again",
			e.ArtifactID)
	}
	return fmt.Sprintf("another write left document %s's latest version owing its block index at each of this write's %d tries, so the next version was not written: send the write again",
		e.ArtifactID, OwedIndexAttempts)
}

func (e *BlockIndexOwedError) Is(target error) bool { return target == ErrBlockIndexOwed }

func (e *BlockIndexOwedError) Unwrap() error { return e.Cause }

// WriteAfterPayingOwedBlockIndex runs write, one try of a version write's transaction from its
// begin to its answer, once the block index the document it writes still owes at its latest
// version is paid, and tries again while a try finds that debt, up to OwedIndexAttempts tries in
// all. A version of more than the bound's blocks (deferBlockIndexBlocks) leaves its blocks to the
// block-index reconciliation, and until a pass writes them the document owes that version's index.
// A write of the next version that wrote on over the debt would index its own version against the
// rows the index holds, the version's before, and its revision fence would clear the debt; or,
// past the bound itself, it would leave its own version owed, and the reconciliation indexes a
// document's latest version alone. Either way the owed version's blocks would never be recorded at
// their own number, its block mentions would date from a later version, and a block it added that
// the next version drops would have no text at all. So the version before the one the write makes
// is paid first, and only then is the write's version indexed or left owed.
//
// artifactID is the document the first try pays, or empty for a write that knows no document
// before its transaction opens, whose first try pays nothing. Each payment (payOwedBlockIndex)
// runs the reconciliation's own pass over an owed document (indexOwedDocument), in that pass's own
// transaction under the document owner's lock, which commits before write begins. The payment's
// transaction is its own because write's holds the owner's lock while it runs, and a payment inside
// it would wait for that lock on a second connection, which the pool refuses inside a request
// (store.ErrNestedAcquire).
//
// write is handed kept, the debt its payment left on purpose (below), and the zero KeptDebt
// otherwise. Once its own transaction holds the owner's lock of the document it writes, and before
// it writes anything, write reads whether that document's latest version owes its index and is not
// the version kept names (OwesBlockIndex): another write may have committed an owed version since
// the payment, after a payment that kept a debt too, and a try that paid nothing, or paid another
// document, may find there one that owes. A try that finds such a debt rolls back without
// answering and returns that document as owed, which the next try pays first. A try that answers,
// with its write or with a refusal or an error of its own, returns owed empty, and the loop ends.
// Where each of OwedIndexAttempts tries found a debt, the write is refused with a
// BlockIndexOwedError naming the document the last try found. A payment that fails, including its
// first read, refuses the write with a BlockIndexOwedError before the try it comes before.
//
// Each payment commits outside any keyed request's commit mark (store.WithoutBeforeCommit).
// An already-committed payment stands even if write is later refused or fails before its commit.
//
// The pass leaves owed what the reconciliation leaves owed, and write is handed that version as
// kept. A document whose live text is ahead of its latest version and differs from it is paid once
// a version holds that text, which this write may be, so the write goes on; one holding an element
// this build cannot read can never be paid by this build, and the write meets the refusal every
// write of such a document meets (applyLiveOperation's ErrDocNewerContent), so the document and its
// versions stay as they were. payOwedVersion logs either. A document that owes nothing costs one
// read and no lock before write, and one indexed read under write's lock. ctx's end is answered as
// its error. The faults a test arms on one document's writes, and the hook it runs before each try,
// are in testhooks_owed_versions.go.
func (s *Service) WriteAfterPayingOwedBlockIndex(ctx context.Context, artifactID string, write func(kept KeptDebt) (owed string)) error {
	document := artifactID
	for attempt := 1; attempt <= OwedIndexAttempts; attempt++ {
		if s.hooks.owedVersionFaulted(document, FaultPaidInside) {
			write(KeptDebt{})
			return nil
		}
		var kept KeptDebt
		if document != "" {
			var err error
			if kept, err = s.payOwedBlockIndex(ctx, document); err != nil {
				var failed *BlockIndexOwedError
				if ctx.Err() != nil || !s.hooks.owedVersionFaulted(document, FaultGoneOn) || !errors.As(err, &failed) {
					return err
				}
				kept = KeptDebt{ArtifactID: document, Version: failed.Version}
			}
		}
		s.hooks.beforeOwedVersionTry(document)
		owed := write(kept)
		if owed == "" {
			return nil
		}
		s.log().Info("dispatch: a version write found an earlier version owing its block index under its owner lock and rolled back",
			"artifact", owed, "attempt", attempt, "attempts", OwedIndexAttempts)
		document = owed
	}
	s.log().Warn("dispatch: a version write was refused: another write left an earlier version owing its block index at each of its tries",
		"artifact", document, "attempts", OwedIndexAttempts)
	return &BlockIndexOwedError{ArtifactID: document}
}

// OwesBlockIndex reports, in tx, the transaction of a version write that holds the document
// owner's lock and has written nothing yet, whether document artifactID's latest version owes its
// block index (owedVersionStatement), and is not the version kept names, the debt the write's
// payment left on purpose (WriteAfterPayingOwedBlockIndex). A write reads it for the document it
// writes under that lock, which may be another than the one its payment paid. Every writer of a
// version takes that lock before it inserts the version, so what this reads stands until the write
// commits.
// Under FaultPaidInside it makes the write's payment first, here, inside the write's transaction
// (payOwedBlockIndexInsideForTest).
func (s *Service) OwesBlockIndex(ctx context.Context, tx pgx.Tx, artifactID string, kept KeptDebt) (bool, error) {
	if err := s.payOwedBlockIndexInsideForTest(ctx, artifactID); err != nil {
		return false, err
	}
	document, owed, err := s.owedVersionIn(ctx, tx, artifactID)
	if err != nil || !owed {
		return false, err
	}
	return KeptDebt{ArtifactID: document.id, Version: document.version} != kept, nil
}

// payOwedBlockIndex is the payment WriteAfterPayingOwedBlockIndex makes before each try that has
// a document to pay: the read of whether the document owes an index (owedVersion) and, where it
// does, the pass that pays it (payOwedVersion). It answers the debt the pass left on purpose, as
// the reconciliation leaves it, which the write goes on over, and the zero KeptDebt where it left
// none. A read that fails is a payment that fails: it is logged and answers a BlockIndexOwedError
// with its cause and no version, and ctx's end answers its error.
func (s *Service) payOwedBlockIndex(ctx context.Context, artifactID string) (KeptDebt, error) {
	document, owed, err := s.owedVersion(ctx, artifactID)
	if err != nil {
		if ctx.Err() != nil {
			return KeptDebt{}, ctx.Err()
		}
		s.log().Error("dispatch: a version write could not read whether an earlier version owes its block index",
			"artifact", artifactID, "error", err)
		return KeptDebt{}, &BlockIndexOwedError{ArtifactID: artifactID, Cause: err}
	}
	if !owed {
		return KeptDebt{}, nil
	}
	kept, err := s.payOwedVersion(ctx, document)
	if err != nil || !kept {
		return KeptDebt{}, err
	}
	return KeptDebt{ArtifactID: document.id, Version: document.version}, nil
}

// owedVersionStatement reads the latest markdown version of document $1 while the document owes
// a block index as the block-index reconciliation lists it (owedDocuments): its row's version
// null, or a mark of this build's that a build of the marking rule $2 lists (refs.OwedMarkListed),
// the condition indexOwedDocument reads again under the owner's lock. A document that owes none
// reads no row. The row is read by its key, and the version through artifact_versions' own.
var owedVersionStatement = `
	select coalesce((select max(v.number) from artifact_versions v
	                 where v.artifact_id = b.artifact_id and v.markdown is not null), 0)
	from document_block_versions b
	where b.artifact_id = $1::uuid and (b.version is null or ` + refs.OwedMarkListed("b", "$2::integer") + `)`

// owedVersion is document artifactID as the block-index reconciliation would list it, with its
// latest markdown version, while it owes a block index (owedVersionStatement), and false where it
// owes none or holds no markdown version, which has nothing to index. It reads on the pool, with no
// lock and no transaction; the pass that pays reads both again under the owner's lock.
func (s *Service) owedVersion(ctx context.Context, artifactID string) (owedDocument, bool, error) {
	return s.owedVersionIn(ctx, s.store.Pool, artifactID)
}

// owedVersionIn is owedVersion read through q: the pool, or a write's own transaction.
func (s *Service) owedVersionIn(ctx context.Context, q Queryer, artifactID string) (owedDocument, bool, error) {
	document := owedDocument{id: artifactID}
	err := q.QueryRow(ctx, owedVersionStatement, artifactID, s.markingRule).Scan(&document.version)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return owedDocument{}, false, nil
	case err != nil:
		return owedDocument{}, false, fmt.Errorf("read whether %s owes a block index: %w", artifactID, err)
	}
	return document, document.version > 0, nil
}

// payOwedVersion pays the block index document owes at its latest version through the
// reconciliation's pass (indexOwedDocument), and logs what it did: the version paid and how long
// the payment took, or a document the pass leaves owed and why. kept says the pass left the debt
// as the reconciliation leaves it: the live text ahead of the version, or an element this build
// cannot read. A pass that fails answers a BlockIndexOwedError, and ctx's end its error.
func (s *Service) payOwedVersion(ctx context.Context, document owedDocument) (kept bool, err error) {
	started := time.Now()
	// Outside the commit step a keyed request's context carries (store.WithoutBeforeCommit): the
	// payment commits the earlier version's owed block index before the requested version exists,
	// so a mark taken here would answer a retry after a failure before the requested write's
	// commit with KEY_COMMITTED for a version nobody wrote.
	indexed, liveAhead, err := s.indexOwedDocument(store.WithoutBeforeCommit(ctx), document, nil)
	switch {
	case ctx.Err() != nil:
		return false, ctx.Err()
	case errors.Is(err, ErrDocNewerContent):
		s.log().Warn("dispatch: a version write skips the payment of the block index an earlier version owes: the document holds an element this build cannot read, which the write's own rules refuse",
			"artifact", document.id, "version", document.version, "error", err)
		return true, nil
	case err != nil:
		s.log().Error("dispatch: a version write could not pay the block index an earlier version owes",
			"artifact", document.id, "version", document.version, "error", err)
		return false, &BlockIndexOwedError{ArtifactID: document.id, Version: document.version, Cause: err}
	case liveAhead:
		s.log().Info("dispatch: a version write goes on over the block index an earlier version owes: the document's live text is ahead of that version",
			"artifact", document.id, "version", document.version)
		return true, nil
	case indexed:
		s.log().Info("dispatch: a version write paid the block index an earlier version owed",
			"artifact", document.id, "version", document.version, "seconds", time.Since(started).Seconds())
	}
	return false, nil
}
