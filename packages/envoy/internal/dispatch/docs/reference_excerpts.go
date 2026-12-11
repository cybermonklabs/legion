package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// deferBlockIndexBlocks is the number of blocks above which a document write leaves the block
// index to the block-index reconciliation instead of paying for it in the request, unless
// Deps.DeferBlockIndexBlocks names another number. Not every document defers: one of this many
// blocks or fewer is indexed by its own write, as every document was.
//
// The in-request index costs about 46 µs a block on a two-core pod: refs.BlockIndexing.Queue
// writes two rows a block, one in document_blocks and one in document_block_texts. At the bound
// itself a write of a list of 1,999 blocks took 234, 239 and 252 ms against 144, 145 and 157 ms
// for the same list one block longer, which defers - 92 ms for 2,000 blocks - and the same
// difference at 5,000 blocks is 239 ms, 48 µs a block. The heavy write measured for
// sjawhar/legion#2519 agrees: its 8,000-item list body is 8,001 blocks and spends 347 ms in
// IndexDocumentReferences, 43 µs a block, of a request total of 939-1,130 ms against the 1 s that
// write is held to. A bullet list is one block for the list and one for each item's paragraph; the
// list item itself is no block.
//
// The budget this holds the in-request index to is a tenth of that 1 s, 100 ms, which is well
// inside the ±150 ms by which this pod moves the same byte-identical write, so the block index of
// a document that stays inline is never what carries its write past the bound. 100 ms ÷ 48 µs a
// block is 2,083 blocks, and the bound is 2,000 of them, the 92 ms measured above. A document of
// 1,999 blocks is indexed by its own write and pays that there; one of 2,001 pays nothing in the
// request, and its blocks reach the index out of it, through the block-index reconciliation,
// which indexes every document owed one and runs every BlockIndexReconcileInterval, 30 s
// (RunBlockIndexReconciliation, block_index.go). The settlement the write queues indexes them
// only where it writes a version of its own, which it does only where the document changed after
// that write (contentChangedSinceVersion, mutation.go), so an upload nothing follows is the
// reconciliation's. The 8,000-item list pays nothing instead of 347 ms.
const deferBlockIndexBlocks = 2000

// IndexDocumentReferences indexes version's markdown, which the calling transaction has just
// stored as the document's version (indexDocument): its references, each mention's excerpt and
// its blocks, all from the rendering of the tree that transaction wrote. An upload that changes
// the document renders it twice - ReplaceText's render of the replacement, which is the version's
// markdown, and applyLive's render of the fork, which the ledger records - so the excerpts and
// blocks are cut from applyLive's render only when the two agree. A write above the inline block
// bound leaves its blocks to the block-index reconciliation (deferBlockIndexBlocks).
// It refuses a context that was not joined.
//
// The version's time, which dates its new references and blocks, is the transaction's now()
// (Ledger.Now): every writer of a version in a joined transaction dates it so, by the column's
// default or explicitly (NextVersion), and its row may not be written yet - its insert can be
// queued for the write phase like the index's own writes.
//
// Its second result is what the block index states in the node and tuple store, the removals a
// person's own write of this transaction made of answered asks' blocks of the document among it
// (removalsOf), which the caller appends under the event it goes on to queue for this version,
// right after that event (graphstore.QueueCaused), in this same write phase.
func (s *Service) IndexDocumentReferences(ctx context.Context, artifactID string, version int, markdown string) (model.ReferenceChanges, graphstore.Uncaused, error) {
	tx, joined := txFromContext(ctx)
	if !joined {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, errUnjoined
	}
	ledger := ledgerFrom(ctx)
	versionAt, err := ledger.Now(ctx)
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	rendered := ledger.writtenRendering(artifactID)
	if rendered.tree != nil && rendered.markdown != markdown {
		s.log().Warn("dispatch: a document version left its reference excerpts and blocks to the reconciliation: the tree its transaction wrote does not render as the version's markdown",
			"artifact", artifactID, "version", version)
		rendered = renderedTree{}
	}
	// Above the service's bound (blockIndexBound, deferBlockIndexBlocks unless a test names
	// another) the write indexes this version's references alone: migration 0122's trigger marked
	// the document owed a block index (document_block_versions.version null) when the version's
	// row was inserted, indexDeferredVersion adds this build's own mark (queueDocumentIndexOwed),
	// and nothing here settles either, so the block-index reconciliation
	// (RunBlockIndexReconciliation) indexes the blocks and the mentions they hold out of the
	// request. The typed-node pass still runs here, so a decision is a node, with its ties and
	// their rows, in the transaction that accepts it, whatever the size of its document
	// (indexDeferredVersion).
	if s.defersBlocks(rendered) {
		s.log().Info("dispatch: a document version left its blocks to the block-index reconciliation: it holds more blocks than a write indexes in its own request",
			"artifact", artifactID, "version", version, "blocks", len(rendered.offsets), "bound", s.blockIndexBound)
		return s.indexDeferredVersion(ctx, tx, artifactID, version, versionAt, markdown, rendered)
	}
	return s.indexDocument(ctx, tx, artifactID, version, versionAt, markdown, rendered, nil)
}

// defersBlocks reports whether a version write whose transaction wrote rendered leaves the
// version's blocks to the block-index reconciliation (IndexDocumentReferences): its tree holds more
// blocks than the service's bound (blockIndexBound, deferBlockIndexBlocks unless a test names
// another).
func (s *Service) defersBlocks(rendered renderedTree) bool {
	return rendered.tree != nil && len(rendered.offsets) > s.blockIndexBound
}

// IndexCreatedSpec indexes version, the first version of the spec this transaction creates as
// artifactID, whose markdown SeedText stored, in the create's own transaction, as every version
// write indexes its own (IndexDocumentReferences): its block index, its references and their
// excerpts, and its block graph, typed nodes among them. It answers what that index answers for
// issue.created: the targets it moved, which the event names, and what it states, which the event
// causes. The create owes the spec nothing that index wrote. nodes is the create's pass over its
// asks, requirements, checks and plan tasks, nil for a spec that holds none of them, which opens
// the spec's asks and appends their events (CreatedSpecNodes.OpenAsks, QueueAskEvents); each row
// is written once. The version's own index writes the decisions' and readings' nodes at any size.
// Within the inline bound it writes every block's node, the requirements', checks' and plan
// tasks' among them, with their part_of and serves, and nodes writes none; past it that index
// writes the spec's references and its decisions' and readings' nodes alone and leaves its blocks
// to the reconciliation (indexDeferredVersion), and nodes writes the nodes of its requirements,
// checks and plan tasks, which a create writes at any size (indexBeside).
func (l *Ledger) IndexCreatedSpec(ctx context.Context, artifactID string, version model.Version, markdown string, nodes *CreatedSpecNodes) (model.ReferenceChanges, graphstore.Uncaused, error) {
	changes, stated, err := l.service.IndexDocumentReferences(ctx, artifactID, version.Number, markdown)
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	return changes, stated, nodes.indexBeside(ctx, version)
}

// CreatedSpecNodes is an issue create's pass over the parts of its spec's index that the version's
// own index (Ledger.IndexCreatedSpec) leaves to the create: the spec's asks, opened as settlement
// opens one, and, where that index leaves the version's blocks to the reconciliation, the nodes of
// the spec's requirements, checks and plan tasks. It runs under the project's owner lock that the
// create holds to its commit, since the nodes' addresses name the new issue's key, and reuses the
// seed PrepareSeed checked before the locks, and the fleet, the asks' ids and the transaction's
// time the create read before that lock (ReadAskOpening, Ledger.Now). OpenAsks opens the spec's
// asks before SeedText stores the seed, including native block repairs; only a repair that
// changes the tree renders and encodes it again (PreparedSeed.storeRepairs). indexBeside plans the
// requirements', checks' and plan tasks' nodes with their part_of and serves
// (refs.PlanCreatedBlocks) once the version's own index is planned, QueueCausedStart appends their
// facts under issue.created, and QueueAskEvents appends each ask's own ask.opened. Every write
// rides the ledger's one batch.
type CreatedSpecNodes struct {
	// blockStated is what the requirement, check and plan task pass states, which
	// QueueCausedStart appends under issue.created.
	blockStated graphstore.Uncaused
	ledger      *Ledger
	artifactID  string
	version     model.Version
	prepared    PreparedSeed
	asks        settlementReconciliation
	// blocksBeside says the pass writes the requirement, check and plan task nodes itself
	// (indexBeside): the create's own index (Ledger.IndexCreatedSpec) writes the decisions' and
	// readings' nodes, and within the inline bound every block's node, so the pass writes those
	// only where that index left the blocks to the reconciliation.
	blocksBeside bool
	// planning is the client time the typed pass spends reading and planning under the create's
	// locks, and blockPlanning the same of the requirement, check and plan task pass.
	planning, blockPlanning time.Duration
	// segments are Postgres clock reads around the pass's own writes in the batch, each a
	// select of clock_timestamp() queued in place: the asks' opening (only for a spec that holds
	// one), the requirements', checks' and plan tasks' nodes and projections and their facts
	// caused by issue.created (only where the pass writes them, blocksBeside), and the typed
	// writes caused after issue.created.
	segments [createdSpecSegments]writeSegment
	reported bool
}

// writeSegment is the Postgres clock before and after one run of the pass's writes.
type writeSegment struct{ started, finished time.Time }

// The pass's write segments, in the order the batch runs them.
const (
	askSegment = iota
	blockNodesSegment
	blockCausedSegment
	causedSegment
	createdSpecSegments
)

// CreatedSpecNodes is the pass of a spec this transaction creates as artifactID, nil for a seed
// that holds no ask, requirement, check or plan task block, which so costs no statement: the
// version's own index writes the decisions' and readings' nodes (IndexCreatedSpec), so a seed of
// those alone leaves the pass nothing to write. The pass works beside the version's own index
// (indexBeside).
func (l *Ledger) CreatedSpecNodes(artifactID string, prepared PreparedSeed) *CreatedSpecNodes {
	if !prepared.holdsCreatedNodes() {
		return nil
	}
	return &CreatedSpecNodes{ledger: l, artifactID: artifactID, prepared: prepared}
}

// writesSegment reports whether the pass writes segment: the asks' opening only for a spec that
// holds an ask, the block nodes' two segments only where the pass writes the requirement, check
// and plan task nodes, past the inline bound (blocksBeside), and the typed caused writes always.
func (nodes *CreatedSpecNodes) writesSegment(segment int) bool {
	switch segment {
	case askSegment:
		return len(nodes.prepared.asks) > 0
	case blockNodesSegment, blockCausedSegment:
		return nodes.blocksBeside
	}
	return true
}

// markClock queues a read of Postgres's clock into at, as one statement of the batch.
func (nodes *CreatedSpecNodes) markClock(what string, at *time.Time) error {
	return nodes.ledger.Queue(func(b *store.WriteBatch) error {
		queueClock(b, what, at)
		return nil
	})
}

// queueClock queues a read of Postgres's clock_timestamp() into at on b.
func queueClock(b *store.WriteBatch, what string, at *time.Time) {
	b.Queue(what, `select clock_timestamp()`).QueryRow(func(row pgx.Row) error { return row.Scan(at) })
}

// AskOpening is what an issue create's opening of its spec's asks (CreatedSpecNodes.OpenAsks)
// needs and neither the new issue's key nor its project's owner lock does, which the create reads
// and mints before it takes that lock (ReadAskOpening): whether another build serves, which sets
// the write each new ask's block takes (askReadableWrite), and an id for each of the seed's asks,
// in the seed's order. The asks are dated by the transaction's now(), which the create reads before
// that lock as well (Ledger.Now). A seed that holds no ask has the zero opening.
type AskOpening struct {
	twoBuilds bool
	ids       []string
}

// ReadAskOpening reads and mints the AskOpening of prepared, the seed an issue create stores as
// its spec, before the create takes its project's owner lock. One fleet read serves the asks'
// attributes and, past the inline bound, excerpt compatibility. Only ids minted here enter the
// ledger's initial ask-reference and part-index records: no stored row can predate those UUIDs.
// Later plans read the records left by earlier plans, not an empty replacement. Settlement and
// stored asks keep their reads.
func (l *Ledger) ReadAskOpening(ctx context.Context, prepared PreparedSeed) (AskOpening, error) {
	if len(prepared.asks) == 0 && !l.service.defersBlocks(prepared.rendered) {
		return AskOpening{}, nil
	}
	live, err := processes.Live(ctx, l.writer)
	if err != nil {
		return AskOpening{}, err
	}
	l.excerptFleetRead = true
	l.excerptsByRow = slices.ContainsFunc(live, func(process processes.Process) bool {
		return !process.ExcerptsOwedByDocument
	})
	if len(prepared.asks) == 0 {
		return AskOpening{}, nil
	}
	// kept for one release: roll-window-attributes
	twoBuilds := askBlockReaders(live)
	if l.referenced == nil {
		l.referenced = make(map[refs.Target][]refs.Target)
	}
	if l.askParts == nil {
		l.askParts = make(map[string]refs.ItemIndex)
	}
	ids := make([]string, len(prepared.asks))
	for index := range ids {
		id := uuid.NewString()
		ids[index] = id
		l.referenced[refs.Target{Kind: "ask", ID: id}] = nil
		l.askParts[id] = refs.NewItemIndex()
	}
	return AskOpening{twoBuilds: twoBuilds, ids: ids}, nil
}

// ReadCreatedSpecReferences reads the stored targets independently of the issue's
// number. The create calls it after dependency locks and before its owner lock, so
// the parent's ancestor chain has the same protection as the subsequent pointer check.
// The normal indexing paths still resolve pending rows and deliver refusals in order.
func (l *Ledger) ReadCreatedSpecReferences(ctx context.Context, prepared PreparedSeed, opening AskOpening, artifactID, parent string, author model.Actor) {
	var scan text.PreparedMentions
	if seed := preparedReferences(prepared.rendered, prepared.rendered.markdown, l.service.origins); seed != nil {
		scan = seed.mentions
	} else {
		scan = text.PrepareMentions(prepared.rendered.markdown, l.service.origins)
	}
	texts := []refs.ReferenceText{{Text: prepared.rendered.markdown, Mentions: scan}}
	for _, block := range prepared.asks {
		for _, part := range refs.AskParts(model.Ask{Question: block.question, Options: block.options}) {
			texts = append(texts, refs.ReferenceText{Text: part.Text, Mentions: text.PrepareMentions(part.Text, l.service.origins)})
		}
	}
	pointers := make([]text.Ref, 0, len(prepared.introducedPointers))
	for _, pointer := range prepared.introducedPointers {
		pointers = append(pointers, pointer.Target)
	}
	l.referenceReads = refs.ReadReferences(ctx, l.writer, author, l.service.origins, texts, opening.ids, pointers, artifactID, parent)
}

// OpenAsks opens each ask block of the prepared spec, by author, through settlement's own opening
// in its two halves (createMintedAskBlock, indexOpenedAskBlock): the ask's node, row and author's
// follow, its own references and parts, its ask.opened, and the write of its block's server
// attributes for the fleet as it stands. Each ask takes its id from opening and its time from the
// transaction's now() (Ledger.Now), both read before the create's owner lock (ReadAskOpening). Every
// ask is queued and recorded before any of them reads the spec's question map, so a `#id` one ask
// writes names the ask of the spec's block it names, whichever of the two comes first
// (refs.QuestionMap). It answers the seed the create stores (PreparedSeed.storeRepairs). The asks'
// references and parts are theirs, not the spec's mention index, which the version's own index
// writes. The later document settlement finds each ask open and its block written, and opens and
// writes nothing again.
func (nodes *CreatedSpecNodes) OpenAsks(ctx context.Context, author model.Actor, opening AskOpening) (PreparedSeed, error) {
	asks := nodes.prepared.asks
	if len(asks) == 0 {
		return nodes.prepared, nil
	}
	if len(opening.ids) != len(asks) {
		return PreparedSeed{}, fmt.Errorf("open the asks of the created spec %s: %d ids read for %d asks", nodes.artifactID, len(opening.ids), len(asks))
	}
	started := time.Now()
	defer func() { nodes.planning += time.Since(started) }()
	l := nodes.ledger
	ctx = withLedger(ctx, l)
	now, err := l.Now(ctx)
	if err != nil {
		return PreparedSeed{}, err
	}
	segment := &nodes.segments[askSegment]
	if err := nodes.markClock("start the created spec's ask opening", &segment.started); err != nil {
		return PreparedSeed{}, err
	}
	address := l.artifacts[nodes.artifactID]
	owner := artifactOwner{IssueKey: &address.IssueKey, Project: address.Project, Slug: "spec", Name: "spec.md", Primary: true}
	opened := make([]model.Ask, len(asks))
	follows := make([]openedFollow, len(asks))
	for index, block := range asks {
		if opened[index], follows[index], err = createMintedAskBlock(ctx, l.writer, nodes.artifactID, owner, block, author, opening.ids[index], now); err != nil {
			return PreparedSeed{}, err
		}
	}
	for index, block := range asks {
		if err := l.service.indexOpenedAskBlock(ctx, l.writer, nodes.artifactID, owner, block, opened[index], follows[index], author, opening.twoBuilds, &nodes.asks); err != nil {
			return PreparedSeed{}, err
		}
	}
	if err := nodes.markClock("finish the created spec's ask opening", &segment.finished); err != nil {
		return PreparedSeed{}, err
	}
	if err := nodes.prepared.storeRepairs(&nodes.asks); err != nil {
		return PreparedSeed{}, err
	}
	return nodes.prepared, nil
}

// indexBeside is the pass's share of a create that indexes version, its spec's first, whole in
// its own transaction (Ledger.IndexCreatedSpec), run once that index is planned: the version's own
// index wrote the decisions' and readings' nodes, and, within the inline bound, every block's
// node, so the pass writes the requirement, check and plan task nodes only where that index left
// the version's blocks to the reconciliation (defersBlocks, over the rendering it read), planned
// against what that index leaves the document's block index holding (indexBlocks).
func (nodes *CreatedSpecNodes) indexBeside(ctx context.Context, version model.Version) error {
	if nodes == nil {
		return nil
	}
	nodes.version = version
	l := nodes.ledger
	nodes.blocksBeside = nodes.prepared.blockNodes && l.service.defersBlocks(l.writtenRendering(nodes.artifactID))
	if !nodes.blocksBeside {
		return nil
	}
	ctx = withLedger(ctx, l)
	started := time.Now()
	record, err := indexedVersionOf(ctx, l.writer, nodes.artifactID, version.Number)
	nodes.blockPlanning += time.Since(started)
	if err != nil {
		return err
	}
	return nodes.indexBlocks(ctx, record)
}

// indexBlocks is indexBeside's pass over the requirements, checks and plan tasks, for a spec that
// holds one: their nodes and projections are queued in the block nodes' segment, and what they
// state is held for QueueCausedStart.
func (nodes *CreatedSpecNodes) indexBlocks(ctx context.Context, record refs.IndexedVersion) error {
	if !nodes.prepared.blockNodes {
		return nil
	}
	started := time.Now()
	defer func() { nodes.blockPlanning += time.Since(started) }()
	l := nodes.ledger
	segment := &nodes.segments[blockNodesSegment]
	if err := nodes.markClock("start the created spec's block nodes", &segment.started); err != nil {
		return err
	}
	index, err := heldBlockIndex(ctx, l.writer, nodes.artifactID)
	if err != nil {
		return err
	}
	blocks := offsetBlocks(nodes.prepared.rendered.offsets)
	created, err := refs.PlanCreatedBlocks(ctx, l.writer, index, nodes.artifactID, record, nodes.version.Number,
		nodes.version.CreatedAt, blocks, blockPointers(blocks, nodes.prepared.rendered))
	if err != nil {
		return err
	}
	recordBlockIndex(ctx, l.writer, nodes.artifactID, created.Held())
	if err := write(ctx, l.writer, created.Queue); err != nil {
		return err
	}
	nodes.blockStated = created.Stated()
	return nodes.markClock("finish the created spec's block nodes", &segment.finished)
}

// QueueCausedStart queues on b, right after issue.created and the issue's and spec's own node
// facts, what the requirement, check and plan task pass states, under issue.created and in a
// write segment of its own, and then starts the typed caused segment.
func (nodes *CreatedSpecNodes) QueueCausedStart(b *store.WriteBatch) {
	if nodes == nil {
		return
	}
	if nodes.writesSegment(blockCausedSegment) {
		segment := &nodes.segments[blockCausedSegment]
		queueClock(b, "start the created spec's block caused writes", &segment.started)
		graphstore.QueueCaused(b, nodes.blockStated, graphstore.LatestEvent)
		queueClock(b, "finish the created spec's block caused writes", &segment.finished)
	}
	queueClock(b, "start the created spec's typed caused writes", &nodes.segments[causedSegment].started)
}

// QueueAskEvents queues the shaped ties of the asks OpenAsks opened (writeOpenedAskTies) and each
// ask's ask.opened, with what that event causes, after issue.created. The events take the new
// issue's append, which takes no owner lock: the create holds the board's rank lock by now, and no
// other transaction can write the issue before it commits.
func (nodes *CreatedSpecNodes) QueueAskEvents(ctx context.Context) error {
	if nodes == nil {
		return nil
	}
	started := time.Now()
	defer func() { nodes.planning += time.Since(started) }()
	l := nodes.ledger
	ctx = withLedger(ctx, l)
	if err := nodes.asks.writeOpenedAskTies(ctx, l.writer, nodes.artifactID, nodes.version.Number,
		nodes.prepared.rendered.tree, nodes.prepared.rendered.offsets); err != nil {
		return err
	}
	caused, err := nodes.asks.causedByEvent(nodes.asks.events)
	if err != nil {
		return err
	}
	project := l.artifacts[nodes.artifactID].Project
	if err := appendCausedEvents(ctx, l.service.events, l.writer, nodes.artifactID, project, nodes.asks.events, caused); err != nil {
		return err
	}
	return nodes.markClock("finish the created spec's typed caused writes", &nodes.segments[causedSegment].finished)
}

// EventCount is the ask.opened events this pass adds to the new issue's sequence.
func (nodes *CreatedSpecNodes) EventCount() int {
	if nodes == nil {
		return 0
	}
	return len(nodes.asks.events)
}

// Report writes the pass's one timing record, once, with its status: committed, failed, or
// aborted for a create refused after the pass began. Its times are a client's planning plus
// server clock segments, neither the request's whole time nor the pass's pure server time:
//
//   - planning_ms is the client time spent in the typed pass's reads and plans, under the
//     create's locks, and block_nodes_planning_ms the same of the requirement, check and plan
//     task pass, reported where the pass writes their nodes.
//   - typed_write_ms is the sum of the typed segments, each the Postgres clock between two
//     selects of clock_timestamp() queued in the batch around the pass's own writes: the asks'
//     opening, which the batch runs before the spec's seed append, and the writes caused after
//     issue.created and the issue's and spec's own node facts. It leaves out those other writes.
//   - block_nodes_write_ms is the sum of the requirement, check and plan task segments: their
//     nodes and projections, after the version's own index, and their facts caused by
//     issue.created, before the typed caused writes. It is reported where the pass writes their
//     nodes.
//   - queued_write_envelope_ms is the Postgres clock from the first segment's start to the last's
//     end, a diagnostic that also holds the seed append, the version's insert, the
//     task count, the version's own index, issue.created and the issue's and spec's node facts
//     between the segments.
//   - duration_ms is planning_ms, block_nodes_planning_ms, typed_write_ms and
//     block_nodes_write_ms together.
//
// None of them covers the create's earlier statements of the issue and its spec or its COMMIT.
// timing_complete is false only where the clock reads of a segment the pass writes did not come
// back in order: the segment has no start, finished before it started, or started before the one
// before it finished. Only a committed create whose timing is complete reports the write times;
// any other reports no time but the planning times, never a zero. The version's own index writes
// the decisions' and readings' nodes and projections and, within the inline bound, the
// requirement, check and plan task nodes, so none of these times holds them: the pass times its
// asks' opening, the block nodes it writes past the bound, and its caused writes.
func (nodes *CreatedSpecNodes) Report(status string) {
	if nodes == nil || nodes.reported {
		return
	}
	nodes.reported = true
	complete := true
	var first, previous time.Time
	var typedWritten, blockWritten time.Duration
	for index, segment := range nodes.segments {
		if !nodes.writesSegment(index) {
			continue
		}
		if segment.started.IsZero() || segment.finished.Before(segment.started) || segment.started.Before(previous) {
			complete = false
			break
		}
		if first.IsZero() {
			first = segment.started
		}
		previous = segment.finished
		if index == blockNodesSegment || index == blockCausedSegment {
			blockWritten += segment.finished.Sub(segment.started)
		} else {
			typedWritten += segment.finished.Sub(segment.started)
		}
	}
	fields := []any{
		"issue", nodes.ledger.artifacts[nodes.artifactID].IssueKey, "artifact", nodes.artifactID,
		"version", nodes.version.Number, "status", status, "timing_complete", complete,
		"planning_ms", milliseconds(nodes.planning),
	}
	if nodes.writesSegment(blockNodesSegment) {
		fields = append(fields, "block_nodes_planning_ms", milliseconds(nodes.blockPlanning))
	}
	if status == "committed" && complete {
		fields = append(fields, "typed_write_ms", milliseconds(typedWritten))
		if nodes.writesSegment(blockNodesSegment) {
			fields = append(fields, "block_nodes_write_ms", milliseconds(blockWritten))
		}
		fields = append(fields,
			"queued_write_envelope_ms", milliseconds(previous.Sub(first)),
			"duration_ms", milliseconds(nodes.planning+nodes.blockPlanning+typedWritten+blockWritten))
	}
	nodes.ledger.log().Info("dispatch: created spec typed-node pass", fields...)
}

// milliseconds is d as fractional milliseconds, the unit of the pass's timing record.
func milliseconds(d time.Duration) float64 {
	return float64(d) / float64(time.Millisecond)
}

// indexDeferredVersion indexes one document version whose blocks its write leaves to the
// block-index reconciliation (deferBlockIndexBlocks), written at versionAt, in a transaction
// holding the document owner's lock: its references, as indexUnrenderedVersion indexes them, and
// its decisions, readings and ask blocks through the typed-node pass on its own
// (refs.PlanDecisionNodes), which plans those nodes, their values and their ties' rows from
// rendered, the tree the write left, against what the block index holds (heldBlockIndex), and
// writes them through write. The targets those ties moved are counted with the references'. What
// the pass states, the removals a person's own write of this transaction made of answered asks'
// blocks among it (removalsOf), is answered for the caller's event, as the block index's is. The
// version takes this build's own index mark first (queueDocumentIndexOwed), as indexDocument's
// unrendered one does, so a version the release before indexes first during a roll is drained by
// this build once the roll ends.
func (s *Service) indexDeferredVersion(ctx context.Context, tx pgx.Tx, artifactID string, version int, versionAt time.Time, markdown string, rendered renderedTree) (model.ReferenceChanges, graphstore.Uncaused, error) {
	if err := queueDocumentIndexOwed(ctx, tx, artifactID, s.markingRule); err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	blocks := offsetBlocks(rendered.offsets)
	record, err := indexedVersionOf(ctx, tx, artifactID, version)
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	facts, err := refs.DecisionFacts(ctx, tx, artifactID, record, blocks, rendered.tree, blockPointers(blocks, rendered),
		typedSources(ctx, tx, artifactID, rendered.tree, nil))
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	index, err := heldBlockIndex(ctx, tx, artifactID)
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	decisions, err := refs.PlanDecisionNodes(ctx, tx, index, artifactID, version, versionAt, facts, removalsOf(ctx, artifactID))
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	recordBlockIndex(ctx, tx, artifactID, decisions.Held())
	if err := write(ctx, tx, decisions.Queue); err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	reader := refs.NewReader(ctx, tx, record.Writer, "artifact", artifactID, s.origins)
	changes, err := replaceVersionRefs(ctx, tx, artifactID, version, versionAt, versionMentions(reader, markdown, preparedReferences(rendered, markdown, s.origins)), decisions.Moved(), nil, false, graphstore.NoEvent)
	return changes, decisions.Stated(), err
}

// indexDocument indexes one document version, written at versionAt, in its writer's transaction,
// which holds the document owner's lock, from the render the version's markdown came from:
// indexRenderedVersion with rendered's blocks. The blocks are rendered.offsets; GET …/blocks lists
// one block per offset of the same renderer (assembleRenderedBlocks), so both list one set of blocks. A
// version with no rendering - an upload whose replacement changed nothing, which writes no tree,
// or one whose blocks the write deferred (deferBlockIndexBlocks) - is indexUnrenderedVersion,
// which indexes no blocks: migration 0122's trigger left the document owed when the version's row
// was inserted, for the block-index reconciliation, which reads the document itself. settled is
// the authors a settlement read of the blocks it settles (typedSources), nil for any other write.
// What it answers for the caller's event carries the removals a person's own write of this
// transaction made of answered asks' blocks of the document (removalsOf): planned into the index
// pass's own write where one runs, and queued on their own where none does (queueRemovals).
//
// That trigger's mark is the null version, which the release before this one reads and drains
// too, so during a roll a pod of that release can index this version first and write its rows
// naming no node. Such a version therefore takes this build's own mark as well, in this same
// transaction (queueDocumentIndexOwed), which that release neither reads nor clears: this build's
// reconciliation then indexes the version after it, names every row's node and states what each
// projects (refs.PlanBlocks). A version whose blocks the write deferred takes it in
// indexDeferredVersion.
func (s *Service) indexDocument(ctx context.Context, tx pgx.Tx, artifactID string, version int, versionAt time.Time, markdown string, rendered renderedTree, settled *askBlockSources) (model.ReferenceChanges, graphstore.Uncaused, error) {
	if rendered.tree == nil {
		if err := queueDocumentIndexOwed(ctx, tx, artifactID, s.markingRule); err != nil {
			return model.ReferenceChanges{}, graphstore.Uncaused{}, err
		}
		changes, err := s.indexUnrenderedVersion(ctx, tx, artifactID, version, versionAt, markdown)
		if err != nil {
			return model.ReferenceChanges{}, graphstore.Uncaused{}, err
		}
		removals, err := queueRemovals(ctx, tx, artifactID)
		return changes, removals, err
	}
	return s.indexRenderedVersion(ctx, tx, artifactID, version, versionAt, markdown, offsetBlocks(rendered.offsets), rendered, settled, indexStamp{})
}

// offsetBlocks is the blocks a render's offsets name, as the block index takes them, each with the
// attributes its render found: a typed block that reached the index with none would read as one
// that declares none, where GET …/blocks (assembleRenderedBlocks) answers the same block with them.
func offsetBlocks(offsets []pmdoc.BlockOffset) []model.ArtifactBlock {
	blocks := make([]model.ArtifactBlock, len(offsets))
	for index, offset := range offsets {
		blocks[index] = model.ArtifactBlock{
			ID: offset.ID, Type: offset.Type, From: offset.From, To: offset.To,
			Attributes: offset.Attributes,
		}
	}
	return blocks
}

// indexRenderedVersion indexes one document version, written at versionAt, in a transaction
// holding the document owner's lock: its references, the excerpt of each mention, and its blocks
// with the links each holds (refs.PlanBlocks), all from one reading of markdown over that
// transaction (refs.Reader.Mentions), so the document's own edges, its blocks' and their
// excerpts read the bare keys, `#id`s and short ids it writes alike. The reading resolves the
// short ids for the version's writer, the one its block index states every node and tuple as
// written by (indexedVersionOf). blocks index into markdown, the render they came from; rendered
// supplies its tree and any prepared seed's pointers when the caller holds them, and with no tree
// markdown is read back once (versionTree). The event the caller appends names the counted
// targets the document's references and their excerpts, its blocks and its blocks' links moved
// (replaceVersionRefs), since a node is counted once for each block citing it. The reading, the
// index's plans and the counted targets are worked out where it is called; its writes go through
// write, in the order the index makes them. stamp is the pass's own stamp (indexStamp): the zero
// one for a version write, whose route stamps the rows the pass inserts once it appends the
// version's event, and the late index's of a version whose write left the index to it
// (indexOwedDocument), with which each row the pass inserts is written once, stamped in its insert.
//
// The typed-node pass runs beside the block index, over the facts both take (refs.DecisionFacts),
// in the one plan (refs.PlanBlocks): the index writes every block's node, part_of and block_refs
// row, those of the decisions, readings and ask blocks among them, and the typed nodes' values and
// their authors. A plan that lost the revision fence to a newer version writes neither, since what
// it would state is what that version already stated. settled is the authors a settlement read of
// the blocks it settles, nil for any other caller (typedSources).
//
// Its second result is what the pass states in the node and tuple store, the removals a person's
// own write of this transaction made of answered asks' blocks of the document among it
// (removalsOf, planned into the pass's own write whether or not it won the fence), which the
// caller appends under that same event (graphstore.QueueCaused): the pass writes the block nodes
// itself, because the foreign key on the projection rows needs them, and holds its tuples back
// because on the request path the event does not exist yet.
//
// Whether the block pass won the revision fence (refs.BlockIndexing.Won) decides what its
// reconciliation settles: only a pass that won writes the version's blocks, so only its
// reconciliation settles the document's row of the forms queue (replaceVersionRefs'
// blocksIndexed). A pass that lost - a newer version's
// blocks already stand - writes no block, and it leaves that row owed for the next pass, as it
// leaves the block index's own mark (refs.BlockIndexing.Queue writes nothing for it).
func (s *Service) indexRenderedVersion(ctx context.Context, tx pgx.Tx, artifactID string, version int, versionAt time.Time, markdown string, blocks []model.ArtifactBlock, rendered renderedTree, settled *askBlockSources, stamp indexStamp) (model.ReferenceChanges, graphstore.Uncaused, error) {
	record, err := indexedVersionOf(ctx, tx, artifactID, version)
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	reader := refs.NewReader(ctx, tx, record.Writer, "artifact", artifactID, s.origins)
	seed := preparedReferences(rendered, markdown, s.origins)
	located := versionMentions(reader, markdown, seed)
	rendered.tree = versionTree(s.logger, artifactID, markdown, blocks, rendered.tree)
	pointers := blockPointers(blocks, rendered)
	facts, err := refs.DecisionFacts(ctx, tx, artifactID, record, blocks, rendered.tree, pointers, typedSources(ctx, tx, artifactID, rendered.tree, settled))
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	// The blocks are indexed before the document's own references are reconciled: a first
	// indexing dates a block's mention from the document's refs row for its target, which a
	// surviving target already holds and a new one gets with this same time.
	var texts *refs.PreparedBlockTexts
	if seed != nil {
		texts = seed.texts
	}
	moved, indexBlocks, stated, won, err := planBlockIndex(ctx, tx, s.markingRule, refs.VersionBlocks{
		ArtifactID: artifactID, Record: record, Number: version, At: versionAt,
		Markdown: markdown, Blocks: blocks, Located: located, Pointers: pointers,
		Origins: s.origins, Stamp: stamp.event, Typed: facts, Beside: removalsOf(ctx, artifactID),
		Texts: texts,
	}, stamp.announce)
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	if err := write(ctx, tx, indexBlocks); err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	excerpts := refs.MentionExcerpts(markdown, blocks, located, s.origins)
	changes, err := replaceVersionRefs(ctx, tx, artifactID, version, versionAt, located, moved, excerpts, won, stamp.event)
	return changes, stated, err
}

// indexStamp is what a stored version's index pass stamps its rows with (indexStoredVersion):
// an owed document's late index or a decisions restore whose settlement wrote no version.
// event is the source event each refs and block_refs row the pass inserts
// takes as its source_seq in that insert, and each of the version's block_refs rows it updates
// that holds none takes in that same update (refs.Replacement.Stamped, refs.VersionBlocks.Stamp):
// the event that recorded the version, or graphstore.LatestEvent for the event announce appends.
// The block index queues announce right after its revision fence, its first write
// (refs.BlockIndexing.QueueAnnounced), so that event comes before every row that names it. The
// zero indexStamp, graphstore.NoEvent and no announce, is a pass with none: a version write's,
// whose route stamps the rows the pass inserts once it appends the version's event
// (refs.QueueStamp), and a conversation's late index, which no event records.
type indexStamp struct {
	event    int64
	announce WriteStep
}

// versionMentions resolves a prepared seed's scan of markdown under this transaction's existing
// locks, where the caller found one that is the reader's own (preparedReferences). A nil seed
// keeps the ordinary reader's scan and database resolution.
func versionMentions(reader *refs.Reader, markdown string, seed *seedRenderingMetadata) []text.Located {
	if seed != nil {
		return reader.ResolveMentions(seed.mentions)
	}
	return reader.Mentions(markdown)
}

// preparedReferences is the seed's prepared mention scan and any block cuts where they were cut from
// markdown under origins, the list the indexing service reads with. A seed prepared under any
// other list answers nil, and the index scans and cuts the text itself.
func preparedReferences(rendered renderedTree, markdown string, origins text.Origins) *seedRenderingMetadata {
	if rendered.seed == nil || rendered.markdown != markdown || !rendered.seed.origins.Equal(origins) {
		return nil
	}
	return rendered.seed
}

// versionTree is the tree a version's markdown was rendered from: tree, when its caller holds it,
// and otherwise markdown read back, which only a version holding blocks whose pointers or typed
// nodes the index writes needs (refs.HoldsTypedBlocks). A version whose markdown does not read
// back is indexed with no pointers and no typed facts, as one the server cannot read is with no
// blocks, and logged to logger, the indexing service's (logTo).
func versionTree(logger *slog.Logger, artifactID, markdown string, blocks []model.ArtifactBlock, tree *pmdoc.Node) *pmdoc.Node {
	if tree != nil || len(blocks) == 0 || (!pmdoc.HasLinkKinds() && !refs.HoldsTypedBlocks(blocks)) {
		return tree
	}
	read, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		logTo(logger).Warn("dispatch: a document version's block pointers and typed nodes are not indexed: its markdown does not read back",
			"artifact", artifactID, "error", LoggedError(err))
		return nil
	}
	return read
}

// blockPointers is each `block[]` value of the version (pmdoc.BlockPointers) as the block index
// writes it: none when the version has no blocks; otherwise the pointers a prepared seed listed
// before its transaction (PrepareSeed), or those of rendered's tree, none when the schema declares
// no `block[]` attribute or no tree was read. A caller holding no tree reads it first
// (versionTree), so the version is read back once for its pointers and its typed facts alike.
func blockPointers(blocks []model.ArtifactBlock, rendered renderedTree) []refs.Pointer {
	if len(blocks) == 0 {
		return nil
	}
	var found []pmdoc.BlockPointer
	switch {
	case rendered.seed != nil:
		found = rendered.seed.pointers
	case rendered.tree == nil || !pmdoc.HasLinkKinds():
		return nil
	default:
		found = pmdoc.BlockPointers(rendered.tree)
	}
	return referencePointers(found)
}

func referencePointers(found []pmdoc.BlockPointer) []refs.Pointer {
	pointers := make([]refs.Pointer, len(found))
	for index, pointer := range found {
		pointers[index] = refs.Pointer{Block: pointer.Block, BlockType: pointer.BlockType, Kind: pointer.Attribute, Target: pointer.Target, Targets: pointer.Targets}
	}
	return pointers
}

// indexUnrenderedVersion indexes one document version with no rendering, written at versionAt, in
// a transaction holding the document owner's lock: its references alone, their short ids resolved
// for the version's writer (versionWriterOf). It indexes no blocks, so it leaves the document owed
// to the forms queue (blocksIndexed false), and owes the document's excerpts whole, in one row
// (refs.OweExcerpts, replaceVersionRefs), for the excerpt reconciliation, which reads the document
// itself, or the block-index pass, whichever records the version first.
func (s *Service) indexUnrenderedVersion(ctx context.Context, tx pgx.Tx, artifactID string, version int, versionAt time.Time, markdown string) (model.ReferenceChanges, error) {
	writer, err := versionWriterOf(ctx, tx, artifactID, version)
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	reader := refs.NewReader(ctx, tx, writer, "artifact", artifactID, s.origins)
	return replaceVersionRefs(ctx, tx, artifactID, version, versionAt, reader.Mentions(markdown), nil, nil, false, graphstore.NoEvent)
}

// replaceVersionRefs reconciles the document's references, dated versionAt, to the mentions
// located in its version. With non-nil excerpts it inserts new mentions holding the version's cut
// or known absence (refs.Replacement.QueueWithExcerpts). It still queues refs.QueueRecordExcerpts
// afterward in the same batch to record owed or changed survivors, advance freshness and settle
// eligible excerpt debt, even when no mention needs an UPDATE. With nil excerpts new mentions
// start owed (refs.Replacement.Queue).
//
// It counts the targets moved, which its blocks and their mentions moved, as well. A document
// mention shows the block holding it as its excerpt, so a target whose served answer the record
// moves is counted beside the ones whose edges the version inserted or deleted
// (refs.ExcerptsMoved, worked out here by the record rule before the reconciliation and the
// excerpts are written, in that order, by one write). blocksIndexed says the caller queued the
// version's block index in tx first and that index won the revision fence, which is what lets the
// reconciliation, queued after it, settle the document's row of the forms queue in the statement
// that settles the whole grammar's (refs.Replacement.SettlingForms). stamp is the pass's own stamp
// (indexStamp.event), which each reference it inserts takes in that insert
// (refs.Replacement.Stamped): graphstore.NoEvent for a version write, whose route stamps them
// once it appends the version's event (refs.QueueStamp).
//
// A nil excerpts is a version whose excerpts the write cannot cut: it owes the document's excerpts
// whole, in one row (refs.OweExcerpts), writes none of its mention rows, and moves no freshness,
// so the pass that records the version writes each mention row once where its cut changed. While
// a live server process reads the owed state from each refs row alone (fleetOwesExcerptsByRow,
// read here in tx before the write), it also sets each mention row null (refs.ClearExcerpts), as
// that build's own version write does, so that build serves no excerpt of an older version and its
// reconciliation finds the document.
func replaceVersionRefs(ctx context.Context, tx pgx.Tx, artifactID string, version int, versionAt time.Time, located []text.Located, moved []refs.Target, excerpts map[refs.Target]model.GraphExcerpt, blocksIndexed bool, stamp int64) (model.ReferenceChanges, error) {
	replacement, err := planReplacement(ctx, tx, "artifact", artifactID, text.Refs(located), &versionAt)
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	replacement = replacement.Stamped(stamp)
	if blocksIndexed {
		replacement = replacement.SettlingForms()
	}
	counted := slices.Concat(replacement.Changed(), moved)
	ledger := queueFor(ctx, tx)
	var heldExcerpts refs.ExcerptIndex
	var pending bool
	if ledger != nil {
		heldExcerpts, pending = ledger.excerpts[artifactID]
	}
	var byRow bool
	var writeExcerpts func(b *store.WriteBatch)
	if excerpts != nil {
		var recorded []refs.Target
		if pending {
			recorded = heldExcerpts.Moved(version, replacement.Held(), excerpts)
		} else if recorded, err = refs.ExcerptsMoved(ctx, tx, artifactID, version, replacement.Held(), excerpts); err != nil {
			return model.ReferenceChanges{}, err
		}
		counted = append(counted, recorded...)
		writeExcerpts = func(b *store.WriteBatch) { refs.QueueRecordExcerpts(b, artifactID, version, excerpts) }
	} else {
		if ledger != nil && ledger.excerptFleetRead {
			byRow = ledger.excerptsByRow
		} else if byRow, err = fleetOwesExcerptsByRow(ctx, tx); err != nil {
			return model.ReferenceChanges{}, err
		}
		writeExcerpts = func(b *store.WriteBatch) {
			refs.OweExcerpts(b, artifactID, version)
			if byRow {
				refs.ClearExcerpts(b, artifactID)
			}
		}
	}
	changes, err := refs.CountedChanges(ctx, tx, counted)
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	err = write(ctx, tx, func(b *store.WriteBatch) error {
		if excerpts != nil {
			replacement.QueueWithExcerpts(b, version, excerpts)
		} else {
			replacement.Queue(b)
		}
		writeExcerpts(b)
		return nil
	})
	if err == nil && pending {
		ledger.excerpts[artifactID] = heldExcerpts.Replaced(version, replacement.Held(), excerpts, byRow)
	}
	return changes, err
}

// fleetOwesExcerptsByRow reports whether any live server process (processes.ExcerptsOwedByRow,
// read through db, the version write's transaction) is of a build that reads the excerpts a
// document owes from each of its refs rows alone: one of a build before the owed row
// (reference_excerpt_owed), which registers no row in server_process_excerpts_owed_by_document.
// Such a process serves a mention's stored excerpt while its row's excerpt_version is set,
// whatever the document's owed row says, and its reconciliation lists a document only by a null
// row, so a version that owes its document whole sets each mention row null as well while one
// lives (replaceVersionRefs). A process of that build that registers after this read owes the
// document's rows in its first MarkStaleExcerpts pass only when that pass sees this version: its
// walk reads without locks, so a pass that reads before this write commits leaves the rows
// stamped, and that process serves the older stamped excerpts until the block-index pass this
// write queues records the version. That window is short and of the same class as a rollback's
// (refs.StoredExcerpts). Once no process of that build can serve, the gate reads false on every
// write and the release after this one can delete it with ClearExcerpts' call.
func fleetOwesExcerptsByRow(ctx context.Context, db store.Queryer) (bool, error) {
	return processes.ExcerptsOwedByRow(ctx, db)
}

// planBlockIndex plans the block index of version, one version of a document with its block
// pointers and its typed nodes (refs.PlanBlocks, over version.Typed, the typed-node pass's facts
// read from version.Record, what the version's own row says of it: indexedVersionOf), at the
// marking rule rule of the build planning it, with version.Beside, a write planned for the same
// event that no index pass of its own carries - the removals of answered asks' blocks a person's
// own write made (removalsOf) - planned into it. It decides which of its blocks keep their changed
// version across another renderer version's spelling (refs.BlockIndexing.KeepRespelled), and
// returns the targets it moves, the cited blocks it changes included (refs.BlockIndexing.Cited),
// the step that writes it, what it states in the node and tuple store, held for the event the
// caller appends for the version (refs.BlockIndexing.Stated), and whether it won the revision
// fence (refs.BlockIndexing.Won): the step of a pass that lost writes nothing. It plans against
// what the index holds (heldBlockIndex), and records what this one leaves for a later indexing of
// the same document (recordBlockIndex). Each block's excerpt is cut in the plan, around the
// dashboard URLs of the server's origins, version.Origins. announce, nil for any pass but a late
// index that appends its own event (indexStamp), goes in the step right after the revision fence
// (refs.BlockIndexing.QueueAnnounced).
func planBlockIndex(ctx context.Context, tx pgx.Tx, rule int, version refs.VersionBlocks, announce WriteStep) ([]refs.Target, WriteStep, graphstore.Uncaused, bool, error) {
	index, err := heldBlockIndex(ctx, tx, version.ArtifactID)
	if err != nil {
		return nil, nil, graphstore.Uncaused{}, false, err
	}
	now, err := transactionNow(ctx, tx)
	if err != nil {
		return nil, nil, graphstore.Uncaused{}, false, err
	}
	indexing, err := refs.PlanBlocks(ctx, tx, index, rule, now, version)
	if err != nil {
		return nil, nil, graphstore.Uncaused{}, false, err
	}
	if err := indexing.KeepRespelled(ctx, tx); err != nil {
		return nil, nil, graphstore.Uncaused{}, false, err
	}
	// Later plans of a pending artifact (RegisterPendingArtifact) see every citation the transaction queued.
	var cited []refs.Target
	ledger := queueFor(ctx, tx)
	_, pending := pendingArtifact(ctx, version.ArtifactID)
	if ledger != nil && pending {
		cited = indexing.CitedBy(ledger.referenced, ledger.blockIndexes)
	} else {
		if cited, err = indexing.Cited(ctx, tx); err != nil {
			return nil, nil, graphstore.Uncaused{}, false, err
		}
	}
	recordBlockIndex(ctx, tx, version.ArtifactID, indexing.Held())
	indexBlocks := func(b *store.WriteBatch) error {
		return indexing.QueueAnnounced(b, announce)
	}
	return slices.Concat(indexing.Moved(), cited), indexBlocks, indexing.Stated(), indexing.Won(), nil
}

// heldBlockIndex is what artifactID's block index holds as a plan of it reads it: as the
// transaction's own queued indexing of the document leaves it, when there is one
// (recordBlockIndex), initially empty for a registered pending artifact, else as read in tx.
func heldBlockIndex(ctx context.Context, tx pgx.Tx, artifactID string) (refs.BlockIndex, error) {
	if ledger := queueFor(ctx, tx); ledger != nil {
		if index, held := ledger.blockIndexes[artifactID]; held {
			return index, nil
		}
	}
	return refs.ReadBlockIndex(ctx, tx, artifactID)
}

// recordBlockIndex records index as what artifactID's block index holds once the plan this
// transaction has just queued is written, which a later plan of the same document in the
// transaction reads (heldBlockIndex). Nothing is recorded where no ledger queues tx's writes: the
// plan's writes then ran at once, and a later read finds them in the table.
func recordBlockIndex(ctx context.Context, tx pgx.Tx, artifactID string, index refs.BlockIndex) {
	ledger := queueFor(ctx, tx)
	if ledger == nil {
		return
	}
	if ledger.blockIndexes == nil {
		ledger.blockIndexes = make(map[string]refs.BlockIndex)
	}
	ledger.blockIndexes[artifactID] = index
}

// indexedVersionOf is what version's own row says of its block index (refs.IndexedVersion): the
// document's ref_key, issue and scope, from its address as this transaction leaves it
// (addressOfDocument), and the version's writer (versionWriterOf).
func indexedVersionOf(ctx context.Context, tx pgx.Tx, artifactID string, version int) (refs.IndexedVersion, error) {
	address, err := addressOfDocument(ctx, tx, artifactID)
	if err != nil {
		return refs.IndexedVersion{}, err
	}
	writer, err := versionWriterOf(ctx, tx, artifactID, version)
	if err != nil {
		return refs.IndexedVersion{}, err
	}
	record := refs.IndexedVersion{RefKey: address.RefKey, Issue: address.IssueKey, Writer: writer}
	record.Project, record.Parties = graphstore.SessionScope(address.Project, address.Session)
	return record, nil
}

// versionWriterOf is the writer version's own row records, its first author: from the version
// this transaction queued and has not written where that is the version, which no read of the
// table answers yet, and else from the stored row (refs.ReadIndexedVersion). A version that
// records no author has the zero actor, nobody.
func versionWriterOf(ctx context.Context, tx pgx.Tx, artifactID string, version int) (model.Actor, error) {
	if ledger := queueFor(ctx, tx); ledger != nil {
		if pending, queued := ledger.latest[artifactID]; queued && pending.Number == version {
			if len(pending.Authors) > 0 {
				return pending.Authors[0], nil
			}
			return model.Actor{}, nil
		}
	}
	record, err := refs.ReadIndexedVersion(ctx, tx, artifactID, version)
	if err != nil {
		return model.Actor{}, err
	}
	return record.Writer, nil
}

// planReplacement plans the reconciliation of fromKind/fromID's references with found, a new edge
// dated insertedAt (nil: the transaction's time), against the source's edges as the transaction's
// own queued reconciliation of it leaves them, when there is one, else as read in tx, and records
// what this one leaves.
func planReplacement(ctx context.Context, tx pgx.Tx, fromKind, fromID string, found []text.Ref, insertedAt *time.Time) (refs.Replacement, error) {
	return planReplacementOver(ctx, tx, fromKind, fromID, found, insertedAt, nil, false)
}

// planReplacementOver is planReplacement given what an earlier read of this transaction found
// the source's edges to be (stored, with read true): the transaction's own queued reconciliation
// of the source still comes first, then that read, and only with neither a read of its own in tx.
func planReplacementOver(ctx context.Context, tx pgx.Tx, fromKind, fromID string, found []text.Ref, insertedAt *time.Time, stored []refs.Target, read bool) (refs.Replacement, error) {
	ledger := queueFor(ctx, tx)
	source := refs.Target{Kind: fromKind, ID: fromID}
	var replacement refs.Replacement
	held, known := stored, read
	if ledger != nil {
		if queued, ok := ledger.referenced[source]; ok {
			held, known = queued, true
		}
	}
	if known {
		replacement = refs.PlanReplaceFrom(held, fromKind, fromID, found, insertedAt)
	} else {
		var err error
		if replacement, err = refs.PlanReplace(ctx, tx, fromKind, fromID, found, insertedAt); err != nil {
			return refs.Replacement{}, err
		}
	}
	if ledger != nil {
		if ledger.referenced == nil {
			ledger.referenced = make(map[refs.Target][]refs.Target)
		}
		ledger.referenced[source] = replacement.Held()
	}
	return replacement, nil
}

// planReplaceCounted is the read half of a reconciliation this package writes: it plans the
// reconciliation of fromKind/fromID's references with found (planReplacement), resolves the
// counted targets it and moved move, and returns those with the step that writes it.
func planReplaceCounted(
	ctx context.Context,
	tx pgx.Tx,
	fromKind, fromID string,
	found []text.Ref,
	insertedAt *time.Time,
	moved []refs.Target,
) (model.ReferenceChanges, WriteStep, error) {
	replacement, err := planReplacement(ctx, tx, fromKind, fromID, found, insertedAt)
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	changes, err := refs.CountedChanges(ctx, tx, slices.Concat(replacement.Changed(), moved))
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	return changes, func(b *store.WriteBatch) error {
		replacement.Queue(b)
		return nil
	}, nil
}

// planAskPartIndex plans the parts the ask's row holds at `at` - its question, its options and
// the answer it carries - read through r, the Reader of the write that holds the ask's text,
// and returns the plan, which writes nothing (refs.PlanAskParts), with the index it planned
// against. It plans against what the index holds: as the transaction's own queued writes of the
// same ask leave it, when there is one, else as read in tx; and it records what this one leaves
// for a later plan of the same ask. A version write that moves an open approval request and then
// answers it plans the one ask's parts twice, and the answer takes a revision of its own because
// it runs against the move's rows rather than the stored ones.
func planAskPartIndex(ctx context.Context, tx pgx.Tx, r *refs.Reader, ask model.Ask, at time.Time) (refs.ItemIndexing, refs.ItemIndex, error) {
	ledger := queueFor(ctx, tx)
	index, held := refs.ItemIndex{}, false
	if ledger != nil {
		index, held = ledger.askParts[ask.ID]
	}
	if !held {
		var err error
		if index, err = refs.ReadItemIndex(ctx, tx, refs.ItemAsk, ask.ID); err != nil {
			return refs.ItemIndexing{}, refs.ItemIndex{}, fmt.Errorf("index the parts of ask %s: %w", ask.ID, err)
		}
	}
	indexing, err := refs.PlanAskParts(index, r, ask, at)
	if err != nil {
		return refs.ItemIndexing{}, refs.ItemIndex{}, err
	}
	if ledger != nil {
		if ledger.askParts == nil {
			ledger.askParts = make(map[string]refs.ItemIndex)
		}
		ledger.askParts[ask.ID] = indexing.Held()
	}
	return indexing, index, nil
}

// planAskQuestionAfterParts plans the reconciliation of the ask's question's references that a
// write of its parts alone queues after them, a new edge dated at, settling the forms queue in
// the statement that settles the whole grammar's (refs.Replacement.SettlingForms): the question
// is the rest of the ask's text, so with it the write has indexed the whole of it, after every
// delete that index made. It plans against the question's edges as the transaction's own queued
// reconciliation of them leaves them, when there is one, else as the read of the ask's part index
// found them (refs.ItemIndex.HeldRefs), which costs the write no read of its own, else as read in
// tx (planReplacementOver).
func planAskQuestionAfterParts(ctx context.Context, tx pgx.Tx, r *refs.Reader, ask model.Ask, at time.Time, index refs.ItemIndex) (refs.Replacement, error) {
	held, read := index.HeldRefs()
	replacement, err := planReplacementOver(ctx, tx, "ask", ask.ID, text.Refs(r.Mentions(ask.Question)), &at, held, read)
	if err != nil {
		return refs.Replacement{}, fmt.Errorf("index ask %s: %w", ask.ID, err)
	}
	return replacement.SettlingForms(), nil
}

// planAskPartsCounted is the counted index of an ask's parts as this package makes its writes: it
// plans them (planAskPartIndex), resolves the counted targets they move and merges them into
// beside, what the same write moved elsewhere, and returns those with the step that writes the
// parts. The step is queued after the statements that leave the row as the plan reads it, since a
// part row names its ask; the plan itself runs in the read phase, where the counts the event
// carries are worked out. The parts are read through r, the Reader of the write that holds the
// ask's text, so a write that reconciles the ask's question as well passes the one reader to
// both and the database answers it once per kind.
//
// The parts are the rest of the ask's text beside its question, so the step is where the write
// settles what the forms queue holds for the ask (refs.RefsFormsOwed). questionReconciled says
// the write queued the question's own reconciliation before this step (planAskReferences,
// planEditedAskReferences), counted in beside: the step then settles that queue in the
// statement that ends the parts' index (refs.ItemIndexing.SettlingForms). A write that holds the
// parts alone - an answer, a restoration - passes false, and the step reconciles the question's
// references after the parts as well, counted with them (planAskQuestionAfterParts), which
// settles both queues after both deletes.
func planAskPartsCounted(
	ctx context.Context,
	tx pgx.Tx,
	r *refs.Reader,
	ask model.Ask,
	at time.Time,
	questionReconciled bool,
	beside model.ReferenceChanges,
) (model.ReferenceChanges, WriteStep, error) {
	indexing, index, err := planAskPartIndex(ctx, tx, r, ask, at)
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	if questionReconciled {
		indexing = indexing.SettlingForms()
		counted, err := refs.CountedChanges(ctx, tx, indexing.Moved())
		if err != nil {
			return model.ReferenceChanges{}, nil, err
		}
		return refs.MergeChanges(beside, counted), func(b *store.WriteBatch) error {
			indexing.Queue(b)
			return nil
		}, nil
	}
	question, err := planAskQuestionAfterParts(ctx, tx, r, ask, at, index)
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	counted, err := refs.CountedChanges(ctx, tx, slices.Concat(indexing.Moved(), question.Changed()))
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	return refs.MergeChanges(beside, counted), func(b *store.WriteBatch) error {
		indexing.Queue(b)
		question.Queue(b)
		return nil
	}, nil
}

// planAskReferences is planReplaceCounted for ask askID, whose references are the ones its
// question cites, read with the whole grammar through r (refs.Reader.Mentions).
func planAskReferences(ctx context.Context, tx pgx.Tx, r *refs.Reader, askID, question string) (model.ReferenceChanges, WriteStep, error) {
	return planReplaceCounted(ctx, tx, "ask", askID, text.Refs(r.Mentions(question)), nil, nil)
}

// planEditedAskReferences is planAskReferences for an edit of the ask's question from previous:
// it also counts every target the question still cites when the edit moves the head of its text,
// which each of the ask's edges shows, cut against r's deployment (refs.EditedTargets).
func planEditedAskReferences(ctx context.Context, tx pgx.Tx, r *refs.Reader, askID, previous, question string) (model.ReferenceChanges, WriteStep, error) {
	found := text.Refs(r.Mentions(question))
	return planReplaceCounted(ctx, tx, "ask", askID, found, nil, refs.EditedTargets(previous, question, r.Origins(), found))
}

// ExcerptsOwedChannel is the Postgres notification channel every artifact mention left owed an
// excerpt announces itself on at commit (refs_excerpts_owed_notify, migration 0153), and every
// document owed its excerpts whole that holds a mention (refs.OweExcerpts): the channel whose
// pglisten.Hub wake the server passes to RunReferenceExcerptReconciliation.
const ExcerptsOwedChannel = "dispatch_excerpts_owed"

// referenceExcerptBatch is how many documents one reconciliation pass reads, and
// referenceExcerptRetryCeiling the longest a document that keeps failing waits between attempts
// (refs.DeferExcerptsAt).
const (
	referenceExcerptBatch        = 20
	referenceExcerptRetryCeiling = 6 * time.Hour
)

// excerptSchedule is the reconciliation's pace. minGap is the least time from one pass's start to
// the next one's, whatever woke it (duty.WokenLoop.MinGap), and also how long a pass waits when
// another process holds the lease (duty.WokenLoop.Retry); retryBase is how long a document whose
// read or record failed waits before its first retry, doubling with each failure after
// (refs.DeferExcerptsAt), and how long a pass whose own read failed waits before the next. idle,
// nil in production, is called each time the loop is about to rest with nothing owed and nothing
// due (duty.WokenLoop.Idle), for a test that reads what the loop left only once it rests. A test
// runs the loop faster.
type excerptSchedule struct {
	minGap    time.Duration
	retryBase time.Duration
	idle      func()
}

// referenceExcerptSchedule is the server's pace: two seconds between passes, the step the timer
// this loop replaced took while a batch was full, so under load the loop runs no more often than
// that timer did; one minute before a failed document's first retry.
var referenceExcerptSchedule = excerptSchedule{minGap: 2 * time.Second, retryBase: time.Minute}

// ReferenceExcerptLease names the lease one reconciliation pass runs under. The excerpts it
// stores are the same whichever process cuts them, and a mention is owed one until some process
// does, so two processes reading the same batch of documents and writing the same rows is work
// done twice for one result - and, because each pass claims nothing, the same documents twice. It
// is exported for the two-build test of cmd/dispatch, which takes this lease itself to hold the
// reconciliation's passes while it compares the two builds' answers.
const ReferenceExcerptLease = "reference-excerpts"

// RunReferenceExcerptReconciliation stores the excerpts of every document that owes some
// (refs.DriftedExcerptsAt): every mention indexed before migration 0092, each one rebuild-refs
// inserts, and each document a version write could not cut, owed whole (refs.OweExcerpts). It is
// a woken loop (duty.RunWoken) under the reference-excerpts lease: one pass at start, then a pass
// when wake is signalled - in the server, the pglisten.Hub wake on ExcerptsOwedChannel, which
// every mention left owed announces through a trigger on refs, and every document owed whole
// through the owe's own notify, and which the hub also signals after each successful LISTEN, so
// what was written while the listener had no connection is caught up then - and when a pass asks
// for one: at once while a full batch leaves documents it can still record, and when the earliest
// document it deferred falls due (refs.NextExcerptRetry). Passes start at least two seconds apart.
// With nothing owed and nothing deferred it holds no timer and makes no statement. A nil wake
// leaves the loop with its start and its own due times.
//
// A document the pass cannot read or record is deferred, one minute after its first failure and
// doubling to six hours (refs.DeferExcerptsAt), so it neither holds the loop at two seconds nor
// fills every batch ahead of the documents that sort after it; a document holding an element
// this build does not know (ErrDocNewerContent), which a newer build wrote while two builds serve
// one database, is deferred the same way, its mentions left owed for a build that reads it. A cut
// from text other than the version the pass listed is deferred too, its mentions and freshness
// left as they were, so a later pass reads it again with no new wake. One keyed read under the
// document owner's lock compares the cut with that version's stored text (readVersionText). Only
// a document that was unreadable, or has no stored state, stands for that stored text with no
// blocks, which holds no excerpt: its mentions are stored with none, and the keyed read only
// confirms that the version stores markdown. Every other read is a cut, an empty one included
// (textWithBlocksAndState). The first pass each process runs also runs refs.MarkStaleExcerpts,
// once per process, and a marking that fails is tried again by the next pass. A mention owed an
// excerpt is answered with the document's name until this stores one.
func (s *Service) RunReferenceExcerptReconciliation(ctx context.Context, leases duty.Leases, wake <-chan struct{}) {
	s.runReferenceExcerptReconciliation(ctx, leases, wake, referenceExcerptSchedule)
}

func (s *Service) runReferenceExcerptReconciliation(ctx context.Context, leases duty.Leases, wake <-chan struct{}, schedule excerptSchedule) {
	ctx = store.WithTransactionTracking(ctx)
	// marked is whether a pass of this process has marked the stale excerpts; a marking that
	// failed is tried again by the next pass that runs.
	marked := false
	duty.RunWoken(ctx, duty.WokenLoop{
		Lease:  ReferenceExcerptLease,
		Leases: leases,
		Logger: s.logger,
		Wake:   wake,
		MinGap: schedule.minGap,
		Retry:  schedule.minGap,
		Idle:   schedule.idle,
		Pass: func(ctx context.Context) time.Time {
			if !marked {
				marked = s.markStaleExcerpts(ctx)
			}
			return s.reconcileExcerptPass(ctx, schedule)
		},
	})
}

// markStaleExcerpts marks owed the excerpts stamped below their document's latest version where
// that document's freshness (reference_excerpt_freshness) is missing or below that version too
// (refs.MarkStaleExcerpts), in batches under each batch's owner locks, logs what it marked or
// checked with the batch count and longest batch duration, and reports whether it did so without
// error.
func (s *Service) markStaleExcerpts(ctx context.Context) bool {
	var report refs.StaleExcerptsReport
	marked, err := refs.MarkStaleExcerpts(refs.WithStaleExcerptsReport(ctx, &report), s.store.Pool)
	if err != nil {
		if ctx.Err() == nil {
			s.log().Error("dispatch: mark stale reference excerpts", "error", err)
		}
		return false
	}
	switch {
	case marked > 0:
		s.log().Info("dispatch: marked stale reference excerpts owed",
			"mentions", marked, "batches", report.Batches, "longest_batch", report.LongestBatch)
	case report.Batches > 0:
		s.log().Info("dispatch: checked stale reference excerpts",
			"batches", report.Batches, "longest_batch", report.LongestBatch)
	}
	return true
}

// reconcileExcerptPass is one pass of the reconciliation's batch, and returns when the loop next
// needs to run with no wake: now while a full batch leaves documents it can still record, else the
// earliest due time of a document it deferred, else never. A pass whose own read failed asks again
// after schedule.retryBase. Where Deps.Clock is nil, as in production, the due time is the earliest
// retry's own moment, as Postgres stamped it (refs.NextExcerptRetry), as on main. Where a test set a
// clock, the retry was stamped and is judged on that clock's reading (excerptMoment), so the due
// time is the wait to it from that reading (refs.NextExcerptRetryAt), added to this process's wall
// clock, the one the loop arms its timer on: this runner leaves duty.WokenLoop.Clock unset, so
// duty.RunWoken runs its timer on the real clock whatever Deps.Clock is, and a fake however far
// from the wall clock moves the timer by no more than the wait.
func (s *Service) reconcileExcerptPass(ctx context.Context, schedule excerptSchedule) time.Time {
	documents, full, err := s.reconcileReferenceExcerpts(ctx, schedule.retryBase)
	if documents > 0 {
		s.log().Info("dispatch: reconciled reference excerpts", "documents", documents)
	}
	switch {
	case ctx.Err() != nil:
		return time.Time{}
	case err != nil:
		s.log().Error("dispatch: reconcile reference excerpts", "error", err)
		return time.Now().Add(schedule.retryBase)
	case full:
		return time.Now()
	}
	var next time.Time
	if judged := s.excerptMoment(); judged == nil {
		next, err = refs.NextExcerptRetry(ctx, s.store.Pool)
	} else {
		var wait time.Duration
		var owed bool
		if wait, owed, err = refs.NextExcerptRetryAt(ctx, s.store.Pool, judged); err == nil && owed {
			next = time.Now().Add(wait)
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return time.Time{}
		}
		s.log().Error("dispatch: reconcile reference excerpts", "error", err)
		return time.Now().Add(schedule.retryBase)
	}
	return next
}

// excerptMoment is the moment the reconciliation writes and judges a document's retry at, handed
// to the statements in place of the database's now() (refs.DeferExcerptsAt, DriftedExcerptsAt,
// NextExcerptRetryAt), read off excerptClock (store.MomentOn): nil where Deps.Clock is nil, as it
// is in production, so Postgres's clock alone stamps and judges every retry and no process's
// clock, however far it is off the database's, moves one; a test's fake's reading, to the
// microsecond the database keeps, where it runs on one.
func (s *Service) excerptMoment() *time.Time {
	return store.MomentOn(s.excerptClock)
}

// ReconcileReferenceExcerpts runs one batch of the reconciliation at the server's pace
// (reconcileReferenceExcerpts).
func (s *Service) ReconcileReferenceExcerpts(ctx context.Context) (documents int, full bool, err error) {
	return s.reconcileReferenceExcerpts(ctx, referenceExcerptSchedule.retryBase)
}

// reconcileReferenceExcerpts reads each document of one batch of drift as the caller sees it
// (textWithBlocksAndState), with no transaction or connection held, then records its mentions'
// excerpts at the version the drift named in a transaction that first takes the document owner's
// lock (lockArtifactOwner). Under that lock, a removed document or one whose latest version is now
// above the version listed (rule 1 of the record rule) is skipped without writing, and still counts
// as moved so a full batch advances. Otherwise the text the excerpts were cut from must be the
// listed version's text (holdsRendering): one read of that version through its key compares its
// stored text byte for byte, or, for another renderer version's or an unstamped version, through
// readsAs. A cut from other text, older or holding an edit no version has saved, writes nothing
// and is deferred (refs.DeferExcerptsAt), its mentions and freshness left as they were until a
// later pass reads it again. A matching read's excerpts are recorded by the record rule
// (refs.RecordExcerpts). A document whose stored history does not load or whose tree is outside the
// schema has no block to show, and neither has one with no stored state. Each such document stands
// for the listed version's stored markdown with no blocks. That text holds no excerpt, so its
// mentions are stored with none and keep the document's name until its next version; the keyed
// read only confirms that the version stores markdown (readVersionText). Every other read is a
// cut, an empty one included, held to the listed version's stored text as any cut is: an empty
// document renders no text and no blocks, so an older read of an empty version, taken for the
// listed version's stored markdown, would store that version's mentions with no excerpt, stamped
// at it, and they would answer the document's name until its next version, since a row stamped at
// a version keeps what it holds (rule 4 of the record rule). Only the read tells the two apart
// (textWithBlocksAndState), since TextWithBlocks answers both as "" with no blocks; the block index
// (indexOwedDocument, windowDocument) tells them apart through the same read and holds an empty
// read to the version's text as any other. A document holding an element this build does not
// know (ErrDocNewerContent) is one a newer build wrote while two builds serve one database: its
// mentions stay owed, for a build that reads it, and it is deferred so the batches after it are
// read. A document it cannot read or record for any other reason is logged and deferred too
// (retryBase after its first failure), its mentions left owed, so one document never holds back
// the rest of its batch nor the batches after it; a recorded document's backoff row is deleted.
// documents counts the ones recorded, and full reports a full batch at least one of whose
// documents it recorded, skipped or deferred, so the next batch reads documents this one did not,
// or a version this one did not read. A recorded or a removed document leaves the drift a batch
// reads, and a deferred one is left out of it until its retry falls due, unless a newer version
// has replaced the one it was deferred at. A document skipped for a newer version leaves it where
// that version recorded its rows; where that version was too large to cut, or unrendered, the
// document stays owed whole at that version (refs.OweExcerpts), and the next batch lists it again
// at that version. A document retired after the drift listed it is skipped as a removed one is,
// under the owner's lock (recordReconciledExcerpts), and leaves the drift with nothing written.
//
// What this pass leaves out as not yet due (refs.DriftedExcerptsAt) is judged at the pass's start,
// and each deferral (refs.DeferExcerptsAt) counts its wait from the moment it is made, both on the
// database's clock, or on a test's fake (excerptMoment): a document deferred after a pass that ran
// longer than its backoff still waits the whole of it, rather than falling due at once.
func (s *Service) reconcileReferenceExcerpts(ctx context.Context, retryBase time.Duration) (documents int, full bool, err error) {
	drifted, err := refs.DriftedExcerptsAt(ctx, s.store.Pool, referenceExcerptBatch, s.excerptMoment())
	if err != nil {
		return 0, false, err
	}
	moved := 0
	deferDocument := func(document refs.ExcerptDrift) {
		if err := refs.DeferExcerptsAt(ctx, s.store.Pool, document.FromID, document.Version, retryBase, referenceExcerptRetryCeiling, s.excerptMoment()); err != nil {
			if ctx.Err() == nil {
				s.log().Error("dispatch: reference excerpt reconciliation could not defer a document; the next batch reads it again",
					"artifact", document.FromID, "error", err)
			}
			return
		}
		moved++
	}
	for _, document := range drifted {
		var excerpts map[refs.Target]model.GraphExcerpt
		var cut *string
		markdown, blocks, hasState, err := s.textWithBlocksAndState(ctx, document.FromID)
		switch {
		case ctx.Err() != nil:
			return documents, false, ctx.Err()
		case errors.Is(err, ErrDocNewerContent):
			s.log().Warn("dispatch: reference excerpt reconciliation deferred a document holding an element this build cannot read; its mentions stay owed for a build that reads it",
				"artifact", document.FromID, "version", document.Version, "error", LoggedError(err))
			deferDocument(document)
			continue
		case errors.Is(err, ErrDocumentUnloadable), errors.Is(err, ErrDocOutsideSchema):
			s.log().Warn("dispatch: reference excerpt reconciliation cannot read the document; its mentions keep the document's name",
				"artifact", document.FromID, "error", LoggedError(err))
		case err != nil:
			s.log().Error("dispatch: reference excerpt reconciliation deferred a document it could not read",
				"artifact", document.FromID, "error", LoggedError(err))
			deferDocument(document)
			continue
		default:
			// The mentions are read as the version's own write read them, their short ids resolved
			// for its writer (refs.NewReader), so each excerpt is the one of the edge that write
			// stored.
			record, err := refs.ReadIndexedVersion(ctx, s.store.Pool, document.FromID, document.Version)
			if err != nil {
				if ctx.Err() != nil {
					return documents, false, ctx.Err()
				}
				s.log().Error("dispatch: reference excerpt reconciliation deferred a document whose version's writer it could not read",
					"artifact", document.FromID, "version", document.Version, "error", err)
				deferDocument(document)
				continue
			}
			reader := refs.NewReader(ctx, s.store.Pool, record.Writer, "artifact", document.FromID, s.origins)
			excerpts = refs.MentionExcerpts(markdown, blocks, reader.Mentions(markdown), s.origins)
			// With no stored state there is no cut; an empty read is one (textWithBlocksAndState).
			if hasState {
				cut = &markdown
			}
		}
		if s.afterExcerptRead != nil {
			s.afterExcerptRead(document.FromID)
		}
		// The reconciliation appends no event, so what it moved is named nowhere: until it stores
		// an excerpt, the route answers a mention owed one with the document's name.
		outcome, err := s.recordReconciledExcerpts(ctx, document, excerpts, cut)
		if err != nil {
			if ctx.Err() != nil {
				return documents, false, ctx.Err()
			}
			s.log().Error("dispatch: reference excerpt reconciliation deferred a document it could not record",
				"artifact", document.FromID, "error", err)
			deferDocument(document)
			continue
		}
		switch outcome {
		case excerptSkipped:
			moved++
			continue
		case excerptReadMismatch:
			s.log().Warn("dispatch: reference excerpt reconciliation deferred a document whose read was not the text of the version it listed; its mentions stay as they were",
				"artifact", document.FromID, "version", document.Version)
			deferDocument(document)
			continue
		}
		documents++
		moved++
		if document.BackedOff {
			// A row left behind only costs the next batch its exclusion check: the version
			// recorded here owes nothing, and NextExcerptRetry drops rows of documents that owe
			// nothing.
			if err := refs.ClearExcerptBackoff(ctx, s.store.Pool, document.FromID); err != nil && ctx.Err() == nil {
				s.log().Error("dispatch: reference excerpt reconciliation could not clear a document's backoff",
					"artifact", document.FromID, "error", err)
			}
		}
	}
	return documents, len(drifted) == referenceExcerptBatch && moved > 0, nil
}

// excerptRecordOutcome is how recordReconciledExcerpts ended, for the pass that counts recorded
// documents and decides which ones to defer.
type excerptRecordOutcome int

const (
	// excerptRecorded: the record rule committed the document's excerpts and freshness.
	excerptRecorded excerptRecordOutcome = iota
	// excerptSkipped: the document was removed or retired, or a newer version passed the listed
	// one; nothing was written.
	excerptSkipped
	// excerptReadMismatch: the listed version has no text or does not hold the cut; nothing was written.
	excerptReadMismatch
)

// recordReconciledExcerpts records a document's reconciled excerpts under its owner's lock
// (lockArtifactOwner). A removed document, a retired one (artifactOwner.Retired, read under that
// lock, which RetireDocument takes too, so a retirement that committed after the drift listed the
// document or after its read is seen) or one whose latest version passed document.Version rolls
// back with nothing written and reports excerptSkipped.
//
// Otherwise one keyed read checks the listed version (readVersionText). With a non-nil cut, it
// reads that version's text and renderer stamp. The stored text must hold the cut's rendering
// (holdsRendering). Byte matches are accepted. For another renderer stamp or no stamp, readsAs can
// also accept the text. A mismatch rolls back with no mention or freshness written and reports
// excerptReadMismatch. An empty read is a non-nil cut, "", held to the stored text as any other
// (textWithBlocksAndState).
//
// A nil cut, the read of a document that was unreadable or has no stored state
// (reconcileReferenceExcerpts), represents the version's stored markdown with no blocks. No block
// holds a mention, so excerpts is empty. The keyed read fetches no text and only confirms that the
// version stores markdown. A missing version or null markdown reports excerptReadMismatch.
// Otherwise it commits refs.RecordExcerpts and reports excerptRecorded.
func (s *Service) recordReconciledExcerpts(ctx context.Context, document refs.ExcerptDrift, excerpts map[refs.Target]model.GraphExcerpt, cut *string) (excerptRecordOutcome, error) {
	tx, err := s.store.Pool.Begin(ctx)
	if err != nil {
		return excerptRecorded, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	owner, _, err := lockArtifactOwner(ctx, tx, document.FromID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return excerptSkipped, nil
		}
		return excerptRecorded, err
	}
	if s.afterExcerptLock != nil {
		s.afterExcerptLock(document.FromID)
	}
	if owner.Retired {
		return excerptSkipped, nil
	}
	latest, err := savedVersionNumber(ctx, tx, document.FromID)
	if err != nil {
		return excerptRecorded, err
	}
	if latest > document.Version {
		return excerptSkipped, nil
	}
	stored, stamp, err := readVersionText(ctx, tx, document.FromID, document.Version, cut)
	if err != nil {
		return excerptRecorded, err
	}
	if stored == nil || cut != nil && !holdsRendering(*stored, stamp, *cut) {
		return excerptReadMismatch, nil
	}
	if _, err := refs.RecordExcerpts(ctx, tx, document.FromID, document.Version, excerpts); err != nil {
		return excerptRecorded, err
	}
	if err := tx.Commit(ctx); err != nil {
		return excerptRecorded, err
	}
	return excerptRecorded, nil
}
