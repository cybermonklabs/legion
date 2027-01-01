package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type windowSource struct {
	tx         pgx.Tx
	schema     pmdoc.Schema
	owner      artifactOwner
	windowless bool
	replaced   bool

	read       DocumentStamp
	live       string
	liveBlocks []pmdoc.BlockOffset
	unnamed    bool
	readable   bool
	readErr    error
	settling   bool
	judged     liveText

	stored           string
	number, declared int
	renderer         *int
	digest           string

	known   bool
	indexed *int
	rows    []indexedBlock

	// stand is what documentStand gave at the read, and empty for a document with no version.
	stand string
	text  windowText
}

type windowText struct {
	markdown string
	blocks   []pmdoc.BlockOffset
	err      error
}

type lastingRefusal string

func (r lastingRefusal) Error() string { return string(r) }

const (
	refusedLoad    lastingRefusal = "the live document cannot be read, so no blocks for its windows are known"
	refusedParse   lastingRefusal = "the stored text of the latest version does not parse"
	refusedIndex   lastingRefusal = "a block of the index is not in the text of its version"
	refusedUnnamed lastingRefusal = "a block of the latest version has its ID neither in the live text nor in the index"
)

type liveText int

const (
	liveIsLatest liveText = iota
	liveIsAhead
	liveIsStray
	liveIsHeldByRoom
	// kept for one release: window-membership-repair
	liveIsUnnamed
)

func judgeLive(latest, settling bool) liveText {
	switch {
	case latest:
		return liveIsLatest
	case settling:
		return liveIsAhead
	}
	return liveIsStray
}

func judgeDocument(ctx context.Context, q store.Queryer, artifactID string, schema pmdoc.Schema, live renderedDocument, latest versionRendering, cursor int64, settling bool) (liveText, error) {
	judged := judgeLive(latest.holds(schema, live.markdown), settling)
	loaded, held := live.loaded, live.loaded.Version == 0 && live.tokenErr == nil
	if held {
		loaded.Version = max(cursor, 1)
	}
	if judged != liveIsStray || !olderRendering(latest, cursor, loaded) {
		return judged, nil
	}
	changed, err := contentChangedSinceVersion(ctx, q, artifactID, cursor)
	switch {
	case err != nil || changed:
		return liveIsStray, err
	case held:
		return liveIsHeldByRoom, nil
	}
	return liveIsLatest, nil
}

func (source windowSource) latest() versionRendering {
	return versionRendering{markdown: source.stored, stamp: source.renderer, declared: source.declared, digest: source.digest}
}

// kept for one release: window-membership-repair
func (source *windowSource) requireLiveIDs(ctx context.Context, q store.Queryer, artifactID string) (err error) {
	if source.readable && source.unnamed && source.judged == liveIsLatest {
		source.judged = liveIsUnnamed
		source.rows, err = indexedBlocks(ctx, q, artifactID)
	}
	return err
}

func (source windowSource) current() bool {
	return source.indexed != nil && *source.indexed == source.number
}

func (source windowSource) windowText() (string, []pmdoc.BlockOffset, error) {
	if !source.readable || source.live != source.stored {
		if err := pmdoc.AdmitDeclared(source.declared, source.stored); err != nil {
			return "", nil, newerContent(err)
		}
	}
	switch {
	case source.readable && source.judged == liveIsLatest:
		return source.live, source.liveBlocks, nil
	case !source.readable && source.current() && len(source.rows) == 0:
		return source.stored, nil, nil
	case source.readErr != nil:
		return source.stored, nil, fmt.Errorf("%w: %w", refusedLoad, source.readErr)
	}
	markdown, blocks, unnamed, err := closedVersionBlocks(source.stored, source.live, source.liveBlocks, source.rows)
	if err = documentSchemaError(err); errors.Is(err, ErrDocNewerContent) {
		return "", nil, err
	}
	if err != nil {
		return source.stored, nil, fmt.Errorf("%w: %w", refusedParse, err)
	}
	named := make(map[string]bool, len(blocks))
	for _, block := range blocks {
		named[block.ID] = true
	}
	switch {
	case source.current() && slices.ContainsFunc(source.rows, func(row indexedBlock) bool { return !named[row.id] }):
		return markdown, blocks, refusedIndex
	case unnamed > 0:
		return markdown, blocks, refusedUnnamed
	}
	return markdown, blocks, nil
}

// lockWindowSource answers a document's source with the text of its windows made, under the lock of the
// document's owner. The match of a large text with its index takes too long to hold that lock, so all of it is
// read and made before, and replaced says that the document no longer stands as it was read.
func (s *Service) lockWindowSource(ctx context.Context, artifactID, settings string, liveIDs bool) (source windowSource, err error) {
	schema := pmdoc.ServedSchema()
	retired, err := documentRetired(ctx, s.store.Pool, artifactID)
	gone := errors.Is(err, pgx.ErrNoRows)
	if err != nil && !gone {
		return windowSource{}, err
	}
	if gone || retired {
		source, err := s.lockWindowOwner(ctx, artifactID, settings)
		source.schema = schema
		if err != nil || source.windowless {
			return source, err
		}
		if err := source.tx.Rollback(ctx); err != nil {
			return windowSource{}, err
		}
	}
	source, err = s.readWindowSource(ctx, artifactID, liveIDs)
	if err != nil {
		return windowSource{}, err
	}
	locked, err := s.lockWindowOwner(ctx, artifactID, settings)
	source.schema, source.tx, source.owner, source.windowless = schema, locked.tx, locked.owner, locked.windowless
	if err != nil || source.windowless {
		return source, err
	}
	defer func() {
		if err != nil {
			_ = source.tx.Rollback(ctx)
		}
	}()
	var stand string
	if err := source.tx.QueryRow(ctx, latestDocumentStand, artifactID).Scan(&stand); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return source, fmt.Errorf("re-read the latest version of %s for its windows: %w", artifactID, err)
	}
	switch {
	case stand != source.stand:
		source.replaced = true
	case stand == "":
		source.windowless = true
	case source.judged != liveIsAhead:
		source.replaced, err = documentReplaced(ctx, source.tx, artifactID, source.read)
	}
	return source, err
}

func (s *Service) readWindowSource(ctx context.Context, artifactID string, liveIDs bool) (source windowSource, err error) {
	source.schema = pmdoc.ServedSchema()
	read, rendered, hasState, readErr := s.stampedText(ctx, s.store.Pool, artifactID)
	if ctx.Err() != nil {
		return windowSource{}, ctx.Err()
	}
	if readErr != nil && !errors.Is(readErr, ErrDocumentUnloadable) && !errors.Is(readErr, ErrDocOutsideSchema) {
		return windowSource{}, readErr
	}
	source.read, source.live, source.liveBlocks, source.unnamed = read, rendered.markdown, rendered.offsets, rendered.unnamed
	source.readable, source.readErr = readErr == nil && hasState, readErr
	var cursor int64
	err = s.store.Pool.QueryRow(ctx, latestDocumentText, artifactID).Scan(&source.stand, &source.stored, &source.declared, &source.number,
		&source.renderer, &source.digest, &cursor, &source.known, &source.indexed, &source.settling)
	if errors.Is(err, pgx.ErrNoRows) {
		return source, nil
	}
	if err != nil {
		return windowSource{}, fmt.Errorf("read the latest version of %s for its windows: %w", artifactID, err)
	}
	if source.readable {
		if source.judged, err = judgeDocument(ctx, s.store.Pool, artifactID, source.schema, rendered, source.latest(), cursor, source.settling); err != nil {
			return windowSource{}, err
		}
	}
	if !source.known || !source.readable || source.judged != liveIsLatest {
		if source.rows, err = indexedBlocks(ctx, s.store.Pool, artifactID); err != nil {
			return windowSource{}, err
		}
	}
	if liveIDs {
		if err := source.requireLiveIDs(ctx, s.store.Pool, artifactID); err != nil {
			return windowSource{}, err
		}
	}
	source.text.markdown, source.text.blocks, source.text.err = source.windowText()
	return source, nil
}

func (s *Service) lockWindowOwner(ctx context.Context, artifactID, settings string) (source windowSource, err error) {
	source.tx, err = s.store.Pool.BeginSet(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, settings)
	if err != nil {
		return windowSource{}, err
	}
	defer func() {
		if err != nil {
			_ = source.tx.Rollback(ctx)
		}
	}()
	source.owner, _, err = lockArtifactOwner(ctx, source.tx, artifactID)
	if errors.Is(err, pgx.ErrNoRows) {
		source.windowless = true
		return source, nil
	}
	if err == nil && source.owner.Retired {
		source.windowless, err = refs.SettleUnindexedDocumentWindows(ctx, source.tx, artifactID)
	}
	return source, err
}

const (
	settlementComes = `exists (select from doc_settlements_pending p where p.artifact_id = v.artifact_id)
			and not exists (select from artifact_deletions d where d.artifact_id = v.artifact_id and d.deleted_at is not null)`
	// documentStand changes with all that windowText reads beside the live text. Each pass over the blocks ends with a
	// write of their document_block_versions row, so xmin stands for them too.
	documentStand = `concat_ws(' ', v.number, b.xmin, ` + settlementComes + `)`
)

var latestDocumentStand = `
		select ` + documentStand + fromLatestDocument

var latestDocumentText = `
		select ` + documentStand + `, ` + versions.TextOf("v") + `, coalesce(` + versions.SchemaVersionOf("v") + `, 0), v.number, v.renderer_version, ` + versions.SchemaDigestOf("v") + `, v.doc_update_version,
			b.artifact_id is not null, b.version, ` + settlementComes + fromLatestDocument

var fromLatestDocument = `
		from artifact_versions v left join document_block_versions b on b.artifact_id = v.artifact_id
		where v.artifact_id = $1 and ` + versions.IsDocument("v") + `
		order by v.number desc limit 1
	`
