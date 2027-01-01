package cireconcile

import (
	"reflect"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/internal/contracts"
)

func stoppedProofHarness(t *testing.T, ttlOld bool) (*harness, *nats.Subscription, *nats.Subscription, contracts.CIVerifyRequest, cirecord.State) {
	t.Helper()
	h, settlements, writes := runningSuiteHarness(t)
	h.github.setPull(gitHubRepository, 7, "closed", headSHA)
	request := h.waitForRequest(0)
	if ttlOld {
		h.makeProofTTLOld()
	}
	h.verifyPass()
	stopped := h.requireProofStop(request)
	h.requireProofRequestGone(request)
	h.noSettlement(settlements, "after the closed head's real retirement")
	return h, settlements, writes, request, stopped
}

func TestARetiredHeadWithoutTakeUpDoesNotRetry(t *testing.T) {
	t.Parallel()
	for _, ttlOld := range []bool{false, true} {
		name := "recent observation"
		if ttlOld {
			name = "TTL-old stop"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, settlements, writes, _, stopped := stoppedProofHarness(t, ttlOld)
			h.github.setPull(gitHubRepository, 7, "open", headSHA)
			h.github.setCheckSuites(gitHubRepository, headSHA)
			h.advanceSummaryTo(h.ciClock.Now().Add(31 * time.Minute))
			h.noSettlement(settlements, "without take-up of a current but retired head")
			if after, _, _ := h.record(); !reflect.DeepEqual(after, stopped) || stopped.VerifyRetryAt != 0 {
				t.Fatalf("a retirement restarted without a take-up: before %+v, after %+v", stopped, after)
			}
			h.requireProofReads(1, 1)
			if got := h.verifyRequestWrites(writes); got != 1 {
				t.Fatalf("request puts = %d, want the retired episode alone", got)
			}
			h.requireNoProofErrors()
		})
	}
}
