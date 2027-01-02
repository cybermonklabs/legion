package migrationcmd

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatchcli"
)

func handoffReadTarget(x dispatchcli.Exec, args []string) string {
	given := parseOldArgs(args, map[string]string{"issue": "KEY", "phase": "PHASE", "version": "N"})
	issue, phase := given.values["issue"], given.values["phase"]
	if issueKeyShape.MatchString(given.bare) {
		issue = given.bare
	}
	if phase == "" {
		phase = "PHASE"
	}
	return withVersion(issueOf(x, issue)+"/handoff/"+phase, given.values["version"])
}

func runHandoffRead(_ context.Context, x dispatchcli.Exec, args []string) error {
	return oldRefusal("handoff-read", handoffReadTarget(x, args))
}
