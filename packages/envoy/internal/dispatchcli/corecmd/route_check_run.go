package corecmd

import (
	"context"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

func runRouteCheck(context.Context, dispatchcli.Exec, func() []tools.Declaration) error {
	return clikit.Failure(clikit.Problem{Code: "FAILED", Detail: "The route check command has no executor."})
}
