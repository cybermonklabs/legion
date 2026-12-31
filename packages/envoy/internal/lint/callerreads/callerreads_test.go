package callerreads

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
)

var (
	testAllowed = []Entry{
		{Function: "server.optionalActor", CalledBy: []string{"server.gateCaller"}, Reads: []string{"resolvedCallerKey"}, Reason: "the resolution itself"},
		{Function: "server.signInLogin", CalledBy: []string{"server.optionalActor", "server.wrappedLogin", "server.vouchedLogin"}, Reads: []string{"Deps.Identity"}, Reason: "reads the sign-in through the identity resolver"},
		{Function: "server.gateCaller", CalledBy: []string{"server.mount"}, Reason: "the caller gate"},
		{Function: "server.wrappedLogin", CalledBy: []string{"server.gateCaller"}, Reason: "a part of the gate that reads the sign-in"},
		{Function: "server.principalOf", CalledBy: []string{"server.gateCaller"}, Reads: []string{"Deps.Identity"}, Reason: "the one read of the principal"},
		{Function: "server.goingGrantOf", CalledBy: []string{"refusesRunGrant", "server.keepGoingReview"}, Reads: []string{"Deps.Identity"}, Reason: "the run grant's decision, which the gate calls"},
		{Function: "server.keepGoingReview", CalledBy: []string{"refusesRunGrant"}, Reason: "checks the stored grant through its permitted reader"},
	}
	testExempt = []Entry{
		{Function: "server.mount", Reason: "mounts the gate"},
		{Function: "refusesRunGrant", Reason: "a gate helper whose one read is the grant's decision"},
	}
	testDecisions = []Entry{
		{Function: "decidesTheRule", CalledBy: []string{"server.gateCaller"}, Reason: "callerMadeUp (a made-up rule)"},
	}
)

// If this test fails because it is brittle, delete it.
func TestACallerReadBehindTheGateIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), newAnalyzer(testAllowed, testExempt, testDecisions), apiPackage)
}
