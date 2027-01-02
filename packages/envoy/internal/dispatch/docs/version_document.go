package docs

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// versionDocument is the document of the newest version, read from the stored edits up to its end.
// markdown is the rendering that the offsets of blocks belong to, and not the stored text of the version.
type versionDocument struct {
	version  int
	markdown string
	blocks   []pmdoc.BlockOffset
}

// firstEditPastVersionSQL selects the version and the time of the first stored edit of the document $1
// that changed the text after the place of its newest version, and no row where there is none. The end of
// the newest version is the last stored edit before that one: the edits between the two give ids and marks
// to the text of the version.
const firstEditPastVersionSQL = `
	select next.version, next.created_at from doc_updates next
	where next.artifact_id = $1 and next.content_changed and next.version <= ` + headVersion + `
		and next.version > coalesce((
			select newest.doc_update_version from artifact_versions newest
			where newest.artifact_id = $1 order by newest.number desc limit 1
		), 0)
	order by next.version limit 1`

const pastEveryEdit = `9223372036854775807`

type versionWithEnd struct {
	versions.Stored
	indexed bool
}

var newestVersionRead = `
	with past as (` + firstEditPastVersionSQL + `
	)
	select v.number, ` + versions.TextOf("v") + `, v.renderer_version, coalesce(` + versions.SchemaVersionOf("v") + `, 0),
	       exists (select 1 from document_indexed_versions i where i.artifact_id = v.artifact_id and i.version = v.number),
	       coalesce((
	           select max(d.version) from doc_updates d
	           where d.artifact_id = v.artifact_id and d.version <= ` + headVersion + `
	             and d.version < coalesce((select version from past), ` + pastEveryEdit + `)
	       ), 0)
	from artifact_versions v
	where v.artifact_id = $1 and ` + versions.IsDocument("v") + `
	order by v.number desc limit 1`

func readNewestVersion(ctx context.Context, tx pgx.Tx, artifactID string) (newest versionWithEnd, end int64, err error) {
	err = tx.QueryRow(ctx, newestVersionRead, artifactID).
		Scan(&newest.Number, &newest.Text, &newest.RendererVersion, &newest.SchemaVersion, &newest.indexed, &end)
	if errors.Is(err, pgx.ErrNoRows) {
		return versionWithEnd{}, 0, nil
	}
	if err != nil {
		return versionWithEnd{}, 0, fmt.Errorf("read the newest version of %s and its end: %w", artifactID, err)
	}
	return newest, end, nil
}

// readVersionDocument answers false where the stored edits up to the end of the newest version do not give
// its text any more.
func (s *Service) readVersionDocument(ctx context.Context, artifactID string) (document versionDocument, found bool, err error) {
	document, found, err = s.foldVersionDocument(ctx, artifactID)
	if err != nil && !refusesStoredEdits(err) {
		return versionDocument{}, false, err
	}
	if err != nil || !found {
		return versionDocument{}, false, ctx.Err()
	}
	return document, true, nil
}

func refusesStoredEdits(err error) bool {
	return errors.Is(err, ErrDocumentUnloadable) || errors.Is(err, crdt.ErrInvalidUpdate) ||
		errors.Is(err, ErrDocOutsideSchema) || errors.Is(err, ErrDocNewerContent)
}

func (s *Service) foldVersionDocument(ctx context.Context, artifactID string) (versionDocument, bool, error) {
	var newest versionWithEnd
	loaded, err := s.persistence.pgVersioned().loadDocumentThrough(ctx, artifactID, func(ctx context.Context, tx pgx.Tx) (end int64, err error) {
		newest, end, err = readNewestVersion(ctx, tx, artifactID)
		return end, err
	})
	if err != nil || loaded.Doc == nil {
		return versionDocument{}, false, err
	}
	tree, err := treeOf(loaded.Doc)
	if err != nil {
		return versionDocument{}, false, err
	}
	// A pass that read the open page can have indexed such a block since, under the id that it got later.
	if newest.indexed && pmdoc.BlockIDRepairCount(tree) > 0 {
		return versionDocument{}, false, nil
	}
	document, found, err := s.versionDocumentOf(ctx, artifactID, newest, tree)
	if err != nil || found {
		return document, found, err
	}
	storable, err := s.readStorableVersionTree(ctx, artifactID, tree)
	if err != nil || storable == tree {
		return versionDocument{}, false, err
	}
	return s.versionDocumentOf(ctx, artifactID, newest, storable)
}

func (s *Service) versionDocumentOf(ctx context.Context, artifactID string, v versionWithEnd, tree *pmdoc.Node) (versionDocument, bool, error) {
	rendered, err := s.textOfVersion(artifactID, v.Stored, tree, false).document(ctx, tree)
	if err != nil {
		return versionDocument{}, false, err
	}
	if holds, err := versionHolds(ctx, s.codec, v.Stored, rendered.Markdown); err != nil || !holds {
		return versionDocument{}, false, err
	}
	return versionDocument{version: v.Number, markdown: rendered.Markdown, blocks: rendered.Offsets}, true, nil
}

func (s *Service) readStorableVersionTree(ctx context.Context, artifactID string, tree *pmdoc.Node) (*pmdoc.Node, error) {
	rooms, err := s.store.Pool.Rooms()
	if err != nil {
		return nil, err
	}
	tx, err := rooms.Snapshot(ctx, 0)
	if err != nil {
		return nil, fmt.Errorf("begin the read of a version's asks: %w", err)
	}
	defer tx.Rollback(ctx)
	return storableVersionTree(ctx, tx, artifactID, tree)
}
