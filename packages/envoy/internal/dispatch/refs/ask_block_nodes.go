package refs

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func loadAskBlockNodes(ctx context.Context, q Queryer, who model.Actor, kind string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
	return loadItemBlockNodes(ctx, q, who, ItemAsk, kind, ids, nodes)
}
