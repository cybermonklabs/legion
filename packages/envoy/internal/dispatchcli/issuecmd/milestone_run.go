package issuecmd

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/dispatchcli"
)

var errMilestoneNotBuilt = errors.New("dispatch milestone is not built yet")

func runMilestoneList(context.Context, dispatchcli.Exec, []string) error { return errMilestoneNotBuilt }

func runMilestoneSet(context.Context, dispatchcli.Exec, []string) error { return errMilestoneNotBuilt }

func runMilestoneClose(context.Context, dispatchcli.Exec, []string) error {
	return errMilestoneNotBuilt
}

func runMilestoneReopen(context.Context, dispatchcli.Exec, []string) error {
	return errMilestoneNotBuilt
}

func runMilestoneUpdate(context.Context, dispatchcli.Exec, []string) error {
	return errMilestoneNotBuilt
}

func runMilestoneDelete(context.Context, dispatchcli.Exec, []string) error {
	return errMilestoneNotBuilt
}
