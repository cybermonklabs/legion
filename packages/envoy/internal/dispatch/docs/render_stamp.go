package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type RenderStamp struct {
	Token        *string
	Renderer     *int
	SchemaDigest string
}

const RenderStampHead = `with head as (select ` + headVersion + ` as version)`

const RenderStampColumns = `head_version, doc_update_row, document_token, renderer_version`

const RenderStampValues = `(select version from head),
		(select u.xmin::text from doc_updates u
			where u.artifact_id = $1 and u.version = (select version from head))`

func renderStampOf(logger *slog.Logger, artifactID string, tree *pmdoc.Node, schema pmdoc.Schema) RenderStamp {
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
	return RenderStamp{Token: &token, Renderer: &renderer, SchemaDigest: schema.Digest()}
}

func renderedStampOf(logger *slog.Logger, artifactID string, rendered renderedTree) RenderStamp {
	if rendered.token == "" {
		return renderStampOf(logger, artifactID, rendered.tree, rendered.schema)
	}
	token, renderer := rendered.token, pmdoc.RendererVersion
	return RenderStamp{Token: &token, Renderer: &renderer, SchemaDigest: rendered.schema.Digest()}
}

func (l *Ledger) RenderStampOf(artifactID, markdown string) RenderStamp {
	if written, held := l.wholeTextOf(artifactID); held && written.markdown == markdown {
		return written.stamp
	}
	return RenderStamp{}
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

// The row of a version does not say which schema its text was made under, so the room's own
// rendering, which its load made, proves it. A room that this build cannot read has none to compare,
// so its stored text stands.
func (r *roomRendering) standsBeside(ctx context.Context, live *crdt.Doc, markdown, token string) bool {
	read, _, err := r.residentRead(ctx, live, false)
	if unread := documentSchemaError(err); unread != nil {
		return errors.Is(unread, ErrDocOutsideSchema) || errors.Is(unread, ErrDocNewerContent)
	}
	return read == nil || read.markdown == markdown && read.token == token
}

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
	rendering := s.renderingOf(live)
	if rendering == nil || !rendering.allClassified() {
		return versions.Stored{}, "", false, nil
	}
	s.commitHooks.storedTextCounts(artifactID)
	if s.hasPendingUpdates(artifactID) || s.hasDurableAppend(artifactID) {
		return versions.Stored{}, "", false, nil
	}
	if cursor := s.cursorOf(live); cursor == nil || cursor.heldThrough() != *head {
		return versions.Stored{}, "", false, nil
	}
	if declared <= pmdoc.SchemaVersion() && !rendering.standsBeside(ctx, live, *markdown, *token) {
		return versions.Stored{}, "", false, nil
	}
	return versions.Stored{Text: *markdown, RendererVersion: renderer, SchemaVersion: declared}, *token, true, nil
}
