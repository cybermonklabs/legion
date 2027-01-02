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
	source.schema = schema
	err = s.lockReadSource(ctx, &source, artifactID, settings)
	return source, err
}

// lockReadSource locks the owner of a document that was read before, and says whether the document still stands
// as it was read.
func (s *Service) lockReadSource(ctx context.Context, source *windowSource, artifactID, settings string) (err error) {
	locked, err := s.lockWindowOwner(ctx, artifactID, settings)
	if err != nil {
		return err
	}
	source.tx, source.owner, source.windowless = locked.tx, locked.owner, locked.windowless
	if source.windowless {
		return nil
	}
	defer func() {
		if err != nil {
			_ = source.tx.Rollback(ctx)
		}
	}()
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

// writeSourceWindows writes the windows of source's document and leaves the last of them to source.tx, for the
// caller to commit. It commits those before, and lets go of the document's owner after each batch. It answers false
// where the document changed in between: what it committed stays, and the document stays owed its windows.
func (s *Service) writeSourceWindows(ctx context.Context, source *windowSource, artifactID, settings string) (stands bool, err error) {
	windows := refs.NewDocumentWindows(artifactID, source.text.markdown, source.text.blocks)
	for {
		last, err := windows.Write(ctx, source.tx)
		if err != nil {
			return false, err
		}
		if last {
			return true, nil
		}
		// Read before the commit, since another pass can write the row as soon as the owner is free.
		if err := source.tx.QueryRow(ctx, latestDocumentStand, artifactID).Scan(&source.stand); err != nil {
			return false, fmt.Errorf("read the stand of %s after a batch of its windows: %w", artifactID, err)
		}
		if s.overtaken(artifactID, source.schema) {
			return false, nil
		}
		if err := source.tx.Commit(ctx); err != nil {
			return false, err
		}
		if err := s.lockReadSource(ctx, source, artifactID, settings); err != nil {
			return false, err
		}
		if source.windowless || source.replaced {
			return false, nil
		}
	}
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
	source.tx, err = s.beginWindows(ctx, settings, func(ctx context.Context, tx pgx.Tx) (err error) {
		source.owner, _, err = lockArtifactOwner(ctx, tx, artifactID)
		if source.windowless = errors.Is(err, pgx.ErrNoRows); source.windowless {
			return nil
		}
		return err
	})
	if err != nil {
		return windowSource{}, err
	}
	if source.owner.Retired {
		if source.windowless, err = refs.SettleUnindexedDocumentWindows(ctx, source.tx, artifactID); err != nil {
			_ = source.tx.Rollback(ctx)
		}
	}
	return source, err
}

func (s *Service) beginWindows(ctx context.Context, settings string, opening func(context.Context, pgx.Tx) error) (pgx.Tx, error) {
	if settings == "" {
		return s.store.Pool.BeginInTurn(ctx, opening)
	}
	waiting, stop := context.WithTimeout(ctx, windowMembershipTickBudget)
	defer stop()
	return s.store.Pool.BeginInTurnWithin(waiting, func(ctx context.Context, tx pgx.Tx) (context.Context, func(), error) {
		_, err := tx.Exec(ctx, settings)
		return ctx, func() {}, err
	}, opening)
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
