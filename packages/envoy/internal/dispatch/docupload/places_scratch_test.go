package docupload_test

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
)

func (*engineCodec) Places(ctx context.Context, pieces []doctext.Piece) ([]doctext.Places, error) {
	return doctext.Go().Places(ctx, pieces)
}
