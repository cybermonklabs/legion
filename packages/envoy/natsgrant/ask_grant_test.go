package natsgrant_test

import (
	"testing"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/natsgrant"
)

// Dispatch's user may put the contract's read request of a head into the CI store: the put
// kvask.Ask makes, of cievidence.AskKey in cievidence.BucketName, which Dispatch's backfill of old
// heads sends under Dispatch's grant, and which intake's processor lists at step S3 with no change
// to the sender. Dispatch keeps its write of the whole bucket, so this holds the put alone; the
// grant narrowed to kvask.Ask's three calls belongs to the change that narrows Dispatch's grant.
func TestDispatchsGrantMayAskARead(t *testing.T) {
	head := cievidence.Head{Owner: "o", Repo: "r", SHA: "sha"}
	subject := "$KV." + cievidence.BucketName + "." + cievidence.AskKey(head)
	if subject != "$KV.envoy_ci_state.ci.ask.o.r.sha" {
		t.Fatalf("the read request's put is on %s, want $KV.envoy_ci_state.ci.ask.o.r.sha", subject)
	}
	if !publishes(natsgrant.Dispatch("m"), subject) {
		t.Fatalf("Dispatch's grant refuses the put of a read request on %s", subject)
	}
}
