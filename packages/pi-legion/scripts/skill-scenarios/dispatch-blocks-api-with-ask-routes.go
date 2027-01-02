package api

import (
	"context"
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

func skillScenariosAskListState(r *http.Request) (string, error) {
	return parseAskListState(r)
}

func skillScenariosAnchorBlock(ctx context.Context, held skillScenariosHeldDocument, anchor *model.Anchor) (model.AnchorPosition, error) {
	return (&server{deps: Deps{Docs: held}}).anchorBlock(ctx, anchor)
}
