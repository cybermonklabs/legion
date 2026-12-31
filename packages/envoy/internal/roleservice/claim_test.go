package roleservice_test

import (
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestNothingIsDecidedOnARecordThatCannotBeDecoded(t *testing.T) {
	s := plainScene(t)
	put(t, &s.world.Leases, "ACME.reviewer", "{}")
	got := s.claim(agent(sessionA), native.RoleClaimModeHard, "")
	if left := string(record(t, &s.world.Leases, "ACME.reviewer").Value); got.Result != native.RoleClaimResultUnavailable || left != "{}" {
		t.Errorf("a claim beside a lease that cannot be decoded = %+v, and leaves %s", got, left)
	}
}
