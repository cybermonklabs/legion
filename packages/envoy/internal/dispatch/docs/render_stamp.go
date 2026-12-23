package docs

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// RenderStamp is the half of a version row's render stamp its writer holds in Go: the document
// token of the tree the version's markdown was rendered from, which a read answers beside that
// markdown, and the renderer version of the build that rendered it (pmdoc.RendererVersion), which
// a later build compares with its own before it serves the markdown. The other half - the head
// the tree stood at and the transaction that wrote the update row standing there - is read in the
// insert itself (RenderStampHead, RenderStampValues), so it is the head that insert's own appends
// left.
//
// Both are nil together: for a write holding no tree of the markdown it stores - an upload whose
// replacement changed nothing writes no tree - and for a tree holding a value no token encodes.
// The row then carries no token and no renderer version, and every read of it renders the
// document, as a read of a version written before the stamp existed does.
type RenderStamp struct {
	Token    *string
	Renderer *int
}

// RenderStampHead is the `with` clause a version write opens its insert with: the head of the
// room $1 names, read once as every reader of the document reads it (headVersion), for the two
// values RenderStampValues takes from it.
const RenderStampHead = `with head as (select ` + headVersion + ` as version)`

// RenderStampColumns are the four columns of a version row's render stamp, in the order a write
// supplies their values: the two RenderStampValues answers, then the token and the renderer
// version of the write's RenderStamp.
const RenderStampColumns = `head_version, doc_update_row, document_token, renderer_version`

// RenderStampValues are the first two values of RenderStampColumns, read from the head
// RenderStampHead names and the room $1 names: the head itself, and the transaction that wrote
// the doc_updates row standing at it, Postgres's xmin, which is the writing transaction's own for
// a row it appended in this transaction and null where no row stands there. Both read head as a
// subquery, so a statement selecting them is free of it in its own `from` - a version write
// aggregating over artifact_versions has no group the head belongs to - and the two reads
// evaluate it once, since Postgres materialises a `with` query two references read.
const RenderStampValues = `(select version from head),
		(select u.xmin::text from doc_updates u
			where u.artifact_id = $1 and u.version = (select version from head))`

// renderStampOf is the stamp a version write of tree stores: the tree's document token and this
// build's renderer version. token is that token where the write encoded it already
// (renderedTree.token) - an agent edit's batch takes its own verdict from that very encoding
// (editBatch.outcome), so the stamp encodes no tree a third time - and "" where this must
// encode it. A nil tree, or one holding a value no token encodes (nodeToken), is the empty
// stamp, which stores neither and reads as an unstamped version does; the warning of such a
// tree goes to logger, the writing service's (logTo).
func renderStampOf(logger *slog.Logger, artifactID string, tree *pmdoc.Node, token string) RenderStamp {
	if tree == nil {
		return RenderStamp{}
	}
	if token == "" {
		encoded, err := nodeToken(tree)
		if err != nil {
			logTo(logger).Warn("dispatch: a document version stored no render stamp: its tree has no document token",
				"artifact", artifactID, "error", err)
			return RenderStamp{}
		}
		token = encoded
	}
	renderer := pmdoc.RendererVersion
	return RenderStamp{Token: &token, Renderer: &renderer}
}

// RenderStampOf is the render stamp of a version row storing markdown, for a version a caller
// queues itself rather than through writeVersionTx (QueueVersion, which stamps its row with it):
// a document's text written whole (WriteDocumentText, which an upload and CreateDocument call)
// and an issue's first spec (api/issue_create.go). It stamps the tree this transaction's write of
// artifactID left, and only where that tree is what markdown was rendered from, as
// IndexDocumentReferences shares the write's rendering only where it is the version's markdown.
// Any other markdown takes the empty stamp.
func (l *Ledger) RenderStampOf(artifactID, markdown string) RenderStamp {
	rendered := l.writtenRendering(artifactID)
	if rendered.tree == nil || rendered.markdown != markdown {
		return RenderStamp{}
	}
	return renderStampOf(l.logger(), artifactID, rendered.tree, rendered.token)
}

// storedVersionSQL reads, for the room $1 names, everything a stored text read weighs, in one
// statement so the version row and the document's stamp are of one snapshot: the latest version's
// text (versions.TextOf, null for a version that stores a file), its document token, its render
// stamp and the schema version it declares (versions.SchemaVersionOf, 0 for none), beside the
// document's DocumentStamp now (documentStampSQL). Every value is null for a document with no
// version, as the text and the stamp are for a version written before the stamp existed or by a
// write holding no tree.
var storedVersionSQL = `
		select v.text, v.document_token, v.head_version, v.doc_update_row, v.renderer_version,
			coalesce(v.declared, 0), s.version, s.row_xmin
		from (` + documentStampSQL + `
		) s
		left join lateral (
			select ` + versions.TextOf("latest") + ` as text, latest.document_token, latest.head_version,
				latest.doc_update_row, latest.renderer_version, ` + versions.SchemaVersionOf("latest") + ` as declared
			from artifact_versions latest where latest.artifact_id = $1 order by latest.number desc limit 1
		) v on true`

// storedText is the document's latest version as the store holds it (versions.Stored: its markdown,
// its render stamp's renderer version and the schema version it declares, 0 for none, which a
// caller that parses the markdown admits it by first) and the document token it stored, served as
// the document's own text without reading or rendering its tree, and whether they were served. A
// read not served here reads the document as it always has (readDocument).
//
// They are the document's text only while the document still stands where that version was
// written from, which is all of this:
//
//   - No transaction of this process holds a fork of the document. A read joined to a
//     transaction reads as it always has: the fork is the document for that transaction, and a
//     joined read holding no fork still takes the document's owner lock and waits for an open
//     writer (joinRead), neither of which this read does.
//   - The document's stamp now is the head and the row the version was written at
//     (DocumentStamp): every writer of doc_updates either moves the head or rewrites the row
//     standing at it, a compaction's fold included, so one stamp names one state.
//   - A room of this process holds the document, standing at that head through its cursor
//     (roomBehindHead's comparison), and holds no update it has not stored: an update a browser's
//     keystroke left it is counted from the moment a drain of the room's update log delivers it
//     to the room's classifier (classifyDrained, queueUpdateClass) until the room's persistence
//     has appended it (hasPendingUpdates, hasDurableAppend), and until then the room's tree is
//     ahead of everything durable. The tree is ahead before the count rises, too, from the
//     commit itself: the room's commit note gives the commit its class under the document's
//     write lock and ygo logs it there, so every read of the room answers the edit from then on
//     (readLive), but ygo runs the room's update observer only once that lock is released, and
//     the observer's drain takes the commit out of the log before it hands it to the classifier
//     (drain, takeEntries). So the room's rendering state is weighed too: every commit it has
//     taken must be classified (roomRendering.allClassified). A document no room holds is read
//     as it always has been, which is the read that folds its stored history: that fold is
//     where a history that cannot load is found, and a server that served such a document from
//     its version would never answer DOCUMENT_UNLOADABLE for it until a write failed (api's
//     TestAHistoryThatCannotLoadReadsAsDocumentUnloadable,
//     TestArtifactListsGiveANearCapDocumentsStoredSizeWithoutRenderingIt). Such a read costs the
//     fold once a stamp all the same: the renderings it makes are cached by that stamp
//     (documentReads), and every later read of it is already answered without rendering.
//   - The version was written by a build whose renderer is this one (pmdoc.RendererVersion): a
//     rendering an older renderer made is not what this build would answer.
//
// What the room holds is weighed after the version is read, the narrower order: an update a room
// took between the two either reached the store, which moved the stamp this read already holds,
// or is still owed here. The rendering state is weighed before the counts: a drain that delivers
// a commit meanwhile raises them before it lets go of deliver, where counts read first could be
// read before the drain raised them and the log after it let go, the commit in neither. That the
// room is there at all is read first, so a document no room holds costs this read nothing before
// it goes the way it always went.
func (s *Service) storedText(ctx context.Context, artifactID string) (versions.Stored, string, bool, error) {
	if _, joined := txFromContext(ctx); joined {
		return versions.Stored{}, "", false, nil
	}
	// A failed room's recovery is waited out first, as every read of the document waits for it
	// (heldTree), so a read of a room this process is rebuilding is refused rather than served
	// from a version written before the failure.
	if err := s.awaitRoomRecovery(ctx, artifactID); err != nil {
		return versions.Stored{}, "", false, err
	}
	live, err := s.residentRoom(ctx, artifactID)
	if err != nil {
		return versions.Stored{}, "", false, err
	}
	if live == nil {
		return versions.Stored{}, "", false, nil
	}
	var markdown, token, row *string
	var head *int64
	var renderer *int
	var declared int
	var stamp DocumentStamp
	if err := s.store.Pool.QueryRow(ctx, storedVersionSQL, artifactID).Scan(
		&markdown, &token, &head, &row, &renderer, &declared, &stamp.Version, &stamp.Row,
	); err != nil {
		return versions.Stored{}, "", false, fmt.Errorf("read the document's stored version: %w", err)
	}
	if markdown == nil || token == nil || head == nil || row == nil || renderer == nil {
		return versions.Stored{}, "", false, nil
	}
	if *renderer != pmdoc.RendererVersion || *head != stamp.Version || *row != stamp.Row {
		return versions.Stored{}, "", false, nil
	}
	// A commit no drain has classified is in the room's log, or in the hands of the drain that
	// holds the room's deliver until it has counted it (takeEntries). deliver is only tried: this
	// read waits for no drain.
	if rendering := s.renderingOf(live); rendering == nil || !rendering.allClassified() {
		return versions.Stored{}, "", false, nil
	}
	if hook := s.commitHooks.beforeStoredTextCounts.Load(); hook != nil {
		(*hook)(artifactID)
	}
	// The counts are the room's state's, which outlives the room itself (roomState), so an
	// update a room that has since been evicted or failed still owes keeps its document off this
	// path.
	if s.hasPendingUpdates(artifactID) || s.hasDurableAppend(artifactID) {
		return versions.Stored{}, "", false, nil
	}
	// A room evicted since has no instance for the document this read found (instanceOf), so its
	// cursor is nil and the read is not served.
	if cursor := s.cursorOf(live); cursor == nil || cursor.heldThrough() != *head {
		return versions.Stored{}, "", false, nil
	}
	return versions.Stored{Text: *markdown, RendererVersion: renderer, SchemaVersion: declared}, *token, true, nil
}
