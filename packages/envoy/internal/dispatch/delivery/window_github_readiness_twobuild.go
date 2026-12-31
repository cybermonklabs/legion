//go:build twobuild

package delivery

import "context"

// ReadGitHubReadinessForTwoBuilds makes one complete readiness read of r's readiness
// repositories, as the census does (sweepGitHubReadiness), with no lease. A two-build scenario runs
// it to store GitHub facts as this build stores them, in the test's own process, beside a server of
// the release before that stores none.
func (r *WindowReconcile) ReadGitHubReadinessForTwoBuilds(ctx context.Context) error {
	return r.sweepGitHubReadiness(ctx)
}
