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

	read       DocumentStamp
	live       string
	liveBlocks []pmdoc.BlockOffset
	readable   bool
	readErr    error
	settling   bool
	judged     liveText
	unnamed    bool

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
	refusedIndex   lastingRefusal = "a block of the index is not found in the text of its version"
	refusedUnnamed lastingRefusal = "a block of the latest version has no ID in the live text or in the index"
)

type liveText int

const (
	liveIsLatest liveText = iota
	liveIsAhead
	liveIsStray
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

func lacksBlockID(live string, blocks []pmdoc.BlockOffset) bool {
	tree, err := pmdoc.ParseRendering(live)
	if err != nil {
		return true
	}
	markdown, all, err := documentMarkdownWithOffsets(tree)
	if err != nil || markdown != live {
		return true
	}
	holders := make(map[string]int, len(blocks))
	for _, block := range blocks {
		holders[block.ID]++
	}
	type place struct {
		blockType string
		from, to  int
	}
	named := make(map[place]bool, len(blocks))
	for _, block := range blocks {
		if holders[block.ID] == 1 {
			named[place{block.Type, block.From, block.To}] = true
		}
	}
	return slices.ContainsFunc(all, func(block pmdoc.BlockOffset) bool {
		return !named[place{block.Type, block.From, block.To}]
	})
}

func (source *windowSource) requireLiveIDs(ctx context.Context, artifactID string) (err error) {
	if source.readable && source.judged == liveIsLatest && lacksBlockID(source.live, source.liveBlocks) {
		source.unnamed = true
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
	case source.readable && source.judged == liveIsLatest && !source.unnamed:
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

func (s *Service) lockWindowSource(ctx context.Context, artifactID string, options pgx.TxOptions) (source windowSource, err error) {
	schema := pmdoc.ServedSchema()
	retired, err := documentRetired(ctx, s.store.Pool, artifactID)
	gone := errors.Is(err, pgx.ErrNoRows)
	if err != nil && !gone {
		return windowSource{}, err
	}
	if gone || retired {
		source, err := s.lockWindowOwner(ctx, artifactID, options)
		source.schema = schema
		if err != nil || source.windowless {
			return source, err
		}
		if err := source.tx.Rollback(ctx); err != nil {
			return windowSource{}, err
		}
	}
	read, live, liveBlocks, hasState, readErr := s.stampedText(ctx, artifactID)
	if ctx.Err() != nil {
		return windowSource{}, ctx.Err()
	}
	if readErr != nil && !errors.Is(readErr, ErrDocumentUnloadable) && !errors.Is(readErr, ErrDocOutsideSchema) {
		return windowSource{}, readErr
	}
	source, err = s.lockWindowOwner(ctx, artifactID, options)
	source.schema = schema
	if err != nil || source.windowless {
		return source, err
	}
	defer func() {
		if err != nil {
			_ = source.tx.Rollback(ctx)
		}
	}()
	source.read, source.live, source.liveBlocks = read, live, liveBlocks
	source.readable, source.readErr = readErr == nil && hasState, readErr
	err = source.tx.QueryRow(ctx, latestDocumentText, artifactID).Scan(&source.stored, &source.declared, &source.number,
		&source.renderer, &source.known, &source.indexed, &source.settling)
	if errors.Is(err, pgx.ErrNoRows) {
		source.windowless = true
		return source, nil
	}
	if err != nil {
		return source, fmt.Errorf("re-read the latest version of %s for its windows: %w", artifactID, err)
	}
	source.settling = source.settling && !source.owner.Removed
	if source.readable {
		source.judged = judgeLive(live, source.stored, source.renderer, source.declared, source.settling)
	} else if source.replaced, err = documentReplaced(ctx, source.tx, artifactID, read); err != nil || source.replaced {
		return source, err
	}
	if !source.known || !source.readable || source.judged != liveIsLatest {
		source.rows, err = indexedBlocks(ctx, source.tx, artifactID)
	}
	return source, err
}

func (s *Service) lockWindowOwner(ctx context.Context, artifactID string, options pgx.TxOptions) (source windowSource, err error) {
	source.tx, err = s.store.Pool.BeginTx(ctx, options)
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
		select ` + versions.TextOf("v") + `, coalesce(` + versions.SchemaVersionOf("v") + `, 0), v.number, v.renderer_version,
			b.artifact_id is not null, b.version,
			exists (select from doc_settlements_pending p where p.artifact_id = v.artifact_id)
		from artifact_versions v left join document_block_versions b on b.artifact_id = v.artifact_id
		where v.artifact_id = $1 and ` + versions.IsDocument("v") + `
		order by v.number desc limit 1
	`
