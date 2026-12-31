package docs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const (
	// defaultBlockBatchSize is the most rows and links that an early batch of a pass writes. The last one
	// also writes what no early batch may.
	defaultBlockBatchSize = 2000
	// defaultBlockPassRun is the time after which a run for one document lets the loop go on to the
	// others.
	defaultBlockPassRun = 30 * time.Second
	// overtakenReadsBeforeLock is how many reads in a row a newer version may make useless before the
	// pass reads the document under the owner's lock, where no version can come in between. Each such
	// read takes one off, until a batch without one is at least half full: beside a quick writer the
	// other reads write less than the edits add, and the pass would not end.
	overtakenReadsBeforeLock = 3
	// lockedBatchTime is what that read and the batch after it are to take together.
	lockedBatchTime = 2500 * time.Millisecond
	// blockPassStateIdle is when the state of a pass goes that no run came back to: no pass sees that
	// a document was retired, or that another process finished its index.
	blockPassStateIdle = time.Hour
)

// errPassUnfinished says that a run for one document ended before its pass did. The batches that it
// committed stand, and the next run goes on from them.
var errPassUnfinished = errors.New("the block index pass of the document is not finished")

// storedText is how the text that a pass read stands to the text of the version it indexes.
type storedText int

const (
	textSame storedText = iota
	// textStored is the document of the version itself, from the stored edits or from its own text.
	textStored
	// textRespelled is the version's document in the spelling of another renderer.
	textRespelled
	// textAhead is a later text, which no version holds yet.
	textAhead
	// textUnreadable is a document this build cannot read, or one with no stored edits: its version
	// is indexed with no blocks.
	textUnreadable
)

// preparedPass is what a pass over a document's newest version reads and renders before it takes
// the owner's lock.
type preparedPass struct {
	artifactID string
	// schema is the block schema that the pass began to read under. Its batches stand only while no
	// install replaced it.
	schema    pmdoc.Schema
	version   int
	versionAt time.Time
	issueKey  *string
	eventID   int64
	text      storedText
	// read is where the stored document stood before the page was read.
	read DocumentStamp
	// pending says that a settlement of the document was due when the pass read it.
	pending  bool
	markdown string
	blocks   []pmdoc.BlockOffset
	tree     *pmdoc.Node
	ages     *refs.TextAges
}

type batchOutcome int

const (
	// batchWritten: an early batch stands, and more follow.
	batchWritten batchOutcome = iota
	// batchLast: the rest of the pass is written, and the version is indexed.
	batchLast
	// batchOvertaken: the read is of no use any more, so the pass reads the document again.
	batchOvertaken
	// batchLiveAhead: the page is ahead of its newest version, and a settlement will write the next.
	batchLiveAhead
	// batchStaysOwed: what the pass read is not the document of the newest version, and a later pass
	// reads it again.
	batchStaysOwed
	// batchGone: no index of the document is owed.
	batchGone
	// batchSettled: the row that asked for the index is gone from its queue.
	batchSettled
)

type batchResult struct {
	outcome batchOutcome
	// overtaken says that a version newer than the one the pass read stands.
	overtaken bool
	writes    int
	event     model.Event // to publish after the commit; its ID is 0 where the batch needs none
	// owedSince is since when the index was owed, for the last batch of a document that a version left
	// unindexed, or of a large one.
	owedSince time.Time
	large     bool
}

func (r batchResult) wrote() bool { return r.outcome == batchWritten || r.outcome == batchLast }

// blockPasses keeps, by document, what a pass carries from one run to the next. The block-index loop
// and the forms loop share it, also for one document at once.
type blockPasses struct {
	mu        sync.Mutex
	documents map[string]blockPassState
}

type blockPassState struct {
	overtaken int
	// lockedReads is how many reads under the lock wrote a batch since one without such a read was at
	// least half full.
	lockedReads int
	batches     int
	// size is that of a batch, where one ended at the limit of its lock.
	size int
	ages refs.TextAges
	used time.Time
}

func (p *blockPasses) update(artifactID string, change func(*blockPassState)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	for id, state := range p.documents {
		if now.Sub(state.used) > blockPassStateIdle {
			delete(p.documents, id)
		}
	}
	state := p.documents[artifactID]
	change(&state)
	state.used = now
	if p.documents == nil {
		p.documents = map[string]blockPassState{}
	}
	p.documents[artifactID] = state
}

func (p *blockPasses) of(artifactID string) blockPassState {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.documents[artifactID]
}

func (p *blockPasses) forget(artifactID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.documents, artifactID)
}

func (s *blockPassState) keepAges(ages *refs.TextAges) {
	if ages != nil && (ages.Schema != s.ages.Schema ||
		ages.Before > s.ages.Before || ages.Before == s.ages.Before && ages.Version > s.ages.Version) {
		s.ages = *ages
	}
}

// indexOwedDocument runs the pass of one document whose block index is owed. The pass commits in
// batches, each in a transaction of its own that takes the owner's lock, and what stands is where
// the next run goes on. settle is the queue row that asks for the index, and the last batch ends it.
// It answers errPassUnfinished where its time ended with work left.
func (s *Service) indexOwedDocument(ctx context.Context, document owedDocument, settle *refs.Owed) (indexed, liveAhead bool, err error) {
	return s.runBlockPass(ctx, document, settle, s.blockPassRun)
}

func (s *Service) runBlockPass(ctx context.Context, document owedDocument, settle *refs.Owed, limit time.Duration) (indexed, liveAhead bool, err error) {
	if document.version == 0 {
		return false, false, nil
	}
	started := time.Now()
	for {
		result, err := s.passOverOneRead(ctx, document.id, settle, func() bool { return time.Since(started) >= limit })
		if err != nil {
			return false, false, err
		}
		switch result.outcome {
		case batchOvertaken:
			if time.Since(started) >= limit {
				return false, false, errPassUnfinished
			}
		case batchLast:
			return true, false, nil
		case batchLiveAhead:
			return false, true, nil
		default:
			return false, false, nil
		}
	}
}

// passOverOneRead reads the document once and writes batches of it until none is left, or until the
// read is of no use, and answers what ended them.
func (s *Service) passOverOneRead(ctx context.Context, artifactID string, settle *refs.Owed, over func() bool) (batchResult, error) {
	state := s.blockPasses.of(artifactID)
	var pass preparedPass
	var result batchResult
	var err error
	if state.overtaken+state.lockedReads < overtakenReadsBeforeLock {
		var found bool
		schema := pmdoc.ServedSchema()
		pass, found, err = s.preparePass(ctx, s.store.Pool, artifactID, state.ages)
		switch {
		case err != nil && pmdoc.ServedSchema() != schema:
			return s.overtakenByInstall(artifactID), nil
		case err != nil || !found:
			return batchResult{outcome: batchGone}, err
		}
		s.blockPasses.update(artifactID, func(state *blockPassState) { state.keepAges(pass.ages) })
		result, err = s.writeNextBatch(ctx, &pass, settle)
	} else {
		pass, result, err = s.batchFromLockedRead(ctx, artifactID, settle, state.ages)
	}
	counted := false
	for {
		switch {
		case stoppedAtLimit(err):
			return batchResult{}, errPassUnfinished
		case err != nil:
			return batchResult{}, err
		}
		if (result.overtaken || result.outcome == batchOvertaken) && !counted {
			counted = true
			s.blockPasses.update(artifactID, func(state *blockPassState) { state.overtaken++ })
		}
		if result.outcome == batchGone {
			s.blockPasses.forget(artifactID)
		}
		if result.outcome != batchWritten {
			return result, nil
		}
		if over() {
			return batchResult{}, errPassUnfinished
		}
		result, err = s.writeNextBatch(ctx, &pass, settle)
	}
}

func (s *Service) writeNextBatch(ctx context.Context, pass *preparedPass, settle *refs.Owed) (batchResult, error) {
	result, err := s.commitBlockBatch(ctx, pass.artifactID, pass, func(_, queued context.Context, tx pgx.Tx, size int) (batchResult, error) {
		return s.writeBlockBatch(queued, tx, pass, size, size, settle)
	})
	switch {
	case stoppedAtLimit(err):
		s.halveBatches(pass.artifactID)
	case result.outcome == batchWritten && 2*result.writes >= s.batchSize(pass.artifactID):
		s.blockPasses.update(pass.artifactID, func(state *blockPassState) { state.lockedReads = 0 })
	}
	return result, err
}

// batchFromLockedRead prepares the pass under the owner's lock and writes its next batch there, of
// the share of its size that the read left.
func (s *Service) batchFromLockedRead(ctx context.Context, artifactID string, settle *refs.Owed, ages refs.TextAges) (pass preparedPass, result batchResult, err error) {
	reading := false
	result, err = s.commitBlockBatch(ctx, artifactID, &pass, func(ctx, queued context.Context, tx pgx.Tx, size int) (batchResult, error) {
		reading = true
		began := time.Now()
		var found bool
		var err error
		schema := pmdoc.ServedSchema()
		// The document is read through the rooms' own connections, outside the transaction.
		pass, found, err = s.preparePass(WithoutRecoveryWait(ctx), tx, artifactID, ages)
		switch {
		case err != nil && ctx.Err() == nil && pmdoc.ServedSchema() != schema:
			return s.overtakenByInstall(artifactID), nil
		case err != nil || !found:
			return batchResult{outcome: batchGone}, err
		}
		reading = false
		return s.writeBlockBatch(queued, tx, &pass, size, lockedBatchShare(size, time.Since(began)), settle)
	})
	s.blockPasses.update(artifactID, func(state *blockPassState) {
		switch {
		case err == nil:
			state.overtaken = 0
			if result.outcome == batchWritten {
				state.lockedReads++
			}
		case stoppedAtLimit(err) && reading:
			// A read that is too slow for the lock has to get through outside it.
			state.overtaken, state.lockedReads = 0, 0
		}
		state.keepAges(pass.ages)
	})
	if stoppedAtLimit(err) && !reading {
		s.halveBatches(artifactID)
	}
	return pass, result, err
}

func stoppedAtLimit(err error) bool {
	var ended *store.HoldEndedError
	return errors.As(err, &ended)
}

func (s *Service) batchSize(artifactID string) int {
	return cmp.Or(s.blockPasses.of(artifactID).size, s.blockBatchSize)
}

func (s *Service) halveBatches(artifactID string) {
	size := max(1, s.batchSize(artifactID)/2)
	s.blockPasses.update(artifactID, func(state *blockPassState) { state.size = size })
}

// lockedBatchShare is the most that a batch writes after a read under the lock that took read.
func lockedBatchShare(size int, read time.Duration) int {
	left := max(lockedBatchTime-read, 0)
	return max(int(int64(size)*int64(left)/int64(lockedBatchTime)), size/4, 1)
}

// overtakenByInstall leaves the document owed: a batch of two schemas would hold texts that no
// renderer writes together.
func (s *Service) overtakenByInstall(artifactID string) batchResult {
	s.log().Info("dispatch: an install of a block schema overtook the block index of a document; it stays owed for a later pass",
		"artifact", artifactID)
	return batchResult{outcome: batchStaysOwed}
}

// commitBlockBatch runs write in a transaction that holds the lock of the document's owner, and
// commits what it wrote of pass, which write may read itself. write gets the size of a batch, and
// beside its context the one that queues the writes of the transaction.
func (s *Service) commitBlockBatch(ctx context.Context, artifactID string, pass *preparedPass, write func(ctx, queued context.Context, tx pgx.Tx, size int) (batchResult, error)) (result batchResult, err error) {
	var ledger *Ledger
	var gone bool
	err = s.store.Pool.InBackground(ctx, store.BackgroundStep{
		Name: "block-index", Subject: artifactID,
		Options: pgx.TxOptions{BeginQuery: wholeVersionBeginQuery},
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) (err error) {
			ctx, ledger = queueWrites(ctx, tx)
			gone, err = indexOwnerGone(ctx, tx, artifactID)
			return err
		},
		Work: func(ctx context.Context, tx pgx.Tx) (err error) {
			if gone {
				result = batchResult{outcome: batchGone}
				return tx.Rollback(ctx)
			}
			if result, err = write(ctx, withLedger(withWholeVersionBound(ctx), ledger), tx, s.batchSize(artifactID)); err != nil {
				return err
			}
			if !result.wrote() {
				return tx.Rollback(ctx)
			}
			if err := s.blockIndexSeams.afterWrite(artifactID, result.writes, result.outcome == batchLast); err != nil {
				return err
			}
			if s.overtaken(artifactID, pass.schema) {
				result = s.overtakenByInstall(artifactID)
				return tx.Rollback(ctx)
			}
			return nil
		},
		// An early batch or an overtaken read between two ends at the limit does not say that the
		// rest of the index fits in it.
		Completes: func() bool { return result.outcome == batchLast || result.outcome == batchGone },
	})
	if err != nil {
		return batchResult{}, err
	}
	if !result.wrote() {
		return result, nil
	}
	if result.event.ID != 0 {
		s.events.Publish(result.event)
	}
	last := result.outcome == batchLast
	if !result.owedSince.IsZero() {
		s.blockIndexMetered.observeOwed(result.owedSince)
	}
	if result.large {
		s.log().Info("dispatch: block index ended the pass of a large document", "artifact", artifactID,
			"batches", s.blockPasses.of(artifactID).batches+1, "writes", result.writes,
			"owed_since", result.owedSince, "owed_seconds", time.Since(result.owedSince).Seconds())
	}
	if last {
		s.blockPasses.forget(artifactID)
	} else {
		s.blockPasses.update(artifactID, func(state *blockPassState) { state.batches++ })
	}
	if err := s.blockIndexSeams.afterBatch(artifactID, last); err != nil {
		return batchResult{}, err
	}
	return result, nil
}

// indexOwnerGone locks the owner of a document, and answers whether no index of the document is
// owed any more, because it is gone or retired.
func indexOwnerGone(ctx context.Context, tx pgx.Tx, artifactID string) (bool, error) {
	owner, _, err := lockArtifactOwner(ctx, tx, artifactID)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	return owner.Retired, err
}

// writeBlockBatch writes the next batch of pass in tx, which holds the owner's lock: at most most
// rows and links, of a full size of size. It checks there what the pass read before the lock. The
// caller commits, and then publishes the event of the result.
func (s *Service) writeBlockBatch(ctx context.Context, tx pgx.Tx, pass *preparedPass, size, most int, settle *refs.Owed) (batchResult, error) {
	artifactID := pass.artifactID
	// The owner's lock, then this row, is the order of every writer under the fence.
	if err := lockSettlementFence(ctx, tx, artifactID); err != nil {
		return batchResult{}, err
	}
	var newest int
	var unindexed, owed bool
	var markedAt *time.Time
	var since time.Time
	err := tx.QueryRow(ctx, `
		select v.number, b.version is null, `+owedBlockIndexCondition+`,
		       (select p.marked_at from doc_settlements_pending p where p.artifact_id = b.artifact_id),
		       `+blockIndexOwedSince+`
		from document_block_versions b
		join lateral (
			select latest.number from artifact_versions latest
			where latest.artifact_id = b.artifact_id and `+versions.IsDocument("latest")+`
			order by latest.number desc limit 1
		) v on true
		where b.artifact_id = $1
	`, artifactID, s.markingRule).Scan(&newest, &unindexed, &owed, &markedAt, &since)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return batchResult{outcome: batchGone}, nil
	case err != nil:
		return batchResult{}, fmt.Errorf("re-read the block index owed by %s: %w", artifactID, err)
	case !owed:
		return batchResult{outcome: batchGone}, nil
	}
	result := batchResult{overtaken: newest != pass.version}
	if pass.text == textUnreadable {
		// A rebuild writes no version, so only the stamp shows that the document can be read now.
		if replaced, err := documentReplaced(ctx, tx, artifactID, pass.read); err != nil || replaced {
			result.outcome = batchStaysOwed
			return result, err
		}
	}
	switch {
	case result.overtaken && pass.text == textAhead,
		!result.overtaken && pass.text == textRespelled && markedAt != nil && !pass.pending:
		result.outcome = batchOvertaken
		return result, nil
	case result.overtaken:
	case markedAt != nil && (pass.text == textRespelled || pass.text == textAhead):
		s.log().Info("dispatch: block index waits for the first pause in the document's edits",
			"artifact", artifactID, "version", pass.version, "owed_since", since)
		result.outcome = batchLiveAhead
		return result, nil
	case pass.text == textAhead:
		s.log().Warn("dispatch: block index read text that is not the document's latest version; the document stays owed for a later pass",
			"artifact", artifactID, "version", pass.version, "owed_since", since)
		result.outcome = batchStaysOwed
		return result, nil
	}
	if settle != nil {
		if owes, err := refs.StillOwed(ctx, tx, *settle); err != nil || !owes {
			result.outcome = batchSettled
			return result, err
		}
	}
	publicationSeq := graphstore.LatestEvent
	rendered := pass.rendered(&publicationSeq)
	planned, err := s.versionBlocks(ctx, tx, rendered)
	if err != nil {
		return batchResult{}, err
	}
	indexing, due, err := planBlockBatch(ctx, tx, s.markingRule, planned, refs.BlockBatch{Size: size, Most: most, Newest: newest})
	switch {
	case errors.Is(err, refs.ErrTextAgesMoved):
		result.outcome = batchOvertaken
		return result, nil
	case err != nil:
		return batchResult{}, err
	case due:
		result.writes = indexing.Writes()
		result.event, err = s.writeEarlyBatch(ctx, tx, pass, indexing)
		return result, err
	case result.overtaken:
		result.outcome = batchOvertaken
		return result, nil
	}
	result.large = len(pass.blocks) > defaultBlockBatchSize
	if unindexed || result.large {
		result.owedSince = since
	}
	rendered.planned = &planned
	// A stop here would only repeat the hold at the next try, since the last batch cannot be halved.
	if err := store.LiftHold(tx); err != nil {
		return batchResult{}, err
	}
	result.outcome = batchLast
	result.event, result.writes, err = s.indexPreparedPass(ctx, tx, pass, rendered, unindexed)
	if errors.Is(err, refs.ErrTextAgesMoved) {
		return batchResult{outcome: batchOvertaken}, nil
	}
	return result, err
}

func planBlockBatch(ctx context.Context, tx pgx.Tx, rule int, version refs.VersionBlocks, batch refs.BlockBatch) (refs.BlockIndexing, bool, error) {
	index, err := heldBlockIndex(ctx, tx, version.ArtifactID)
	if err != nil {
		return refs.BlockIndexing{}, false, err
	}
	// The last batch plans against the same read.
	recordBlockIndex(ctx, tx, version.ArtifactID, index)
	now, err := transactionNow(ctx, tx)
	if err != nil {
		return refs.BlockIndexing{}, false, err
	}
	indexing, due, err := refs.PlanBlockBatch(ctx, tx, versions.HeadForm, index, rule, now, version, batch)
	if err != nil || !due {
		return refs.BlockIndexing{}, false, err
	}
	return indexing, true, indexing.KeepRespelled(ctx, tx)
}

// writeEarlyBatch writes a part of the version's blocks and links. The references of the document
// and the version's row of the index wait for the last batch.
func (s *Service) writeEarlyBatch(ctx context.Context, tx pgx.Tx, pass *preparedPass, indexing refs.BlockIndexing) (model.Event, error) {
	if err := write(ctx, tx, func(b *store.WriteBatch) error {
		indexing.Queue(b)
		return nil
	}); err != nil {
		return model.Event{}, err
	}
	if ledger := queueFor(ctx, tx); ledger != nil {
		if err := ledger.writes.Send(ctx); err != nil {
			return model.Event{}, err
		}
	}
	var stamp writequeue.Step
	if indexing.Unpositioned() {
		stamp = func(b *store.WriteBatch) error {
			indexing.QueueStampPlanned(b)
			return nil
		}
	}
	return s.statePass(ctx, tx, pass, indexing.Stated(), stamp, false)
}

func (p *preparedPass) rendered(publicationSeq *int64) renderedVersion {
	return renderedVersion{
		artifactID: p.artifactID, number: p.version, at: p.versionAt,
		markdown: p.markdown, blocks: p.blocks, tree: p.tree,
		publicationSeq: publicationSeq, ages: p.ages,
	}
}

// blockIndexOwedSince is since when the index of the document that b names is owed: the time of the
// first version that no pass indexed, or of the mark where a pass indexed them all.
var blockIndexOwedSince = `coalesce(
			(select min(waiting.created_at) from artifact_versions waiting
			 where waiting.artifact_id = b.artifact_id and ` + versions.IsDocument("waiting") + `
			   and waiting.number > coalesce((select max(i.version) from document_indexed_versions i where i.artifact_id = b.artifact_id), 0)),
			b.store_owed_at, now())`

var indexedVersionRead = `
	select v.number, ` + versions.TextOf("v") + `, v.renderer_version, coalesce(` + versions.SchemaVersionOf("v") + `, 0),
	       v.created_at, a.issue_key,
	       exists (` + firstEditPastVersionSQL + `),
	       exists (select 1 from doc_settlements_pending p where p.artifact_id = v.artifact_id)
	from artifact_versions v join artifacts a on a.id = v.artifact_id
	where v.artifact_id = $1 and ` + versions.IsDocument("v") + `
	order by v.number desc limit 1
`

// versionRendering is the stored text of a version, as a pass compares the text it read with it.
type versionRendering struct {
	markdown string
	stamp    *int
	declared int
}

// preparePass reads the number of the newest version before the document, so that an edit between
// the two reads can only make the text newer than the version, which the check of the number under
// the lock finds. It answers false for a document with no version.
//
// Where no stored edit after the version changed the text, the open page holds the version, and it is
// often in memory. Else the stored edits up to the version's end give its document while somebody
// types on. Where neither holds it and no settlement will write another version, the version's own
// text gives it.
func (s *Service) preparePass(ctx context.Context, q refs.BatchQueryer, artifactID string, earlier refs.TextAges) (pass preparedPass, found bool, err error) {
	pass.artifactID, pass.schema = artifactID, pmdoc.ServedSchema()
	var stored versionRendering
	var changed bool
	err = q.QueryRow(ctx, indexedVersionRead, artifactID).Scan(&pass.version, &stored.markdown, &stored.stamp, &stored.declared,
		&pass.versionAt, &pass.issueKey, &changed, &pass.pending)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return preparedPass{}, false, nil
	case err != nil:
		return preparedPass{}, false, fmt.Errorf("read the newest version of %s for its block index: %w", artifactID, err)
	}
	if !changed {
		if err := s.readPage(ctx, &pass, stored); err != nil {
			return preparedPass{}, false, err
		}
	}
	if changed || pass.text == textAhead || pass.text == textRespelled && pass.pending {
		fromEdits, err := s.readStoredEdits(ctx, q, &pass)
		if err == nil && !fromEdits && changed {
			err = s.readPage(ctx, &pass, stored)
		}
		if err != nil {
			return preparedPass{}, false, err
		}
	}
	if pass.text == textAhead && !pass.pending {
		if err := s.readStoredVersion(ctx, q, &pass, stored); err != nil {
			return preparedPass{}, false, err
		}
	}
	if pass.text == textAhead {
		return pass, true, nil
	}
	if pass.eventID, err = versionEventID(ctx, q, pass.issueKey, artifactID, pass.version); err != nil {
		return preparedPass{}, false, err
	}
	pass.tree = versionTree(s.logger, artifactID, pass.markdown, pass.blocks, nil)
	before, err := refs.LatestIndexedBelow(ctx, q, artifactID, pass.version)
	if err != nil {
		return preparedPass{}, false, err
	}
	ages, err := refs.ReadTextAges(ctx, q, versions.HeadForm, artifactID, before, pass.version, earlier)
	if err != nil {
		return preparedPass{}, false, err
	}
	pass.ages = &ages
	return pass, true, nil
}

// readPage takes the document as the open page or its stored edits hold it now.
func (s *Service) readPage(ctx context.Context, pass *preparedPass, stored versionRendering) error {
	read, markdown, blocks, hasState, err := s.stampedText(ctx, pass.artifactID)
	pass.read = read
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, ErrDocumentUnloadable), errors.Is(err, ErrDocOutsideSchema):
		s.log().Warn("dispatch: block index cannot read the document; its latest version is indexed with no blocks",
			"artifact", pass.artifactID, "error", LoggedError(err))
		pass.text = textUnreadable
	case err != nil:
		return err
	case !hasState:
		pass.text = textUnreadable
	case markdown == stored.markdown:
		pass.text = textSame
	case holdsRendering(stored.markdown, stored.stamp, stored.declared, markdown):
		pass.text = textRespelled
	default:
		pass.text = textAhead
	}
	if pass.text == textUnreadable {
		markdown, blocks = stored.markdown, nil
	}
	pass.markdown, pass.blocks = markdown, blocks
	return nil
}

// readStoredEdits takes the document of the newest version from the stored edits, with the number
// that this version has by then, and answers false where they do not give it any more.
func (s *Service) readStoredEdits(ctx context.Context, q store.Queryer, pass *preparedPass) (bool, error) {
	document, found, err := s.readVersionDocument(ctx, pass.artifactID)
	if err != nil || !found {
		return false, err
	}
	if document.version != pass.version {
		pass.version = document.version
		if err := q.QueryRow(ctx, `select created_at from artifact_versions where artifact_id = $1 and number = $2`,
			pass.artifactID, pass.version).Scan(&pass.versionAt); err != nil {
			return false, fmt.Errorf("read the time of version %d of %s: %w", pass.version, pass.artifactID, err)
		}
	}
	pass.text, pass.markdown, pass.blocks = textStored, document.markdown, document.blocks
	return true, nil
}

// readStoredVersion takes the document of the newest version from the version's own text, with the
// ids that the document read or the index holds for the same words. It leaves pass as it is where
// this build cannot read that text: an index with no blocks would take away the rows that stand.
func (s *Service) readStoredVersion(ctx context.Context, q store.Queryer, pass *preparedPass, stored versionRendering) error {
	indexed, err := indexedBlocks(ctx, q, pass.artifactID)
	if err != nil {
		return err
	}
	markdown, blocks := "", []pmdoc.BlockOffset(nil)
	if err = pmdoc.AdmitDeclared(stored.declared, stored.markdown); err == nil {
		markdown, blocks, err = closedVersionBlocks(stored.markdown, pass.markdown, pass.blocks, indexed)
	}
	if err != nil {
		s.log().Warn("dispatch: block index cannot read back the text of the document's latest version",
			"artifact", pass.artifactID, "version", pass.version, "error", LoggedError(err))
		return nil
	}
	pass.text, pass.markdown, pass.blocks = textStored, markdown, blocks
	return nil
}
