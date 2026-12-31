package documents

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func registerBacklinkExcerpts(ctx context.Context, rows []displaymodel.ReferencedByWithTree, trees bool) {
	texttrees.ShapeBuilt(ctx, trees, func(reader *texttrees.Reader) {
		for index := range rows {
			reader.TextIn(texttrees.ModeOfKind(rows[index].Kind), &rows[index].ExcerptTree, rows[index].Excerpt)
		}
	})
}
