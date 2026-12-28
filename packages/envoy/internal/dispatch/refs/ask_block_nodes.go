package refs

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareNodeKind("ask_block", resolvedKind(loadAskBlockNodes).withAccess(itemBlockSourceReadable(ItemAsk)).withCountTest(referencedByItemBlockTest(ItemAsk)))

func loadAskBlockNodes(ctx context.Context, q store.Queryer, who model.Actor, kind string, _ bool, scopes nodeScopes, ids []string, nodes map[[2]string]resolvedNode) error {
	return loadItemBlockNodes(ctx, q, who, ItemAsk, kind, scopes, ids, nodes)
}
