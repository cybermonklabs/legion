// Package docs defines Dispatch's live document service. A room has the
// authoritative ProseMirror Y.XmlFragment and a server-owned marks Y.Map
// projecting Postgres rows. Browsers edit the tree and originate browser marks;
// API calls write rows and the marks projection, while agent quote anchors are
// marked by Go. Markdown is canonically rendered from the tree for reads and
// versions.
//
// # Live writes
//
// A live mutation and an edit batch run their callbacks inside
// crdt.Doc.Speculate, which already holds the document's write lock. A
// callback takes the speculation's *crdt.Transaction, never the document
// handle or a transaction of its own, and reads and changes the tree through
// txn.GetXmlFragment and rewriteInTransaction. rewriteLive opens a transaction
// of its own, so only callers outside a speculation use it: a settlement's
// reconciliation and the block-id backfill.
//
// An operation's whole read inside its speculation (treeInTransaction) uses
// pmdoc.ReadUnshared, the document reader, which is lock-free under the
// transaction's lock: it treats text embeds and refuses content by the rules
// a read outside a transaction keeps. rewriteInTransaction and rewriteLive
// read with pmdoc.ReadInTransaction, the updater's stricter text-delta walk.
//
// # Agent edits
//
// An agent edit's batch reads the document as a sparse document
// (sparseBatch): a stand-in for each top-level block, filled where an
// operation needs the block. An operation that names a block id, an `into`
// target included, fills that block while it resolves (batchTree.needBlock),
// so the batch compares the blocks an operation inserted with the input as
// those fills left it, never with the ids the input held before resolution.
// A fragment an operation parses takes the staged elements of untouched
// blocks from the rendering's layout (pmdoc.Layout.ParseSparseFragment) and
// those of changed blocks from the current tree, so deleting the last block
// holding a staged element also removes the permission to write it.
//
// Database-backed table-anchor checks run before the Yjs transaction
// (prevalidateLiveOperations), and the transaction re-derives the table-mark
// snapshots they keep before it writes. A failed batch that returned no tree,
// where the write holds no rendering, reads the restored input in a second
// speculation and classifies its schema error against that input, as an
// operation on the whole tree does. Once the batch has made every comparison
// against its input, the tree it keeps is rebased
// (pmdoc.RebaseSparseDocument), so its stand-ins name their positions in the
// document the write left and the version's later block reads address that
// state.
//
// The incremental updater (pmdoc.UpdateDocumentBlocks) writes only the blocks
// the batch touched, and the record of what the write inserted
// (recordInsertedText), which the lost-edit check reads, covers those blocks.
// A kept block keeps its Yjs items when an operation inserts or deletes a
// block before it, so a concurrent deletion lands beside the batch without
// removing text the batch wrote. A layout holding a block the transaction
// reader refuses sends the write to the whole updater (pmdoc.UpdateDocument),
// and the record then covers every text that updater inserts, including text
// it rewrites in a block no operation named.
//
// The room records with each top-level block the transaction reader's refusal
// of it, taken where the block is read or classified at load or commit
// (transactionRefused), and the record follows the block through splices
// (roomRendering.touch). A conditional id repair refuses with the first
// recorded refusal in document order (pmdoc.Layout.TransactionReaderError)
// and reads no block again to classify it.
//
// # Versions
//
// A version comparison reads a stored version's markdown only where its byte
// length can match the rendering or its renderer stamp is another build's
// (readVersionText); a caller that passes no rendering reads no text, only
// whether the version stores markdown.
//
// A room keeps a re-read cache (rereadCache) of its latest version's and its
// approved version's rendering. When a newer version commits, the room
// releases the latest slot's older rendering, whether or not a comparison of
// the new version needs a re-read (rereadCache.advanceLatest). The approved
// slot is independent, since an approval may still name that older version.
//
// The rendering a write read (Ledger.ReadRendering, the room's own string)
// also stands in for the stored version before the one the write makes: the
// version's row is asked whether its markdown is that text by its byte length
// and its SHA-256, which Postgres computes where the text is, so the API's
// named-version diff and a spliced version insert read no text the
// transaction already holds. Such an insert sends only the changed byte run
// (spliceOfStoredVersion). Postgres applies overlay to
// convert_to(markdown, 'UTF8'), not to the text, because Go's splice
// positions count bytes and a text overlay's positions count characters; the
// run starts and ends on UTF-8 boundaries (spliceRun). Every other insert
// sends the whole markdown as its last parameter, so encoding a later
// parameter cannot grow a buffer that holds the document (versionInsert).
//
// A version's ask strip over a whole tree places each ask block by its
// top-level holder in that tree (askBlockNodes): rendered block offsets omit
// empty paragraphs, so they cannot number those holders.
//
// # Reads and display trees
//
// A text-only read of a current resident room borrows the room's markdown and
// builds none of the block paths and tokens a blocks read needs (Text). A
// layout holding a block the transaction reader refuses takes the ordinary
// resident read instead, which keeps that reader's refusal (heldDocument).
//
// A document version's write stores its markdown, its authors, the document
// update it stands at and its render stamp, and no display tree. The API's
// display reader builds a document's display tree from the markdown it
// answers, in the mode the request reads, and stores it on a read miss.
package docs

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// API is the live document operation surface used by Dispatch's HTTP handlers.
type API interface {
	SeedText(ctx context.Context, artifactID, markdown string, actor model.Actor) (Stored, error)
	ReplaceText(ctx context.Context, artifactID, markdown string, actor model.Actor, precondition *model.EditPrecondition) (Stored, error)
	IndexDocumentReferences(ctx context.Context, artifactID string, version int, markdown string) (model.ReferenceChanges, graphstore.Uncaused, error)
	RebuildDocument(ctx context.Context, artifactID string, markdown *string, actor model.Actor) (RebuildReport, VersionResult, error)
	InjectSchemaInvalidForTest(ctx context.Context, artifactID string) error
	InjectUnknownElementForTest(ctx context.Context, artifactID string) error
	InjectEmptiedTaskForTest(ctx context.Context, artifactID string) error
	SeedStoredVersionForTest(ctx context.Context, artifactID, markdown string, tree []byte, progress SeedTaskProgress) (model.Version, error)
	Text(ctx context.Context, artifactID string) (string, error)
	TextWithToken(ctx context.Context, artifactID string) (string, string, error)
	TextWithSchemaVersion(ctx context.Context, artifactID string) (versions.Stored, error)
	Blocks(ctx context.Context, artifactID string) ([]model.ArtifactBlock, error)
	TextWithBlocks(ctx context.Context, artifactID string) (string, []model.ArtifactBlock, error)
	TextWithTokenAndBlocks(ctx context.Context, artifactID string) (string, string, []model.ArtifactBlock, error)
	BlockPath(ctx context.Context, artifactID, blockID string) (model.BlockPath, error)
	SnapshotVersion(ctx context.Context, artifactID string, actor model.Actor) (VersionResult, error)
	SettleVersion(ctx context.Context, artifactID string, actor model.Actor) (VersionResult, error)
	// SetFormGate is the form gate of The Spec that each carry of an approval asks first.
	SetFormGate(gate FormGate)
	SettleIssueDocuments(ctx context.Context, issueKey string) error
	WriteIssueAskStates(ctx context.Context, issueKey string, asks []model.Ask, actor model.Actor, markUnindexed bool) ([]BlockRef, error)
	MarkReopenOwedAskDocuments(ctx context.Context, issueKey string) error
	ClosedIssueVersions(ctx context.Context, issueKey string) ([]ClosedIssueVersion, error)
	FollowClosedIssueVersions(ctx context.Context, issueKey string, versions []ClosedIssueVersion) error
	AcquireConditionalEdit(ctx context.Context, artifactID string) (func(), error)
	ApplyOps(ctx context.Context, artifactID string, ops []model.EditOp, actor model.Actor, precondition *model.EditPrecondition) (EditOutcome, error)
	// kept for one release: roll-window-attributes
	// kept for one release: stored-ask-state
	KeepAskBlockInStep(ctx context.Context, ask model.Ask, actor model.Actor) error
	SetAskBlockText(ctx context.Context, artifactID, blockID string, edit AskBlockEdit, actor model.Actor) (AskBlockText, error)
	TextWithAsks(ctx context.Context, artifactID string, withBlocks bool) (AskedText, error)
	TextsWithAsks(ctx context.Context, artifactIDs []string, withBlocks bool) ([]AskedText, error)
	// kept for one release: heading-keep
	DecisionHeading(ctx context.Context, q store.Queryer, artifactID, blockID string) (HeadingDecision, bool, error)
	// kept for one release: stored-ask-state
	KeptText(ctx context.Context, artifactID string, withBlocks bool) (AskedText, error)
	// kept for one release: stored-ask-state
	KeptTexts(ctx context.Context, artifactIDs []string, withBlocks bool) ([]AskedText, error)
	VersionAskedText(ctx context.Context, artifactID string, stored versions.Stored, withBlocks, kept bool) (AskedText, error)
	ScheduleSettlement(artifactID string)
	SettleCopiesOf(ctx context.Context, ask model.Ask) error
	MarkQuote(ctx context.Context, artifactID string, mark MarkSpec, quote string, occurrence *int) (Anchored, error)
	VerifyMark(ctx context.Context, artifactID string, kind MarkKind, id string) (Anchored, error)
	BlockForQuote(ctx context.Context, artifactID, quote string) (string, error)
	SuggestionKind(ctx context.Context, artifactID, id string) (string, error)
	AcceptSuggestion(ctx context.Context, artifactID, id, replaceWith string, actor model.Actor) error
	RejectSuggestion(ctx context.Context, artifactID, id string, actor model.Actor) error
	RejectDeletedCommentSuggestion(ctx context.Context, artifactID, id string, actor model.Actor) (string, error)
	ProjectMark(ctx context.Context, artifactID, markID string, record MarkRecord, actor model.Actor) error
	Join(ctx context.Context, tx pgx.Tx) (context.Context, *Ledger)
	JoinWrite(ctx context.Context, artifactID string) error
	NamedVersion(ctx context.Context, artifactID, summary string, actor model.Actor) (VersionResult, error)
	Evict(ctx context.Context, artifactID string) error
	CloseDeletedRoom(ctx context.Context, artifactID string) error
	Quiesce(ctx context.Context) error
}

// Stored is what a write of a document's whole text stored (SeedText, ReplaceText): Markdown, the
// markdown the write stored as the document's text, and Tree, the tree it rendered that markdown
// from. Tree is never nil when the call succeeded.
//
// The stage that records the version counts the document's task items off Tree rather than
// reading Markdown again (WriteDocumentText, RecordTaskProgress). The ledger's read-back of the
// write (Ledger.ReadBackOf) does not stand for Tree: a write that takes an anchor mark or a
// server-owned attribute off what its caller wrote stores markdown that the read-back's own
// markdown does not match, and the ledger answers nil for it.
type Stored struct {
	Markdown string
	Tree     *pmdoc.Node
}

// VersionResult is a written document version together with what its markdown moved in the
// reference graph. Every caller that appends an `artifact.*` event for the version passes
// Changes to the payload builder, so no producer can emit one that stays silent about the
// batched backlink counts it changed. Wrote is false when the operation recorded nothing:
// SnapshotVersion found the live document already matched the newest version, or RebuildDocument
// restored the latest version or was given its markdown.
//
// Blocks is what the version's block index stated in the node and tuple store. The index runs
// before the event that records the version exists, and no tuple may be updated afterwards, so
// the facts travel here and the caller appends them under that event, in the same transaction
// (graphstore.Caused).
//
// held is, where SnapshotVersion or SettleVersion wrote no version because the latest version
// holds the live document (snapshotVersion), the rendering of the live document it compared, and
// the zero value otherwise: the decisions step's restore indexes the latest version from it
// (issueRestore.indexHeldVersion).
type VersionResult struct {
	Version model.Version
	Wrote   bool
	Changes model.ReferenceChanges
	Blocks  graphstore.Uncaused
	held    renderedTree // kept for one release: decisions-step
}

// EditOutcome is what one batch of document edit operations did. Changed compares the document's
// semantic identity — the nodeToken over the whole tree, inline marks included, which is what a
// precondition compares — before and after the whole batch, not against the newest version, whose
// markdown differs while unsettled browser text is pending. A batch that leaves the document as
// it was mints no version, named or not. Unchanged indexes, in order, each operation that left
// the tree exactly as it found it. Token is that same whole-document identity after the batch,
// taken from the tree this edit's own transaction wrote while it still held the room's writer
// slot — never re-read after the commit, where a concurrent writer's change would fold into it —
// so a caller passes it straight back as the next edit's document precondition. AddedAskBlocks
// names each readable ask block the batch left in the document that it did not hold before, in
// document order (addedAskBlocks). Settlement opens an ask for each, except a block written back
// under the id of an ask the document already holds and settlement leaves closed: answered, or
// resolved by a person. Written is what the batch wrote, read back off the tree it wrote
// (editBatch.readBack), so a caller sees the markdown it left rather than only how many
// operations landed. UnguardedBlocks is, for an edit under a block guard, each typed block a
// replace's with of blocks rewrote in place under its own id that the guard did not name, with
// the token it carried before the edit rewrote it (requirePreconditionCoverage), for the caller
// to compare with the token its own read listed: the guard did not name them, and a named block
// that holds one may still cover it; naming them in it refuses the edit when one of them
// changed. A block the batch removed that the guard did not cover refuses the edit instead
// (ErrPreconditionFailed.Unguarded), naming it at the token it carries now.
type EditOutcome struct {
	Applied         int
	Changed         bool
	Unchanged       []int
	Token           string
	AddedAskBlocks  []AddedAskBlock
	Written         string
	UnguardedBlocks []model.EditBlockPrecondition
}

// AddedAskBlock is one ask block an edit added: its block id and its question as settlement reads
// it. No ask row exists for it yet; settlement opens one after the edit commits.
type AddedAskBlock struct {
	ID       string
	Question string
}
