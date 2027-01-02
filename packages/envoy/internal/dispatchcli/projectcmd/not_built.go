package projectcmd

import (
	"context"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

func notBuilt(context.Context, dispatchcli.Exec, []string) error {
	return clikit.Failure(clikit.Problem{Code: "NOT_BUILT", Title: "This leaf is not built yet", Applied: clikit.AppliedNo})
}
