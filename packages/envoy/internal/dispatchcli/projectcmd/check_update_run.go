package projectcmd

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatchcli"
)

func runCheckUpdate(ctx context.Context, x dispatchcli.Exec, args []string) error {
	return runNodeLeaf(ctx, x, nodeLeaf{kind: checkNode, act: updateNode}, args)
}
