package corecmd

import (
	"context"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

func runAuthLogin(context.Context, dispatchcli.Exec, []string) error {
	return clikit.Failure(clikit.Problem{Code: "FAILED", Detail: "The auth login command has no executor."})
}
