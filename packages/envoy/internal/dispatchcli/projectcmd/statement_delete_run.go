package projectcmd

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatchcli"
)

func runStatementDelete(ctx context.Context, x dispatchcli.Exec, args []string) error {
	return runNodeLeaf(ctx, x, nodeLeaf{kind: requirementNode, act: deleteNode}, args)
}
