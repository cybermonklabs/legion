package refs

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// IndexBlocks is refsindex.IndexBlocks, which a test of this package cannot import: refsindex imports
// refs. refsindex_test.go sets it before the first test.
var IndexBlocks func(
	ctx context.Context,
	tx pgx.Tx,
	form versions.Form,
	artifactID string,
	version int,
	versionAt time.Time,
	markdown string,
	blocks []pmdoc.BlockOffset,
	located []text.Located,
	pointers []Pointer,
	origins text.Origins,
	typed TypedFacts,
) ([]Target, bool, graphstore.Uncaused, error)

// WriteDocumentWindows is refsindex.WriteDocumentWindows, for the same reason.
var WriteDocumentWindows func(ctx context.Context, tx pgx.Tx, artifactID, markdown string, blocks []pmdoc.BlockOffset) error
