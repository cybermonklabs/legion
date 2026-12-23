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
			where u.artifact_id = $1 and u.version >= ` + historyFloor + ` and u.version = (select version from head))`

func renderStampOf(logger *slog.Logger, artifactID string, tree *pmdoc.Node) RenderStamp {
	if tree == nil {
		return RenderStamp{}
	}
	token, err := nodeToken(tree)
	if err != nil {
		logTo(logger).Warn("dispatch: a document version stored no render stamp: its tree has no document token",
			"artifact", artifactID, "error", err)
		return RenderStamp{}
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
	return renderStampOf(l.logger(), artifactID, rendered.tree)
}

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

func (s *Service) storedText(ctx context.Context, artifactID string) (versions.Stored, string, bool, error) {
	if _, joined := txFromContext(ctx); joined {
		return versions.Stored{}, "", false, nil
	}
	if err := s.awaitRoomRecovery(ctx, artifactID); err != nil {
		return versions.Stored{}, "", false, err
	}
	live := s.srv.GetDoc(artifactID)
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
	if rendering := s.renderingOf(live); rendering == nil || !rendering.allClassified() {
		return versions.Stored{}, "", false, nil
	}
	if hook := s.commitHooks.beforeStoredTextCounts.Load(); hook != nil {
		(*hook)(artifactID)
	}
	if s.hasPendingUpdates(artifactID) || s.hasDurableAppend(artifactID) {
		return versions.Stored{}, "", false, nil
	}
	if cursor := s.cursorOf(live); cursor == nil || cursor.heldThrough() != *head {
		return versions.Stored{}, "", false, nil
	}
	return versions.Stored{Text: *markdown, RendererVersion: renderer, SchemaVersion: declared}, *token, true, nil
}
