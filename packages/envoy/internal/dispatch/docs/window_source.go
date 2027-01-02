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
	// windows are those that a step has begun to write, and again says that the next step is to go on with them.
	windows *refs.DocumentWindows
	again   bool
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

func judgeDocument(ctx context.Context, q store.Queryer, artifactID string, schema pmdoc.Schema, live renderedDocument, latest *versionReading, cursor int64, settling bool) (liveText, error) {
	judged := judgeLive(latest.holdsUnder(schema, live.markdown), settling)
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

func (source windowSource) latest() *versionReading {
	return &versionReading{Stored: versions.Stored{Text: source.stored, RendererVersion: source.renderer, SchemaVersion: source.declared}, digest: source.digest}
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

// underWindowSource runs work on the source of a document's windows, with their text made, in a step that holds
// the lock of the document's owner. work answers whether the step keeps what it wrote, and runs again, in a step of
// its own, after each batch of the windows that is not the last (writeSourceWindows). The match of a large text with
// its index takes too long to hold that lock, so all of it is read and made before, and replaced says that the
// document no longer stands as it was read.
func (s *Service) underWindowSource(ctx context.Context, artifactID, settings string, liveIDs bool, work func(ctx context.Context, source *windowSource) (keep bool, err error)) error {
	schema := pmdoc.ServedSchema()
	retired, err := documentRetired(ctx, s.store.Pool, artifactID)
	gone := errors.Is(err, pgx.ErrNoRows)
	if err != nil && !gone {
		return err
	}
	if gone || retired {
		source := windowSource{schema: schema}
		if err := s.windowStep(ctx, &source, artifactID, settings, func(ctx context.Context) (bool, error) {
			if !source.windowless {
				return false, nil
			}
			return work(ctx, &source)
		}); err != nil || source.windowless {
			return err
		}
	}
	source, err := s.readWindowSource(ctx, artifactID, liveIDs)
	if err != nil {
		return err
	}
	source.schema = schema
	for source.again = true; source.again; {
		source.again = false
		if err := s.windowStep(ctx, &source, artifactID, settings, func(ctx context.Context) (bool, error) {
			if !source.windowless {
				if err := s.checkWindowSource(ctx, &source, artifactID); err != nil {
					return false, err
				}
			}
			return work(ctx, &source)
		}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) windowStep(ctx context.Context, source *windowSource, artifactID, settings string, work func(ctx context.Context) (keep bool, err error)) error {
	return s.store.Pool.InBackground(ctx, store.BackgroundStep{
		Name: "search-windows", Subject: artifactID,
		Options: pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, Settings: settings,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) (err error) {
			source.tx, source.windowless = tx, false
			source.owner, _, err = lockArtifactOwner(ctx, tx, artifactID)
			if errors.Is(err, pgx.ErrNoRows) {
				source.windowless = true
				return nil
			}
			return err
		},
		Work: func(ctx context.Context, tx pgx.Tx) (err error) {
			if !source.windowless && source.owner.Retired {
				if source.windowless, err = refs.SettleUnindexedDocumentWindows(ctx, tx, artifactID); err != nil {
					return err
				}
			}
			if keep, err := work(ctx); err != nil || keep {
				return err
			}
			return tx.Rollback(ctx)
		},
		Completes: func() bool { return !source.again },
	})
}

// checkWindowSource says whether the document that was read before still stands as it was read.
func (s *Service) checkWindowSource(ctx context.Context, source *windowSource, artifactID string) (err error) {
	var stand string
	if err := source.tx.QueryRow(ctx, latestDocumentStand, artifactID).Scan(&stand); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("re-read the latest version of %s for its windows: %w", artifactID, err)
	}
	switch {
	case stand != source.stand:
		source.replaced = true
	case stand == "":
		source.windowless = true
	case source.judged != liveIsAhead:
		source.replaced, err = documentReplaced(ctx, source.tx, artifactID, source.read)
	}
	return err
}

// writeSourceWindows writes the next batch of the windows of source's document to source.tx, and answers whether it
// was the last. A batch before the last is kept, and the next one comes in another step, so that the document's
// owner is free in between. Where the document changed by then, what stands is kept too, and the document stays owed
// its windows.
func (s *Service) writeSourceWindows(ctx context.Context, source *windowSource, artifactID string) (last bool, err error) {
	if source.windows == nil {
		source.windows = refs.NewDocumentWindows(artifactID, source.text.markdown, source.text.blocks)
	}
	if last, err = source.windows.Write(ctx, source.tx); err != nil || last {
		return last, err
	}
	// Read before the commit, since another pass can write the row as soon as the owner is free.
	if err := source.tx.QueryRow(ctx, latestDocumentStand, artifactID).Scan(&source.stand); err != nil {
		return false, fmt.Errorf("read the stand of %s after a batch of its windows: %w", artifactID, err)
	}
	source.again = !s.overtaken(artifactID, source.schema)
	return false, nil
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

const (
	settlementComes = `exists (select from doc_settlements_pending p where p.artifact_id = v.artifact_id)
			and not exists (select from artifact_deletions d where d.artifact_id = v.artifact_id and d.deleted_at is not null)`
	// documentStand changes with all that windowText reads beside the live text. Each pass over the blocks ends with a
	// write of their document_block_versions row, and each batch of their windows writes it, so xmin stands for both.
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
