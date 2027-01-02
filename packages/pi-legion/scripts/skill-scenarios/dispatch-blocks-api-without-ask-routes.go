package api

import (
	"context"
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/asks/routes"
	"github.com/cybermonklabs/legion/dispatch/internal/docs"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

func skillScenariosAskListState(r *http.Request) (string, error) {
	return routes.ListState(r)
}

func skillScenariosAnchorBlock(ctx context.Context, held skillScenariosHeldDocument, anchor *model.Anchor) (model.AnchorPosition, error) {
	return docs.PositionOf(ctx, held, anchor, "", false)
}
