// Package resultcmd holds the dispatch commands of check results: result record, result retract and
// result list. result record also takes a CI job's result of a spec check with --project, which
// reads no host, session or launcher.
package resultcmd

import "github.com/sjawhar/envoy/internal/dispatchcli"

// Add registers the result commands with the frame.
func Add(r dispatchcli.Registrar) {
	group := r.Group("result", "Record, retract and list check results")
	addResultRecord(r, group)
	addResultRetract(r, group)
}
