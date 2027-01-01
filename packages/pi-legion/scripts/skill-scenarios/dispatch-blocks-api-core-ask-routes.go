package api

import (
	"context"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func skillScenariosAskListState(r *http.Request) (string, error) {
	return core.ParseAskListState(r)
}

func skillScenariosAnchorBlock(ctx context.Context, held skillScenariosHeldDocument, anchor *model.Anchor) (model.AnchorPosition, error) {
	return (&core.Server{Deps: core.Deps{Docs: held}}).AnchorBlock(ctx, anchor)
}
