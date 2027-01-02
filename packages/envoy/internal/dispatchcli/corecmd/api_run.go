package corecmd

import (
	"context"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

func runAPI(context.Context, dispatchcli.Exec, []string) error {
	return clikit.Failure(clikit.Problem{Code: "FAILED", Detail: "The API command has no executor."})
}
