package docs

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type windowSource struct {
	tx         pgx.Tx
	owner      artifactOwner
	windowless bool
	replaced   bool

	read       DocumentStamp
	live       string
	liveBlocks []pmdoc.BlockOffset
	readable   bool
	readErr    error

	stored           string
	number, declared int
	renderer         *int
}

func (s *Service) lockWindowSource(ctx context.Context, artifactID string, options pgx.TxOptions) (source windowSource, err error) {
	retired, err := documentRetired(ctx, s.store.Pool, artifactID)
	gone := errors.Is(err, pgx.ErrNoRows)
	if err != nil && !gone {
		return windowSource{}, err
	}
	if gone || retired {
		source, err := s.lockWindowOwner(ctx, artifactID, options)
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
	err = source.tx.QueryRow(ctx, latestDocumentText, artifactID).Scan(&source.stored, &source.declared, &source.number, &source.renderer)
	if errors.Is(err, pgx.ErrNoRows) {
		source.windowless = true
		return source, nil
	}
	if err != nil {
		return source, fmt.Errorf("re-read the latest version of %s for its windows: %w", artifactID, err)
	}
	if !source.readable {
		source.replaced, err = documentReplaced(ctx, source.tx, artifactID, read)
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
		select ` + versions.TextOf("v") + `, coalesce(` + versions.SchemaVersionOf("v") + `, 0), v.number, v.renderer_version
		from artifact_versions v
		where v.artifact_id = $1 and ` + versions.IsDocument("v") + `
		order by v.number desc limit 1
	`
