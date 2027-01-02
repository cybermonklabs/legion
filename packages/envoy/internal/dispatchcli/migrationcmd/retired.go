package migrationcmd

import (
	"context"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

type retiredCommand struct {
	name   string
	path   string
	method string
	body   string
	rule   string
}

var retiredCommands = []retiredCommand{}

func retiredLine(command retiredCommand, identity dispatchcli.Identity, sessionErr error) string {
	return ""
}

func runRetired(command retiredCommand) dispatchcli.Run {
	return func(ctx context.Context, x dispatchcli.Exec, _ []string) error {
		return clikit.Usage()
	}
}
