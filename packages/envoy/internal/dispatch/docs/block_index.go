package docs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/poolguard"
)

// blockIndexDocumentBatch is how many owed documents one block-index tick reads,
// blockIndexItemBatch how many items owed an index with the block grammar and, separately, how
// many comments, messages and asks owed a block index of their own blocks;
// blockIndexWindowBatch how many owners with blocks and no embedding window it gives windows
// to and blockIndexRetireBatch the most window owners one kind's pass of the whole-text
// retirement reads, and the most rows the retirement deletes in one tick across the kinds;
// blockIndexStep is the default wait before the next tick while any batch was full,
// BlockIndexReconcileInterval the default wait once none is. RunBlockIndexReconciliation and
// RunRefsFormsReconciliation use these with a zero interval. A nonzero interval, which only a
// test sets (the server's DISPATCH_TEST_LEASE_INTERVAL), replaces both waits, including the wait
// after an attempt that did not run. The owed reads go through partial indexes
// (document_block_versions_owed, document_block_versions_store_owed, block_grammar_owed_enqueued,
// comment_block_state_owed, message_block_state_owed, ask_block_state_owed), and the window arm's
// reads through the markers' own (document_block_versions_windows_owed,
// comment_block_state_windows_owed, message_block_state_windows_owed,
// ask_block_state_windows_owed), so a tick that finds nothing owed reads nothing else.
const (
	blockIndexDocumentBatch     = 20
	blockIndexItemBatch         = 200
	blockIndexWindowBatch       = 200
	blockIndexRetireBatch       = 500
	blockIndexStep              = 2 * time.Second
	BlockIndexReconcileInterval = 30 * time.Second
)

// BlockIndexLease names the lease one block-index tick runs under. The index it writes is the
// same whichever process writes it, so two processes indexing the same batch is work done twice
// for one result. It is exported for the memory harness, which takes this lease itself for the
// length of each measured window (cmd/dispatch's memoryServer.peakAboveIdle): a pass that ran
// inside such a window would read whole documents of its own, and the peak measured there would
// be that pass's memory and not the request's.
const BlockIndexLease = "block-index"

// BlockIndexCursors is where a tick's keyset reads start, as the tick before it left them
// (BlockIndexTick.Cursor): the owed documents, and, for each owner kind the window arm walks
// ("document", "comment", "message", "ask"), the owner its batch of that kind starts after. A
// zero value starts every read from the beginning.
//
// Retire is the same for the retirement arm, keyed by the whole-text kind the arm retires
// ("document", "comment", "message", "ask") and holding the owner key of a window - the id up
// to the first #, so an item's carries its "<kind>/" prefix - that kind's next pass starts
// after.
// Totals is the document the totals backfill's next batch starts after (backfillVersionTotals).
type BlockIndexCursors struct {
	Documents     string
	Windows       map[string]string
	Retire        map[string]string
	Totals        string
	TotalsContext pmdoc.StoredTaskContext
}

// BlockIndexTick is what one tick of the block-index reconciliation did (ReconcileBlockIndex).
type BlockIndexTick struct {
	Documents            int
	Items                int
	ItemBlocks           int
	Texts                int
	Windows              int
	Retired              int
	Totals               int
	LiveAhead            int
	Events               int
	Marked               int
	Comments             int
	AnotherBuild         bool
	ObjectNodes          int
	OrphansGone          int
	StaleLensesGone      int
	OwedDocuments        int
	OwedTexts            int
	OwedItems            int
	OwedItemBlocks       int
	OldestOwedDocumentAt time.Time
	Cursor               BlockIndexCursors
	Full                 bool
}

// OldestOwedDocumentAge is how long the oldest document owed a block index has been owed one,
// at now, measured from the write that owed it (OldestOwedDocumentAt). Zero where none is
// owed. A loop that drains faster than work arrives holds this at about one tick; one that
// falls behind grows it, and that growth is the backlog an operator reads.
func (tick BlockIndexTick) OldestOwedDocumentAge(now time.Time) time.Duration {
	if tick.OldestOwedDocumentAt.IsZero() || !now.After(tick.OldestOwedDocumentAt) {
		return 0
	}
	return now.Sub(tick.OldestOwedDocumentAt)
}

// RunBlockIndexReconciliation indexes what no block-aware version write indexed: every document
// owed a block index (document_block_versions.version null) - each one at migration 0121, each
// version any build writes (migration 0122's trigger) that its own writer did not index, and each
// rebuild-refs marks - every document holding this build's own mark (store_owed_at, migration
// 20261116221539), which the backfill and every debt this build owes beside the null version set,
// whose blocks' nodes, part_of tuples and parent_block_id are this release's to state and which
// the release before this one never clears - every comment, ask and issue message whose text
// holds `#b-`, owed an
// index with the block grammar (block_grammar_owed, migrations 0123-0126), which a build older
// than the block grammar indexes without, every source owed an index with this build's whole
// grammar (refs_grammar_owed, migrations 20261103205037-20261103205042), which a build older than
// the bare issue keys, `#id`s and short ids indexes without, and every comment, message and ask
// owed a block index
// of its own blocks (comment_block_state, message_block_state and ask_block_state owed_at, set by
// migrations 0143-0144's and 20261101143212's triggers on every write and by rebuild-refs), which
// a build older than item blocks leaves owed.
// One tick per lease, at start and then on interval, until ctx ends. A zero interval uses
// blockIndexStep while a batch is full and BlockIndexReconcileInterval once none is.
//
// The ticks are duty.RunLeasedAfterEachPass's, each one the wait the pass before it asked for after
// that pass returned, and so is the period each runs under: a tick inside it is one some process
// already made. With a zero interval, a tick that could not run waits BlockIndexReconcileInterval.
// With a nonzero interval, it waits that interval instead.
func (s *Service) RunBlockIndexReconciliation(ctx context.Context, leases duty.Leases, interval time.Duration) {
	s.runBlockIndexReconciliation(ctx, leases, interval, nil)
}

// RunBlockIndexReconciliationOnWake lets tests wake the same index pass and lease without
// waiting for the next periodic attempt. Normal dispatch starts the periodic worker.
func (s *Service) RunBlockIndexReconciliationOnWake(ctx context.Context, leases duty.Leases, wake <-chan struct{}) {
	s.runBlockIndexReconciliation(ctx, leases, 0, wake)
}

func (s *Service) runBlockIndexReconciliation(ctx context.Context, leases duty.Leases, interval time.Duration, wake <-chan struct{}) {
	var cursors BlockIndexCursors
	var logged BlockIndexTick
	liveAhead := liveAheadDocuments{}
	pass := func(ctx context.Context) time.Duration {
		var wait time.Duration
		wait, cursors = s.blockIndexTick(ctx, cursors, liveAhead, &logged)
		return wait
	}
	if wake != nil {
		duty.RunWoken(poolguard.WithTransactionTracking(ctx), duty.WokenLoop{
			Lease: BlockIndexLease, Leases: leases, Logger: s.logger, Wake: wake, Retry: blockIndexStep,
			Pass: func(ctx context.Context) time.Time { return time.Now().Add(pass(ctx)) },
		})
		return
	}
	runReconcileAfterEachPass(ctx, s.logger, leases, BlockIndexLease, BlockIndexReconcileInterval, interval, pass)
}

func runReconcileAfterEachPass(ctx context.Context, logger *slog.Logger, leases duty.Leases, leaseName string, defaultRetry, interval time.Duration, tick func(context.Context) time.Duration) {
	ctx = poolguard.WithTransactionTracking(ctx)
	duty.RunLeasedAfterEachPassTo(ctx, logger, leases, leaseName, cmp.Or(interval, defaultRetry), func(ctx context.Context, _ time.Duration) time.Duration {
		return cmp.Or(interval, tick(ctx))
	})
}

func (s *Service) blockIndexTick(ctx context.Context, cursors BlockIndexCursors, liveAhead liveAheadDocuments, logged *BlockIndexTick) (time.Duration, BlockIndexCursors) {
	tick, err := s.ReconcileBlockIndex(ctx, cursors, liveAhead)
	if ctx.Err() != nil {
		return BlockIndexReconcileInterval, cursors
	}
	if err != nil {
		s.log().Error("dispatch: block index reconciliation", "error", err)
	}
	if tick.Documents > 0 || tick.Items > 0 || tick.ItemBlocks > 0 || tick.Texts > 0 ||
		tick.Windows > 0 || tick.Retired > 0 || tick.Events > 0 || tick.Marked > 0 || tick.Comments > 0 ||
		tick.ObjectNodes > 0 || tick.OrphansGone > 0 || tick.StaleLensesGone > 0 ||
		tick.AnotherBuild != logged.AnotherBuild || tick.LiveAhead != logged.LiveAhead ||
		tick.OwedDocuments != logged.OwedDocuments || tick.OwedItems != logged.OwedItems ||
		tick.OwedItemBlocks != logged.OwedItemBlocks || tick.OwedTexts != logged.OwedTexts ||
		!tick.OldestOwedDocumentAt.Equal(logged.OldestOwedDocumentAt) {
		s.log().Info("dispatch: block index", "documents", tick.Documents, "items", tick.Items,
			"item_blocks", tick.ItemBlocks, "texts", tick.Texts, "windows", tick.Windows,
			"retired", tick.Retired, "events", tick.Events, "marked", tick.Marked,
			"comments", tick.Comments, "object_nodes", tick.ObjectNodes, "orphans_gone", tick.OrphansGone,
			"stale_lenses_gone", tick.StaleLensesGone,
			"another_build", tick.AnotherBuild, "owed_documents", tick.OwedDocuments,
			"owed_items", tick.OwedItems, "owed_item_blocks", tick.OwedItemBlocks,
			"owed_texts", tick.OwedTexts, "live_ahead", tick.LiveAhead,
			"oldest_owed_at", refs.OwedTimeText(tick.OldestOwedDocumentAt),
			"oldest_owed_age_seconds", tick.OldestOwedDocumentAge(time.Now()).Seconds())
		*logged = tick
	}
	if tick.Full {
		return blockIndexStep, tick.Cursor
	}
	return BlockIndexReconcileInterval, tick.Cursor
}

type owedDocument struct {
	id       string
	version  int
	markedAt time.Time
}

type liveAheadDocuments map[string]owedDocument

// ReconcileBlockIndex runs one tick: first the read of the events after its build's cursor, which
// marks owed every document they name that this build's store has not stated at its version and
// gives every comment they name whose row names no node its node (readEventsAfterCursor), then,
// while this build owes it, the object pass: the nodes of the issues, documents, asks and messages
// whose rows another build wrote with none, and the gone statement of each document node another
// build left behind no row (writeObjectNodesAnotherBuildWrote), which reads those four tables whole
// where every other read of the tick reads only what is owed; then one batch of the documents owed
// a block index past
// cursors.Documents (a document id; empty is the start), one batch of the items owed an index
// with the block grammar, oldest first (refs.ReindexOwed), one batch of the comments, messages
// and asks owed a block index of their own blocks, oldest owed_at first
// (refs.IndexOwedItemBlocks), one batch of the sources owed an index with the whole grammar,
// oldest first (reindexOwedText), each in its own transaction and each under the item's owner
// lock, taken before it reads the item, so it waits for a write of that item rather than
// writing over the one that write planned - a direct message has no owner and needs none - and
// then one batch of the owners whose embedding windows do not stand for their blocks
// (windowDrift) and one slice of the window owners whose whole-text embeddings rows the windows
// have replaced (retireWholeText). The item blocks run after the block grammar's items, so an
// item that batch indexed, blocks included, is no longer owed, and before the windows, so an
// item either batch indexed - which leaves its windows to this arm (refs.ItemIndexing.Queue) -
// is windowed by this tick rather than the next; the whole grammar's sources run after them, so
// an item it would index the blocks of again is indexed once by each queue that holds it rather
// than twice by one. A document that batch owes an index is indexed by the documents batch,
// which owns that index, in this tick when it was already owed and in the next otherwise. The
// documents are listed by keyset, so a document it skips never holds back the ones past it: the
// tick's Cursor moves past every document its batch lists, indexed or not, and goes back to the
// start once a batch lists fewer than a full one, and the window and retirement arms walk their
// owners the same way. A document, item or source it cannot index for a reason of its own is
// logged and left owed, so one never holds back the rest of its batch. liveAhead is the
// documents the calling loop's earlier ticks found live ahead, which this tick counts again
// without reading and keeps up to date.
func (s *Service) ReconcileBlockIndex(ctx context.Context, cursors BlockIndexCursors, liveAhead liveAheadDocuments) (BlockIndexTick, error) {
	ctx = withSchemaContext(ctx, operationSchema(ctx))
	if liveAhead == nil {
		liveAhead = liveAheadDocuments{}
	}
	after := cursors.Documents
	tick := BlockIndexTick{Cursor: BlockIndexCursors{Documents: after, TotalsContext: cursors.TotalsContext}}
	eventsFull, debt, err := s.readEventsAfterCursor(ctx, &tick)
	switch {
	case ctx.Err() != nil:
		return tick, ctx.Err()
	case err != nil:
		s.log().Error("dispatch: block index could not read the events after its build's cursor", "error", err)
	}
	objectsLeft, err := s.writeObjectNodesAnotherBuildWrote(ctx, &tick, debt)
	switch {
	case ctx.Err() != nil:
		return tick, ctx.Err()
	case err != nil:
		s.log().Error("dispatch: block index could not write the nodes of the rows another build wrote", "error", err)
	}
	eventsFull = eventsFull || objectsLeft
	owed, err := s.owedDocuments(ctx, after)
	if err != nil {
		return tick, err
	}
	documentsFull := len(owed) == blockIndexDocumentBatch
	liveAhead.forgetUnlisted(after, owed, documentsFull)
	for _, document := range owed {
		if s.stillLiveAhead(liveAhead, document) {
			tick.LiveAhead++
			tick.Cursor.Documents = document.id
			continue
		}
		delete(liveAhead, document.id)
		cold := s.srv.GetDoc(document.id) == nil
		indexed, ahead, err := s.indexOwedDocument(ctx, document, nil)
		switch {
		case ctx.Err() != nil:
			return tick, ctx.Err()
		case errors.Is(err, ErrDocNewerContent):
			s.log().Warn("dispatch: block index skipped a document holding an element this build cannot read",
				"artifact", document.id, "error", LoggedError(err))
		case err != nil:
			s.log().Error("dispatch: block index skipped a document it could not index",
				"artifact", document.id, "error", LoggedError(err))
		case ahead:
			tick.LiveAhead++
			if cold && !document.markedAt.IsZero() && s.srv.GetDoc(document.id) == nil {
				liveAhead[document.id] = document
			}
		case indexed:
			tick.Documents++
		}
		tick.Cursor.Documents = document.id
	}
	if !documentsFull {
		tick.Cursor.Documents = ""
	}
	totalsFull, err := s.backfillVersionTotals(ctx, cursors.Totals, &tick)
	if err != nil {
		return tick, err
	}

	items, err := refs.ListOwed(ctx, s.store.Pool, refs.BlockGrammarOwed, blockIndexItemBatch)
	if err != nil {
		return tick, err
	}
	for _, item := range items {
		indexed, err := refs.ReindexOwed(ctx, s.store.Pool, item, s.origins)
		if err != nil {
			if ctx.Err() != nil {
				return tick, ctx.Err()
			}
			s.log().Error("dispatch: block index skipped an item it could not index",
				"kind", item.Kind, "id", item.ID, "error", LoggedError(err))
			continue
		}
		if indexed {
			tick.Items++
		}
	}

	itemBlocks, err := refs.OwedItemBlocks(ctx, s.store.Pool, blockIndexItemBatch)
	if err != nil {
		return tick, err
	}
	for _, item := range itemBlocks {
		indexed, err := refs.IndexOwedItemBlocks(ctx, s.store.Pool, item, s.origins)
		if err != nil {
			if ctx.Err() != nil {
				return tick, ctx.Err()
			}
			s.log().Error("dispatch: block index skipped the blocks of an item it could not index",
				"kind", item.Kind, "id", item.ID, "error", LoggedError(err))
			continue
		}
		if indexed {
			tick.ItemBlocks++
		}
	}

	texts, err := refs.ListOwed(ctx, s.store.Pool, refs.RefsGrammarOwed, blockIndexItemBatch)
	if err != nil {
		return tick, err
	}
	for _, source := range texts {
		indexed, err := s.reindexOwedText(ctx, source)
		if err != nil {
			if ctx.Err() != nil {
				return tick, ctx.Err()
			}
			s.log().Error("dispatch: block index skipped text it could not index with the whole grammar",
				"kind", source.Kind, "id", source.ID, "error", LoggedError(err))
			continue
		}
		if indexed {
			tick.Texts++
		}
	}

	windowsFull, err := s.windowDrift(ctx, cursors.Windows, &tick)
	if err != nil {
		return tick, err
	}
	if err := s.retireWholeText(ctx, cursors.Retire, &tick); err != nil {
		return tick, err
	}
	tick.Full = documentsFull || totalsFull || len(items) == blockIndexItemBatch ||
		len(itemBlocks) == blockIndexItemBatch || len(texts) == blockIndexItemBatch ||
		windowsFull || tick.Retired > 0 || eventsFull

	var oldestOwed *time.Time
	if err := s.store.Pool.QueryRow(ctx, `
		select (select count(*) from document_block_versions n
		        where n.version is null and not `+refs.DocumentRetired("n.artifact_id")+`) +
		       (select count(*) from document_block_versions b
		        where b.version is not null and `+refs.OwedMarkListed("b", "$1::integer")+`
		          and not `+refs.DocumentRetired("b.artifact_id")+`),
		       (select min(owed.owed_at) from (`+refs.OwedBlockIndexDebts+`
		       ) owed),
		       (select count(*) from block_grammar_owed),
		       (select count(*) from refs_grammar_owed),
		       (select count(*) from comment_block_state where owed_at is not null) +
		       (select count(*) from message_block_state where owed_at is not null) +
		       (select count(*) from ask_block_state where owed_at is not null)
	`, s.markingRule).Scan(&tick.OwedDocuments, &oldestOwed, &tick.OwedItems, &tick.OwedTexts, &tick.OwedItemBlocks); err != nil {
		return tick, fmt.Errorf("count what is owed a block index: %w", err)
	}
	if oldestOwed != nil {
		tick.OldestOwedDocumentAt = *oldestOwed
	}
	return tick, nil
}

type windowOwner struct {
	name   string
	batch  int
	list   func(ctx context.Context, after string, limit int) ([]string, error)
	window func(ctx context.Context, id string) (bool, error)
}

var windowItemKinds = []refs.ItemKind{refs.ItemComment, refs.ItemMessage, refs.ItemAsk}

func (s *Service) windowOwners() []windowOwner {
	owners := []windowOwner{{
		name:  "document",
		batch: blockIndexDocumentBatch,
		list: func(ctx context.Context, after string, limit int) ([]string, error) {
			return refs.DocumentsOwedWindows(ctx, s.store.Pool, after, limit)
		},
		window: s.windowDocument,
	}}
	for _, kind := range windowItemKinds {
		owners = append(owners, windowOwner{
			name:  string(kind),
			batch: blockIndexWindowBatch,
			list: func(ctx context.Context, after string, limit int) ([]string, error) {
				return refs.ItemsOwedWindows(ctx, s.store.Pool, kind, after, limit)
			},
			window: func(ctx context.Context, id string) (bool, error) {
				return s.windowItem(ctx, kind, id)
			},
		})
	}
	return owners
}

func (s *Service) windowDrift(ctx context.Context, cursors map[string]string, tick *BlockIndexTick) (bool, error) {
	owners := s.windowOwners()
	next := make(map[string]string, len(owners))
	tick.Cursor.Windows = next
	budget, full := blockIndexWindowBatch, false
	for _, owner := range owners {
		if budget <= 0 {
			break
		}
		asked := min(budget, owner.batch)
		ids, err := owner.list(ctx, cursors[owner.name], asked)
		if err != nil {
			return false, err
		}
		for _, id := range ids {
			windowed, err := owner.window(ctx, id)
			switch {
			case ctx.Err() != nil:
				return false, ctx.Err()
			case errors.Is(err, ErrDocNewerContent):
				s.log().Warn("dispatch: block index skipped a document holding an element this build cannot read",
					"owner", owner.name, "id", id, "error", LoggedError(err))
			case err != nil:
				s.log().Error("dispatch: block index skipped an owner it could not window",
					"owner", owner.name, "id", id, "error", err)
			case windowed:
				tick.Windows++
			}
			next[owner.name] = id
		}
		budget -= len(ids)
		full = full || len(ids) == asked
		if len(ids) < asked {
			next[owner.name] = ""
		}
	}
	return full, nil
}

func (s *Service) windowItem(ctx context.Context, kind refs.ItemKind, id string) (bool, error) {
	tx, err := s.store.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	windowed, err := refs.WriteItemWindows(ctx, tx, kind, id)
	if err != nil {
		return false, err
	}
	return windowed, tx.Commit(ctx)
}

var latestDocumentText = `
		select ` + versions.TextOf("v") + `, coalesce(` + versions.SchemaVersionOf("v") + `, 0) from artifact_versions v
		where v.artifact_id = $1 and ` + versions.IsDocument("v") + `
		order by v.number desc limit 1
	`

func (s *Service) windowDocument(ctx context.Context, artifactID string) (bool, error) {
	switch retired, err := documentRetired(ctx, s.store.Pool, artifactID); {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, err
	case retired:
		switch settled, err := s.settleRetiredUnindexedWindows(ctx, artifactID); {
		case err != nil:
			return false, err
		case settled:
			return false, nil
		}
	}
	schema, err := schemaContextOf(ctx)
	if err != nil {
		return false, err
	}
	markdown, blocks, _, hasState, err := s.indexedRead(ctx, artifactID, schema)
	unreadable := false
	switch {
	case ctx.Err() != nil:
		return false, ctx.Err()
	case errors.Is(err, ErrDocumentUnloadable), errors.Is(err, ErrDocOutsideSchema):
		unreadable = true
	case err != nil:
		return false, err
	}
	tx, err := s.store.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	owner, _, err := lockArtifactOwner(ctx, tx, artifactID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, err
	}
	if owner.Retired {
		switch unindexed, err := refs.SettleUnindexedDocumentWindows(ctx, tx, artifactID); {
		case err != nil:
			return false, err
		case unindexed:
			return false, tx.Commit(ctx)
		}
	}
	var stored string
	var declared int
	err = tx.QueryRow(ctx, latestDocumentText, artifactID).Scan(&stored, &declared)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("re-read the latest version of %s for its windows: %w", artifactID, err)
	}
	switch {
	case unreadable || !hasState:
		markdown, blocks = stored, nil
	case markdown != stored:
		if err := schema.AdmitDeclared(declared); err != nil {
			return false, newerContent(err)
		}
		markdown, blocks, err = heldVersionBlocks(ctx, s.logger, tx, schema, artifactID, stored, markdown, blocks,
			"dispatch: block index cannot read back a document version; its windows cover no block")
		if err != nil {
			return false, err
		}
	}
	if err := refs.WriteDocumentWindows(ctx, tx, artifactID, markdown, blocks); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

func (s *Service) settleRetiredUnindexedWindows(ctx context.Context, artifactID string) (bool, error) {
	tx, err := s.store.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	owner, _, err := lockArtifactOwner(ctx, tx, artifactID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return true, nil
	case err != nil:
		return false, err
	case !owner.Retired:
		return false, nil
	}
	unindexed, err := refs.SettleUnindexedDocumentWindows(ctx, tx, artifactID)
	if err != nil || !unindexed {
		return false, err
	}
	return true, tx.Commit(ctx)
}

type wholeTextOwner struct{ kind, windowKind, ownerPrefix string }

var wholeTextOwners = func() []wholeTextOwner {
	owners := []wholeTextOwner{{kind: "document", windowKind: refs.DocumentWindowKind}}
	for _, kind := range windowItemKinds {
		owners = append(owners, wholeTextOwner{
			kind:        string(kind),
			windowKind:  kind.WindowKind(),
			ownerPrefix: kind.WindowOwnerKey(""),
		})
	}
	return owners
}()

func (owner wholeTextOwner) owners() string {
	return fmt.Sprintf(`
		select distinct split_part(w.id, '#', 1) from embeddings w
		where w.kind = '%[1]s' and split_part(w.id, '#', 1) > $1
		order by 1
		limit $2`, owner.windowKind)
}

func (owner wholeTextOwner) retire() string {
	return fmt.Sprintf(`
		with picked as (
			select e.kind, e.id from embeddings e
			where e.kind = '%[1]s' and e.id = any($1::text[])
			  and exists (
				select 1 from embeddings w
				where w.kind = '%[2]s' and split_part(w.id, '#', 1) = '%[3]s' || e.id
				  and w.embedding is not null
				  and w.embedded_hash is not null and w.embedded_hash = w.content_hash
			  )
			for update skip locked
		)
		delete from embeddings using picked
		where embeddings.kind = picked.kind and embeddings.id = picked.id`,
		owner.kind, owner.windowKind, owner.ownerPrefix)
}

func (owner wholeTextOwner) pass(ctx context.Context, pool *store.Pool, after string, limit int) (retired int, next string, err error) {
	keys, err := owner.listOwners(ctx, pool, after, limit)
	if err != nil {
		return 0, "", fmt.Errorf("list the owners of the %s windows: %w", owner.windowKind, err)
	}
	if len(keys) == limit {
		next = keys[len(keys)-1]
	}
	ids := make([]string, 0, len(keys))
	for _, key := range keys {
		if id, ok := strings.CutPrefix(key, owner.ownerPrefix); ok {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return 0, next, nil
	}
	tag, err := pool.Exec(ctx, owner.retire(), ids)
	if err != nil {
		return 0, next, fmt.Errorf("retire the whole-text embeddings of the %ss behind their windows: %w", owner.kind, err)
	}
	return int(tag.RowsAffected()), next, nil
}

func (owner wholeTextOwner) listOwners(ctx context.Context, pool *store.Pool, after string, limit int) ([]string, error) {
	var keys []string
	if err := pool.SendBatch(ctx, owner.ownersRead(after, limit, &keys)).Close(); err != nil {
		return nil, err
	}
	return keys, nil
}

const ownersStatementTimeout = 140 * time.Second

func (owner wholeTextOwner) ownersRead(after string, limit int, keys *[]string) *pgx.Batch {
	batch := &pgx.Batch{}
	store.QueueBoundedRead(batch, ownersStatementTimeout)
	batch.Queue(owner.owners(), after, limit).Query(func(rows pgx.Rows) error {
		var err error
		*keys, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	return batch
}

func (s *Service) retireWholeText(ctx context.Context, cursors map[string]string, tick *BlockIndexTick) error {
	next := make(map[string]string, len(wholeTextOwners))
	for _, owner := range wholeTextOwners {
		next[owner.kind] = cursors[owner.kind]
	}
	tick.Cursor.Retire = next
	budget := blockIndexRetireBatch
	for _, owner := range wholeTextOwners {
		if budget <= 0 {
			break
		}
		retired, after, err := owner.pass(ctx, s.store.Pool, cursors[owner.kind], budget)
		if err != nil {
			return err
		}
		tick.Retired += retired
		budget -= retired
		next[owner.kind] = after
	}
	return nil
}

func (s *Service) stillLiveAhead(liveAhead liveAheadDocuments, document owedDocument) bool {
	found, ok := liveAhead[document.id]
	return ok && found.version == document.version &&
		found.markedAt.Equal(document.markedAt) && s.srv.GetDoc(document.id) == nil
}

func (liveAhead liveAheadDocuments) forgetUnlisted(after string, owed []owedDocument, full bool) {
	listed := make(map[string]struct{}, len(owed))
	for _, document := range owed {
		listed[document.id] = struct{}{}
	}
	for id := range liveAhead {
		_, found := listed[id]
		if !found && id > after && (!full || id <= owed[len(owed)-1].id) {
			delete(liveAhead, id)
		}
	}
}

func (s *Service) owedDocuments(ctx context.Context, after string) ([]owedDocument, error) {
	var cursor any
	if after != "" {
		cursor = after
	}
	rows, err := s.store.Pool.Query(ctx, `
		select b.artifact_id::text,
		       coalesce((select max(v.number) from artifact_versions v
		                 where v.artifact_id = b.artifact_id and `+versions.IsDocument("v")+`), 0),
		       (select p.marked_at from doc_settlements_pending p where p.artifact_id = b.artifact_id)
		from (
			(select n.artifact_id from document_block_versions n
			 where n.version is null and ($1::uuid is null or n.artifact_id > $1::uuid)
			   and not `+refs.DocumentRetired("n.artifact_id")+`
			 order by n.artifact_id limit $2)
			union all
			(select o.artifact_id from document_block_versions o
			 where o.version is not null and `+refs.OwedMarkListed("o", "$3::integer")+`
			   and ($1::uuid is null or o.artifact_id > $1::uuid)
			   and not `+refs.DocumentRetired("o.artifact_id")+`
			 order by o.artifact_id limit $2)
		) b
		order by b.artifact_id
		limit $2
	`, cursor, blockIndexDocumentBatch, s.markingRule)
	if err != nil {
		return nil, fmt.Errorf("list the documents owed a block index: %w", err)
	}
	defer rows.Close()
	owed := []owedDocument{}
	for rows.Next() {
		var document owedDocument
		var markedAt *time.Time
		if err := rows.Scan(&document.id, &document.version, &markedAt); err != nil {
			return nil, fmt.Errorf("scan a document owed a block index: %w", err)
		}
		if markedAt != nil {
			document.markedAt = *markedAt
		}
		owed = append(owed, document)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the documents owed a block index: %w", err)
	}
	return owed, nil
}

func (s *Service) reindexOwedText(ctx context.Context, source refs.Owed) (bool, error) {
	switch source.Kind {
	case "comment", "ask", "message":
		return refs.ReindexOwed(ctx, s.store.Pool, source, s.origins)
	case "artifact":
		return s.drainOwedDocument(ctx, source)
	case "scope":
		if err := s.reindexScope(ctx, source.ID); err != nil {
			return false, err
		}
		return refs.SettleOwed(ctx, s.store.Pool, source)
	}
	return false, fmt.Errorf("re-index %s %s: not a kind the queue holds", source.Kind, source.ID)
}

func oweDocumentIndex(ctx context.Context, exec refs.Execer, artifactID string, rule int) error {
	if _, err := exec.Exec(ctx, oweDocumentIndexStatement, artifactID, rule); err != nil {
		return fmt.Errorf("owe document %s a block index: %w", artifactID, err)
	}
	return nil
}

func queueDocumentIndexOwed(ctx context.Context, tx pgx.Tx, artifactID string, rule int) error {
	return writeExec(ctx, tx, fmt.Sprintf("owe document %s a block index", artifactID), oweDocumentIndexStatement, artifactID, rule)
}

var oweDocumentIndexStatement = `
	insert into document_block_versions (artifact_id, store_owed_at, store_owed_rule)
	select id, now(), $2::integer from artifacts where id = $1::uuid
	on conflict (artifact_id) do update set version = null,
		store_owed_at = coalesce(document_block_versions.store_owed_at, excluded.store_owed_at),
		store_owed_rule = ` + refs.OwedRuleKept("document_block_versions", "excluded.store_owed_rule") + `
`

func (s *Service) drainOwedDocument(ctx context.Context, source refs.Owed) (bool, error) {
	tx, err := s.store.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	settled, err := refs.SettleOwed(ctx, tx, source)
	if err != nil || !settled {
		return false, err
	}
	if err := oweDocumentIndex(ctx, tx, source.ID, s.markingRule); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

func (s *Service) reindexScope(ctx context.Context, doc string) error {
	sources, err := refs.ScopeSources(ctx, s.store.Pool, doc)
	if err != nil {
		return err
	}
	for _, source := range sources {
		if source.Kind != "artifact" {
			if _, err := refs.ReindexScopeSource(ctx, s.store.Pool, source.Kind, source.ID, s.origins); err != nil {
				return err
			}
			continue
		}
		body, _, found, err := refs.SourceText(ctx, s.store.Pool, source.Kind, source.ID)
		if err != nil {
			return err
		}
		if !found || !refs.HoldsQuestionCandidate(body, s.origins) {
			continue
		}
		if err := oweDocumentIndex(ctx, s.store.Pool, source.ID, s.markingRule); err != nil {
			return err
		}
	}
	return nil
}

var owedBlockIndexCondition = "b.version is null or " + refs.OwedMarkListed("b", "$2::integer")

func (s *Service) indexOwedDocument(ctx context.Context, document owedDocument, settle *refs.Owed) (indexed, liveAhead bool, err error) {
	if document.version == 0 {
		return false, false, nil
	}
	schema, err := schemaContextOf(ctx)
	if err != nil {
		return false, false, err
	}
	markdown, blocks, tree, hasState, err := s.indexedRead(ctx, document.id, schema)
	var unreadable error
	switch {
	case ctx.Err() != nil:
		return false, false, ctx.Err()
	case errors.Is(err, ErrDocumentUnloadable), errors.Is(err, ErrDocOutsideSchema):
		unreadable = err
	case err != nil:
		return false, false, err
	}
	// A tree the pass cannot read leaves the version's totals to the next edit of its rendering,
	// which owes them (measureOwedIndexTotals), and totals a version already stored of that
	// rendering are not measured again; the index itself reads only the text.
	var totalsTree *pmdoc.Node
	if unreadable == nil && hasState {
		_, stored, err := readStoredTotals(ctx, s.store.Pool, document.id, markdown, schema)
		if err != nil {
			return false, false, err
		}
		if !stored {
			totalsTree = tree
			if totalsTree == nil {
				totalsTree, _ = s.indexedTree(ctx, document.id, schema)
				if ctx.Err() != nil {
					return false, false, ctx.Err()
				}
			}
		}
	}

	tx, err := s.store.Pool.BeginTx(ctx, pgx.TxOptions{BeginQuery: wholeVersionBeginQuery})
	if err != nil {
		return false, false, err
	}
	defer tx.Rollback(ctx)
	queued, _ := queueWrites(withWholeVersionBound(ctx), tx)
	owner, _, err := lockArtifactOwner(queued, tx, document.id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	if owner.Retired {
		return false, false, nil
	}
	var version int
	var stored string
	var stamp *int
	var declared int
	var versionAt time.Time
	var owed bool
	var markedAt *time.Time
	err = tx.QueryRow(queued, `
		select v.number, v.text, v.renderer_version, v.declared, v.created_at,
		       `+owedBlockIndexCondition+`,
		       (select p.marked_at from doc_settlements_pending p where p.artifact_id = b.artifact_id)
		from document_block_versions b
		join lateral (
			select latest.number, `+versions.TextOf("latest")+` as text, latest.renderer_version,
			       coalesce(`+versions.SchemaVersionOf("latest")+`, 0) as declared, latest.created_at
			from artifact_versions latest
			where latest.artifact_id = b.artifact_id and `+versions.IsDocument("latest")+`
			order by latest.number desc limit 1
		) v on true
		where b.artifact_id = $1
	`, document.id, s.markingRule).Scan(&version, &stored, &stamp, &declared, &versionAt, &owed, &markedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("re-read the block index owed by %s: %w", document.id, err)
	}
	if version != document.version || !owed {
		return false, false, nil
	}
	switch {
	case unreadable != nil || !hasState:
		if unreadable != nil {
			s.log().Warn("dispatch: block index cannot read the document; its latest version is indexed with no blocks",
				"artifact", document.id, "error", LoggedError(unreadable))
		}
		markdown, blocks = stored, nil
	case markedAt != nil && markdown != stored:
		return false, true, nil
	case markedAt == nil && !holdsRendering(schema, stored, stamp, declared, markdown):
		s.log().Warn("dispatch: block index read text that is not the document's latest version; the document stays owed for a later pass",
			"artifact", document.id, "version", version)
		return false, false, nil
	}
	if settle != nil {
		owes, err := refs.StillOwed(queued, tx, *settle)
		if err != nil || !owes {
			return false, false, err
		}
	}
	published, err := s.indexStoredVersion(queued, tx, owner, document.id, version, versionAt, markdown, blocks, nil, pmdoc.WholeDocument(totalsTree))
	if err != nil {
		return false, false, err
	}
	if s.afterBlockIndexWrite != nil {
		if err := s.afterBlockIndexWrite(document.id); err != nil {
			return false, false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, false, err
	}
	if published.ID != 0 {
		s.events.Publish(published)
	}
	return true, false, nil
}

// indexedRead is the text an index pass reads of a document (the owed-document pass, the window
// arm, the excerpt reconciliation), as textWithBlocksAndState reads it, the offsets of its blocks,
// and the tree that read took it from where the read holds one: a cold read that folded the stored
// history hands its tree over beside its rendering, so the owed-document pass measures the
// version's totals over it (recordVersionTotals) rather than loading the document a second time
// (indexedTree). A rendering from the read cache or the resident room comes with no tree.
func (s *Service) indexedRead(ctx context.Context, artifactID string, schema pmdoc.SchemaContext) (markdown string, blocks []pmdoc.BlockOffset, tree *pmdoc.Node, hasState bool, err error) {
	read, tree, err := s.readDocument(ctx, artifactID, schema)
	switch {
	case err != nil:
		return "", nil, nil, false, err
	case read != nil:
		return read.markdown, renderedBlockOffsets(read.blocks), tree, true, nil
	case tree == nil:
		return "", nil, nil, false, nil
	}
	rendered, err := renderDocumentTree(schema, tree)
	if err != nil {
		return "", nil, tree, false, err
	}
	return rendered.markdown, rendered.offsets, tree, true, nil
}

// indexedTree is the tree of artifactID the server serves, as the owed-document pass reads its
// text (textWithBlocksAndState): the resident room's, or the stored state's where no room holds
// it. The pass measures its version's totals over it (recordVersionTotals), which a rendering's
// text alone cannot give: a list whose spread the tree does not hold reads back holding one.
func (s *Service) indexedTree(ctx context.Context, artifactID string, schema pmdoc.SchemaContext) (*pmdoc.Node, error) {
	tree, held, err := s.heldTree(ctx, artifactID, schema)
	if err != nil || held {
		return tree, err
	}
	return s.storedTree(ctx, artifactID, schema)
}

// backfillVersionTotals records, for at most blockIndexDocumentBatch documents past after in id
// order, the totals of the latest version of each document whose block index stands at a version
// and that holds no totals this build measured: one whose versions were all written before the
// totals were kept, which no owed index reaches, since the totals are part of the block index
// (version_totals.go). Every version a build that keeps them writes records its totals
// (writeVersionTx, indexStoredVersion), so once a batch past the last such document lists fewer
// than the batch, the process has backfilled every one and the pass reads nothing more. A
// document whose totals the measure refuses stays without them: its next edit owes its index.
// It answers whether the batch was full; the next tick starts after the cursor it leaves.
func (s *Service) backfillVersionTotals(ctx context.Context, after string, tick *BlockIndexTick) (bool, error) {
	schema, err := schemaContextOf(ctx)
	if err != nil {
		return false, err
	}
	identity := schema.Identity()
	if completed := s.totalsBackfilled.Load(); completed != nil && completed.Identity() == identity {
		return false, nil
	}
	if tick.Cursor.TotalsContext != identity {
		after = ""
	}
	tick.Cursor.TotalsContext = identity
	var cursor any
	if after != "" {
		cursor = after
	}
	rows, err := s.store.Pool.Query(ctx, `
		select b.artifact_id::text from document_block_versions b
		where b.version is not null and ($1::uuid is null or b.artifact_id > $1::uuid)
		  and not `+refs.DocumentRetired("b.artifact_id")+`
		  and not exists (
		      select 1 from document_version_totals t
		      where t.artifact_id = b.artifact_id and t.schema_version = $3 and t.renderer_version = $4 and t.schema_context = $5)
		order by b.artifact_id
		limit $2
	`, cursor, blockIndexDocumentBatch, schema.Version(), pmdoc.RendererVersion, identity[:])
	if err != nil {
		return false, fmt.Errorf("list the documents with no stored totals: %w", err)
	}
	documents, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return false, fmt.Errorf("list the documents with no stored totals: %w", err)
	}
	for _, document := range documents {
		recorded, err := s.recordIndexedTotals(ctx, document)
		switch {
		case ctx.Err() != nil:
			return false, ctx.Err()
		case err != nil:
			s.log().Warn("dispatch: block index recorded no totals of a document", "artifact", document, "error", LoggedError(err))
		case recorded:
			tick.Totals++
		}
		tick.Cursor.Totals = document
	}
	full := len(documents) == blockIndexDocumentBatch
	if !full {
		tick.Cursor.Totals = ""
		s.totalsBackfilled.Store(&schema)
	}
	return full, nil
}

// recordIndexedTotals measures and records the totals of the latest version of artifactID over the
// tree the server serves (indexedTree), where that tree's rendering holds the version's text by the
// rule the owed-document pass indexes by (holdsRendering), and reports whether it measured them.
func (s *Service) recordIndexedTotals(ctx context.Context, artifactID string) (bool, error) {
	schema, err := schemaContextOf(ctx)
	if err != nil {
		return false, err
	}
	markdown, _, hasState, err := s.textWithBlocksAndState(ctx, artifactID, schema)
	if err != nil || !hasState {
		return false, err
	}
	tree, err := s.indexedTree(ctx, artifactID, schema)
	if err != nil || tree == nil {
		return false, err
	}
	tx, err := s.store.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var version int
	var stored string
	var stamp *int
	var declared int
	err = tx.QueryRow(ctx, `
		select latest.number, `+versions.TextOf("latest")+`, latest.renderer_version,
		       coalesce(`+versions.SchemaVersionOf("latest")+`, 0)
		from artifact_versions latest
		where latest.artifact_id = $1 and `+versions.IsDocument("latest")+`
		order by latest.number desc limit 1
	`, artifactID).Scan(&version, &stored, &stamp, &declared)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the latest version of %s: %w", artifactID, err)
	}
	if !holdsRendering(schema, stored, stamp, declared, markdown) {
		return false, nil
	}
	if _, err := recordVersionTotals(ctx, tx, artifactID, version, markdown, pmdoc.WholeDocument(tree), nil); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

const versionTotalsWholeSite = "MeasureVersionTotals"

func (s *Service) indexStoredVersion(ctx context.Context, tx pgx.Tx, owner artifactOwner, artifactID string, version int, versionAt time.Time, markdown string, blocks []pmdoc.BlockOffset, tree, totalsTree *pmdoc.SparseDocument) (model.Event, error) {
	eventID, err := versionEventID(ctx, tx, owner, artifactID, version)
	if err != nil {
		return model.Event{}, err
	}
	publicationSeq := graphstore.LatestEvent
	_, stated, err := s.indexRenderedVersion(ctx, tx, artifactID, version, versionAt, markdown, blocks, tree, nil, &publicationSeq)
	if err != nil {
		return model.Event{}, err
	}
	if totalsTree != nil {
		s.blockWork().wholeDocument(versionTotalsWholeSite, wholeCauseOwedIndex)
		if _, err := recordVersionTotals(ctx, tx, artifactID, version, markdown, totalsTree, nil); err != nil {
			return model.Event{}, err
		}
	}
	if ledger := queueFor(ctx, tx); ledger != nil {
		if err := ledger.runQueue(ctx, nil); err != nil {
			return model.Event{}, err
		}
	}
	publishes, err := refs.Unstamped(ctx, tx, "artifact", artifactID)
	if err != nil {
		return model.Event{}, err
	}
	payload := model.ReferencesPublishedEventPayload{ArtifactID: artifactID, Version: version}
	if eventID != graphstore.NoEvent {
		payload.VersionEventID = &eventID
	}
	var published model.Event
	if err := write(ctx, tx, func(b *store.WriteBatch) error {
		if publishes {
			if err := s.events.QueueAppend(b, model.Event{
				Type: "references.published", Actor: model.Actor{Kind: "system", ID: "block-index"},
				Payload: payload,
			}, func(event model.Event) { published = event }); err != nil {
				return err
			}
			refs.QueueStamp(b, "artifact", artifactID)
		}
		graphstore.QueueCaused(b, stated, eventID)
		return nil
	}); err != nil {
		return model.Event{}, err
	}
	return published, nil
}

func versionEventID(ctx context.Context, tx pgx.Tx, owner artifactOwner, artifactID string, version int) (int64, error) {
	eventID := graphstore.NoEvent
	batch := &pgx.Batch{}
	restore := store.QueueStatementTimeout(batch, versionEventStatementTimeout)
	batch.Queue(`
		select id from events
		where (issue_key = $1 or artifact_id = $2::uuid)
		  and (type = 'artifact.version' and payload->>'artifact_id' = $3 and payload->'version'->>'number' = $4
		       or $5 and type = 'artifact.created' and payload->'artifact'->>'id' = $3
		       or $5 and type = 'issue.created' and issue_key = $1
		          and exists (select 1 from artifacts a where a.id = $2::uuid and a.is_primary))
		order by id desc
		limit 1
	`, owner.IssueKey, artifactID, artifactID, strconv.Itoa(version), version == 1).QueryRow(func(row pgx.Row) error {
		if err := row.Scan(&eventID); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return nil
	})
	restore()
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return graphstore.NoEvent, fmt.Errorf("read the event that recorded version %d of %s: %w", version, artifactID, err)
	}
	return eventID, nil
}

const versionEventStatementTimeout = 140 * time.Second
