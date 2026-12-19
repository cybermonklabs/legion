// Package docs defines Dispatch's live document service. A room has the
// authoritative ProseMirror Y.XmlFragment and a server-owned marks Y.Map
// projecting Postgres rows. Browsers edit the tree and originate browser marks;
// API calls write rows and the marks projection, while agent quote anchors are
// marked by Go. Markdown is canonically rendered from the tree for reads and
// versions.
//
// # The room head contract
//
// Where a document's stored history stands is a pair: the history generation and the head. A
// transaction that moves the head or replaces the history writes both to the document's room state
// row (doc_room_state) and announces the pair it leaves on dispatch_doc_head, in that same
// transaction: an append moves the head and keeps the generation (a transaction a caller joined
// writes and announces once per document, at its commit), and a prune's first transaction, a
// rebuild and a history delete raise the generation and set the head each leaves. Every other
// writer of the stored history leaves the pair where it stood and writes none of it: a prune's
// second transaction, which deletes the rows past the head its first one set and announces the
// row as it stands; and a compaction, a snapshot and the recovery of an interrupted prune, which
// announce nothing of their own. A removal keeps the pair, marks the row removed and announces on
// dispatch_doc_removed instead. A reader outside this package reads the pair two ways, and nothing
// else of the row is any reader's: both answer a RoomHead.
//
// ReadRoomHead(ctx, q, artifactID) is the read through the database: one statement through the
// caller's transaction, where it sees that transaction's own writes, or through a pool, where it
// sees what is committed. It takes no lock, loads no room and answers four states:
//
//   - a row that records the history, with the artifact present: the row's generation and head,
//     Recorded true;
//   - a row whose head is not the head the stored history stands at: the row's generation and the
//     head the stored history stands at, Recorded false;
//   - no row at all, with the artifact present: generation 0 and the head the stored history
//     stands at, Recorded false;
//   - a row that records a removal, or no artifact row, with or without a room state row:
//     Removed true, every other field zero.
//
// Service.ResidentRoomHead(artifactID) is the kept value: the pair the room resident for that
// document keeps, answered with no statement, and false for a document this process holds no room
// of, which it does not load. The room records the pair its load read and raises it from every
// head notification carrying a generation - this process's own included - and from every catch-up
// read, each only where the pair is greater, the generation first and then the head. Nothing
// raises it before a commit, since a notification is sent inside the transaction that writes the
// row and delivered only once that transaction has committed. So in one build of this program the
// kept value is never ahead of the stored row: it is that row, or a pair the row held before now,
// and a reader that needs the row itself reads ReadRoomHead. Nor is it where the room stands: a
// notification or a catch-up's read raises it before the room applies anything, a catch-up's even
// where it finds the history replaced and the room is to be closed, so the kept value can stand
// ahead of what the room has applied, and a kept value equal to what ReadRoomHead answers does not
// mean the room holds that head. Recorded and Removed are false in a kept value: whether the row
// still records the history, and whether the document was removed, are what the statement answers
// and a resident room cannot.
//
// Two builds serve one database during a roll, and the build before this one neither writes the
// row nor announces a generation. What it leaves is the two Recorded-false states above, its
// generation unraised: its appends, and its rebuilds, which seed one version past the head, leave
// a row that recorded the history behind it, and its prunes and history deletes leave such a row
// above it. A reader that finds Recorded false reads the stored history. One case it cannot be
// told by: a build before this one that pruned and appended back to exactly the head the row holds
// leaves a row that reads as recording the history, at a generation that is no longer the
// history's. The bounds rule cannot tell it either - the lowest stored version and the head against
// where a room stands, which every decision taken under the document's lock applies beside the
// generation (historyReplaced): for a room at that head or behind it, the head is not below the
// room's and the rows at and below the prune's target are still stored, the case no bound can
// tell. An append of this build keeps the generation, so it does not end the case; a prune, a
// rebuild or a history delete of this build raises the generation and does.
package docs

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// API is the live document operation surface used by Dispatch's HTTP handlers.
type API interface {
	SeedText(ctx context.Context, artifactID, markdown string, actor model.Actor) (string, error)
	ReplaceText(ctx context.Context, artifactID, markdown string, actor model.Actor, precondition *model.EditPrecondition) (string, error)
	IndexDocumentReferences(ctx context.Context, artifactID string, version int, markdown string) (model.ReferenceChanges, graphstore.Uncaused, error)
	RebuildDocument(ctx context.Context, artifactID string, markdown *string, actor model.Actor) (RebuildReport, VersionResult, error)
	InjectSchemaInvalidForTest(ctx context.Context, artifactID string) error
	InjectUnknownElementForTest(ctx context.Context, artifactID string) error
	InjectEmptiedTaskForTest(ctx context.Context, artifactID string) error
	SeedStoredVersionForTest(ctx context.Context, artifactID, markdown string, tree []byte, progress SeedTaskProgress) (model.Version, error)
	Text(ctx context.Context, artifactID string) (string, error)
	TextWithToken(ctx context.Context, artifactID string) (string, string, error)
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
	VersionAskedText(ctx context.Context, artifactID, markdown string, withBlocks, kept bool) (AskedText, error)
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
