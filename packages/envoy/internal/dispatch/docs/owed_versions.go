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

// OwedIndexAttempts is how many times a version write pays the block index its document's
// latest version owes and tries its own transaction (WriteAfterPayingOwedBlockIndex) before it
// refuses with ErrBlockIndexOwed: each try after the first means another write committed a
// version that owes its index between this one's payment and its owner lock.
const OwedIndexAttempts = 3

// ErrBlockIndexOwed refuses a version write whose document's latest version still owes its block
// index and which could not pay it first (BlockIndexOwedError): the pass that pays failed, or
// another write committed an owed version after each of OwedIndexAttempts payments. The requested
// next version was not written, and the same write is worth sending again; api answers it 409
// EARLIER_VERSION_INDEX_OWED with Retry-After.
var ErrBlockIndexOwed = errors.New("an earlier version of the document still owes its block index")

// BlockIndexOwedError is ErrBlockIndexOwed for one document. A failed payment carries ArtifactID,
// Version and Cause (retained for Unwrap and operator logs, never rendered in Error); exhausted
// raced tries carry ArtifactID and Attempts.
type BlockIndexOwedError struct {
	ArtifactID string
	Version    int
	Attempts   int
	Cause      error
}

func (e *BlockIndexOwedError) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("version %d of document %s still owes its block index, which this write pays before it writes the next version, and the payment failed, so the next version was not written: send the write again",
			e.Version, e.ArtifactID)
	}
	return fmt.Sprintf("another write left document %s's latest version owing its block index after each of this write's %d payments of it, so the next version was not written: send the write again",
		e.ArtifactID, e.Attempts)
}

func (e *BlockIndexOwedError) Is(target error) bool { return target == ErrBlockIndexOwed }

func (e *BlockIndexOwedError) Unwrap() error { return e.Cause }

// WriteAfterPayingOwedBlockIndex runs write, one try of a version write's transaction from its
// begin to its commit, once the block index that document artifactID's latest version still owes
// is paid: api's edit routes (applyEdits, ApplyOps then SnapshotVersion or NamedVersion) and its
// upload of a document that exists (storeArtifact, WriteDocumentText) run their transaction
// through it. A version of more than the bound's blocks (deferBlockIndexBlocks) leaves its blocks
// to the block-index reconciliation, and until a pass writes them the document owes that version's
// index. A write of the next version that wrote on over the debt would index its own version
// against the rows the index holds, the version's before, and its revision fence would clear the
// debt; or, past the bound itself, it would leave its own version owed, and the reconciliation
// indexes a document's latest version alone. Either way the owed version's blocks would never be
// recorded at their own number, its block mentions would date from a later version, and a block it
// added that the next version drops would have no text at all. So the version before the one the
// write makes is paid first, and only then is the write's version indexed or left owed.
//
// Each try pays first (payOwedBlockIndex), through the reconciliation's own pass over an owed
// document (indexOwedDocument), in that pass's own transaction under the document owner's lock,
// which commits before write begins. The payment's transaction is its own because write's holds
// the owner's lock while it runs, and a payment inside it would wait for that lock on a second
// connection, which the pool refuses inside a request (store.ErrNestedAcquire). write is then
// handed check: once its own transaction holds the owner's lock, and before it writes anything, it
// asks whether the document still owes its index (OwesBlockIndex), as another write may have
// committed an owed version since the payment, and where it does it rolls back and answers raced
// true, and the next try pays again. A write that finds no debt runs to its end and answers false.
// After OwedIndexAttempts raced tries, or a payment that fails, the requested next version is not
// written and the answer is a BlockIndexOwedError (ErrBlockIndexOwed); write has written no answer
// of its own then. Each maintenance payment commits in its own transaction ahead of write and
// outside any keyed request's commit mark (store.WithoutBeforeCommit), so an already-committed
// payment stands even if write is later refused or fails before its own commit.
//
// The pass leaves owed what the reconciliation leaves owed, and the write is left to its own rules
// with check false. A document whose live text is ahead of its latest version and differs from it
// is paid once a version holds that text, which this write may be, so the write goes on; one
// holding an element this build cannot read can never be paid by this build, and the write meets
// the refusal every write of such a document meets (applyLiveOperation's ErrDocNewerContent), so
// the document and its versions stay as they were. payOwedVersion logs either. A document that owes
// nothing costs one read and no lock before write, and one indexed read under write's lock. ctx's
// end is answered as its error. Test controls and per-document faults are in
// testhooks_owed_versions.go.
func (s *Service) WriteAfterPayingOwedBlockIndex(ctx context.Context, artifactID string, write func(check bool) (raced bool)) error {
	control := s.hooks.owedVersionControl()
	switch {
	case control == OwedVersionUnpaid:
		write(false)
		return nil
	case control == OwedVersionPaidAfter:
		if err := s.keepOwedBlockIndexForAfterCommit(ctx, artifactID); err != nil {
			return err
		}
		write(false)
		return nil
	case s.hooks.owedVersionFaulted(artifactID, FaultPaidInside):
		write(true)
		return nil
	}
	goneOn := control == OwedVersionGoneOn || s.hooks.owedVersionFaulted(artifactID, FaultGoneOn)
	for attempt := 1; attempt <= OwedIndexAttempts; attempt++ {
		kept, err := s.payOwedBlockIndex(ctx, artifactID)
		if err != nil {
			if !goneOn || ctx.Err() != nil {
				return err
			}
			kept = true
		}
		s.hooks.owedIndexPaymentMade(artifactID)
		if !write(!kept && control != OwedVersionUnchecked) {
			return nil
		}
		s.log().Info("dispatch: a version write found an earlier version owing its block index under its owner lock after its payment and rolled back",
			"artifact", artifactID, "attempt", attempt, "attempts", OwedIndexAttempts)
	}
	s.log().Warn("dispatch: a version write was refused: another write left an earlier version owing its block index after each of its payments",
		"artifact", artifactID, "attempts", OwedIndexAttempts)
	return &BlockIndexOwedError{ArtifactID: artifactID, Attempts: OwedIndexAttempts}
}

// OwesBlockIndex reports, in tx, the transaction of a version write that holds the document
// owner's lock and has written nothing yet, whether document artifactID's latest version still
// owes its block index (owedVersionStatement): the check WriteAfterPayingOwedBlockIndex hands a
// write. Every writer of a version takes that lock before it inserts the version, so what this
// reads stands until the write commits. Under FaultPaidInside it makes the write's payment first,
// here, inside the write's transaction (payOwedBlockIndexInsideForTest).
func (s *Service) OwesBlockIndex(ctx context.Context, tx pgx.Tx, artifactID string) (bool, error) {
	if err := s.payOwedBlockIndexInsideForTest(ctx, artifactID); err != nil {
		return false, err
	}
	_, owed, err := s.owedVersionIn(ctx, tx, artifactID)
	return owed, err
}

// payOwedBlockIndex is the payment WriteAfterPayingOwedBlockIndex makes before each try: the read
// of whether the document owes an index (owedVersion) and, where it does, the pass that pays it
// (payOwedVersion). kept says the pass left the debt on purpose, as the reconciliation leaves it,
// and the write goes on over it.
func (s *Service) payOwedBlockIndex(ctx context.Context, artifactID string) (kept bool, err error) {
	document, owed, err := s.owedVersion(ctx, artifactID)
	if err != nil || !owed {
		return false, err
	}
	return s.payOwedVersion(ctx, document)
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
