//go:build testhooks

package workflow_test

import "testing"

// TestOnlyTheIssueDaemonPublishesAnOutsideReview proves, on the production router over one
// database, that a team of another project takes three reviews of an issue that stays in its own
// project, that their three signed pass reports, each with its own handoff and the assigned pull
// request, alone make no attestation, and that on the v1 positional, v2 positional and v2 named
// routes, each for its own review, the reviewing project's daemon, a person naming the issue daemon
// and an unrelated project's daemon are refused and change no stored attestation, while the issue
// daemon publishes each review once with its step, place, attempt, revision, verdict and the handoff
// of its signed report, and stores the pull request that report names only on the named route. A
// retry under the original key answers the same record and stores nothing more, and the retired v1
// named route answers 410 API_V1_ENDED on the router that took the v1 positional write.
func TestOnlyTheIssueDaemonPublishesAnOutsideReview(t *testing.T) {
	t.Parallel()
	newOutsideReview(t).walk(t)
}
