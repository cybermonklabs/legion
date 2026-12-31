package docs

import (
	"context"
	"errors"
	"fmt"
	"hash/maphash"
	"log/slog"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type RenderStamp struct {
	Token        *string
	Renderer     *int
	SchemaDigest string
	schema       pmdoc.Schema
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
	return RenderStamp{Token: &token, Renderer: &renderer, SchemaDigest: schema.Digest(), schema: schema}
}

// provedVersion is a stored version whose text and token are the document's rendering under schema.
type provedVersion struct {
	number int
	schema pmdoc.Schema
	sum    uint64
}

var provedSumSeed = maphash.MakeSeed()

func provedVersionOf(number int, schema pmdoc.Schema, markdown, token string) *provedVersion {
	return &provedVersion{number: number, schema: schema, sum: maphash.Comparable(provedSumSeed, [2]string{markdown, token})}
}

func (l *Ledger) proveVersions() {
	for artifactID, written := range l.latest {
		if written.proved == nil {
			continue
		}
		if rendering := l.service.renderingOf(l.service.srv.GetDoc(artifactID)); rendering != nil {
			rendering.proved.Store(written.proved)
		}
	}
}

func (l *Ledger) RenderStampOf(artifactID, markdown string) RenderStamp {
	if written, held := l.wholeTextOf(artifactID); held && written.markdown == markdown {
		return written.stamp
	}
	return RenderStamp{}
}

var storedVersionSQL = `
		select v.number, v.text, v.document_token, v.head_version, v.doc_update_row, v.renderer_version,
			coalesce(v.declared, 0), s.version, s.row_xmin
		from (` + documentStampSQL + `
		) s
		left join lateral (
			select latest.number, ` + versions.TextOf("latest") + ` as text, latest.document_token, latest.head_version,
				latest.doc_update_row, latest.renderer_version, ` + versions.SchemaVersionOf("latest") + ` as declared
			from artifact_versions latest where latest.artifact_id = $1 order by latest.number desc limit 1
		) v on true`

// The row of a version that an earlier build stored does not say which schema its text was made
// under. The write that stores a version proves it to its own process, and the room's rendering
// proves it to any other, once for each schema served. A room that this build cannot read has none to compare, so its stored text stands.
func (r *roomRendering) standsBeside(ctx context.Context, live *crdt.Doc, number int, markdown, token string) bool {
	stored := provedVersionOf(number, pmdoc.ServedSchema(), markdown, token)
	if proved := r.proved.Load(); proved != nil && *proved == *stored {
		return true
	}
	read, _, err := r.residentRead(ctx, live, false)
	if unread := documentSchemaError(err); unread != nil {
		if !errors.Is(unread, ErrDocOutsideSchema) && !errors.Is(unread, ErrDocNewerContent) {
			return false
		}
	} else if read != nil && (read.markdown != markdown || read.token != token) {
		return false
	}
	if pmdoc.ServedSchema() == stored.schema {
		r.proved.Store(stored)
	}
	return true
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
	var number, renderer *int
	var declared int
	var stamp DocumentStamp
	if err := s.store.Pool.QueryRow(ctx, storedVersionSQL, artifactID).Scan(
		&number, &markdown, &token, &head, &row, &renderer, &declared, &stamp.Version, &stamp.Row,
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
	if declared <= pmdoc.SchemaVersion() && !rendering.standsBeside(ctx, live, *number, *markdown, *token) {
		return versions.Stored{}, "", false, nil
	}
	return versions.Stored{Text: *markdown, RendererVersion: renderer, SchemaVersion: declared}, *token, true, nil
}
