package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type windowSource struct {
	tx         pgx.Tx
	schema     pmdoc.Schema
	owner      artifactOwner
	windowless bool
	replaced   bool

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

	known   bool
	indexed *int
	rows    []indexedBlock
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
	// kept for one release: window-membership-repair
	liveIsHeldByRoom
	// kept for one release: window-membership-repair
	liveIsUnnamed
)

func judgeLive(live, stored string, renderer *int, declared int, settling bool) liveText {
	switch {
	case live == stored, holdsRendering(stored, renderer, declared, live):
		return liveIsLatest
	case settling:
		return liveIsAhead
	}
	return liveIsStray
}

func judgeDocument(ctx context.Context, tx pgx.Tx, artifactID string, live renderedDocument, latest versions.Stored, cursor int64, settling bool) (liveText, error) {
	judged := judgeLive(live.markdown, latest.Text, latest.RendererVersion, latest.SchemaVersion, settling)
	if judged != liveIsStray || latest.RendererVersion != nil && *latest.RendererVersion >= pmdoc.RendererVersion {
		return judged, nil
	}
	if _, err := latest.Tree(); err != nil {
		return liveIsStray, nil
	}
	changed, err := contentChangedSinceVersion(ctx, tx, artifactID, cursor)
	stamped := live.loaded.Version != 0
	switch {
	case err != nil || changed:
		return liveIsStray, err
	case !stamped && live.tokenErr == nil:
		return liveIsHeldByRoom, nil
	case !stamped || live.loaded.Version < cursor:
		return liveIsStray, nil
	}
	return liveIsLatest, nil
}

// kept for one release: window-membership-repair
func (source *windowSource) requireLiveIDs(ctx context.Context, artifactID string) (err error) {
	if source.readable && source.unnamed && source.judged == liveIsLatest {
		source.judged = liveIsUnnamed
		source.rows, err = indexedBlocks(ctx, source.tx, artifactID)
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

func (s *Service) lockWindowSource(ctx context.Context, artifactID, settings string) (source windowSource, err error) {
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
	read, rendered, hasState, readErr := s.stampedText(ctx, artifactID)
	if ctx.Err() != nil {
		return windowSource{}, ctx.Err()
	}
	if readErr != nil && !errors.Is(readErr, ErrDocumentUnloadable) && !errors.Is(readErr, ErrDocOutsideSchema) {
		return windowSource{}, readErr
	}
	source, err = s.lockWindowOwner(ctx, artifactID, settings)
	source.schema = schema
	if err != nil || source.windowless {
		return source, err
	}
	defer func() {
		if err != nil {
			_ = source.tx.Rollback(ctx)
		}
	}()
	source.live, source.liveBlocks, source.unnamed = rendered.markdown, rendered.offsets, rendered.unnamed
	source.readable, source.readErr = readErr == nil && hasState, readErr
	var cursor int64
	err = source.tx.QueryRow(ctx, latestDocumentText, artifactID).Scan(&source.stored, &source.declared, &source.number,
		&source.renderer, &cursor, &source.known, &source.indexed, &source.settling)
	if errors.Is(err, pgx.ErrNoRows) {
		source.windowless = true
		return source, nil
	}
	if err != nil {
		return source, fmt.Errorf("re-read the latest version of %s for its windows: %w", artifactID, err)
	}
	source.settling = source.settling && !source.owner.Removed
	if source.readable {
		latest := versions.Stored{Number: source.number, Text: source.stored, RendererVersion: source.renderer, SchemaVersion: source.declared}
		if source.judged, err = judgeDocument(ctx, source.tx, artifactID, rendered, latest, cursor, source.settling); err != nil {
			return source, err
		}
	}
	if source.judged != liveIsAhead {
		if source.replaced, err = documentReplaced(ctx, source.tx, artifactID, read); err != nil || source.replaced {
			return source, err
		}
	}
	if !source.known || !source.readable || source.judged != liveIsLatest {
		source.rows, err = indexedBlocks(ctx, source.tx, artifactID)
	}
	return source, err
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

var latestDocumentText = `
		select ` + versions.TextOf("v") + `, coalesce(` + versions.SchemaVersionOf("v") + `, 0), v.number, v.renderer_version, v.doc_update_version,
			b.artifact_id is not null, b.version,
			exists (select from doc_settlements_pending p where p.artifact_id = v.artifact_id)
		from artifact_versions v left join document_block_versions b on b.artifact_id = v.artifact_id
		where v.artifact_id = $1 and ` + versions.IsDocument("v") + `
		order by v.number desc limit 1
	`
