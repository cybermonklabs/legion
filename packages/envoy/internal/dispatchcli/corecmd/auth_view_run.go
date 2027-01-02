package corecmd

import (
	"context"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

func runAuthView(context.Context, dispatchcli.Exec, []string) error {
	return clikit.Failure(clikit.Problem{Code: "FAILED", Detail: "The auth view command has no executor."})
}
