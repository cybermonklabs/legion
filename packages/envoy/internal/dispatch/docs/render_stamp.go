package docs

import (
	"context"
	"fmt"
	"log/slog"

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
	rendered := l.writtenRendering(artifactID)
	if rendered.tree == nil && rendered.document == nil || rendered.markdown != markdown {
		return RenderStamp{}
	}
	return renderedStampOf(l.logger(), artifactID, rendered)
}

var storedVersionSQL = `
		select v.text, v.document_token, v.head_version, v.doc_update_row, v.renderer_version,
			coalesce(v.declared, 0), s.version, s.row_xmin, v.schema_digest
		from (` + documentStampSQL + `
		) s
		left join lateral (
			select ` + versions.TextOf("latest") + ` as text, latest.document_token, latest.head_version,
				latest.doc_update_row, latest.renderer_version, ` + versions.SchemaVersionOf("latest") + ` as declared,
				` + versions.SchemaDigestOf("latest") + ` as schema_digest
			from artifact_versions latest where latest.artifact_id = $1 order by latest.number desc limit 1
		) v on true`

func (s *Service) storedText(ctx context.Context, artifactID string) (versions.Stored, string, bool, error) {
	if _, joined := txFromContext(ctx); joined {
		return versions.Stored{}, "", false, nil
	}
	schema, _ := ctx.Value(pinnedSchemaKey{}).(pmdoc.Schema)
	if schema == (pmdoc.Schema{}) {
		schema = pmdoc.ServedSchema()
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
	var schemaDigest *string
	var declared int
	var stamp DocumentStamp
	if err := s.store.Pool.QueryRow(ctx, storedVersionSQL, artifactID).Scan(
		&markdown, &token, &head, &row, &renderer, &declared, &stamp.Version, &stamp.Row, &schemaDigest,
	); err != nil {
		return versions.Stored{}, "", false, fmt.Errorf("read the document's stored version: %w", err)
	}
	if markdown == nil || token == nil || head == nil || row == nil || renderer == nil || schemaDigest == nil {
		return versions.Stored{}, "", false, nil
	}
	if *renderer != pmdoc.RendererVersion || *head != stamp.Version || *row != stamp.Row ||
		!schema.MatchesStoredDigest(*schemaDigest) {
		return versions.Stored{}, "", false, nil
	}
	rendering := s.renderingOf(live)
	if rendering == nil || !rendering.allClassified() || rendering.loadedUnder != schema {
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
