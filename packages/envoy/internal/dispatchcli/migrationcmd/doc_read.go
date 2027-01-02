package migrationcmd

import (
	"context"

	"github.com/sjawhar/envoy/clikit"

	"github.com/sjawhar/envoy/internal/dispatchcli"
)

func docReadTarget(x dispatchcli.Exec, args []string) string {
	given := parseOldArgs(args, map[string]string{"issue": "KEY", "project": "PROJECT", "artifact": "SLUG", "ref": "REF", "version": "N", "as-of": "TIME"})
	ref, issue, artifact := given.values["ref"], given.values["issue"], given.values["artifact"]
	if given.bare != "" {
		if issueKeyShape.MatchString(given.bare) {
			issue = given.bare
		} else {
			ref = given.bare
		}
	}
	var target string
	switch {
	case issueKeyShape.MatchString(ref):
		target = ref + "/spec"
	case ref != "":
		target = ref
	case given.values["project"] != "":
		if artifact == "" {
			artifact = "SLUG"
		}
		target = given.values["project"] + "/artifact/" + artifact
	case artifact != "":
		target = issueOf(x, issue) + "/artifact/" + artifact
	default:
		target = issueOf(x, issue) + "/spec"
	}
	return withVersion(target, given.values["version"])
}

func runDocRead(_ context.Context, x dispatchcli.Exec, args []string) error {
	return clikit.Usage()
}
