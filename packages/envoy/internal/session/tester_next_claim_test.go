//go:build testhooks

package session

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTesterAnExpiryWriteBetweenALateClaimsLooksLeavesTheRecordItsTopics(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		expiry bool
	}{{"control: nothing between the looks", false}, {"an expiry write between the looks", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newStopScopeRig(t)
			s.testerRegisters(t, "admission-a", "PRIV")
			late := s.claimsLive(t, "INFRA")
			looks := 0
			live := func(ctx context.Context) (SessionEntry, bool, error) {
				if looks++; looks == 2 && row.expiry {
					if err := s.known.UpdateExpiry(ctx, stopScopeSession, func(record *KnownSession, _ uint64) error {
						record.Expiry = &KnownExpiry{StreamID: "stream-a", Owed: []ExpiryCandidate{{StreamID: "stream-a", Sequence: 57}}}
						return nil
					}); err != nil {
						t.Errorf("write the record's expiry: %v", err)
					}
				}
				entry, found, err := s.r.StoredByWriter(ctx, stopScopeSession)
				if looks == 1 {
					newer := SessionEntry{MachineID: "edge-a", Title: testerJoinTitle, Projects: []string{"PRIV"}, BrokerToken: true, AdmissionToken: "admission-b"}
					if _, _, putErr := s.r.PutWithin(ctx, stopScopeSession, newer, nil); putErr != nil {
						t.Errorf("store the entry of a registration that finds its record right: %v", putErr)
					}
				}
				return entry, found, err
			}
			if err := s.known.RecordClaimScopeWithin(testwait.Context(t), stopScopeSession, TokenProjects{Named: []string{"INFRA"}}, late, live, nil); err != nil {
				t.Fatalf("write the late claim's scope on the known-session record: %v", err)
			}
			if looks < 3 {
				t.Fatalf("UNKNOWN: the late claim looked at the entry %d times, want a second look and its write", looks)
			}
			s.requireScope(t, "PRIV")
			s.testerRequireFields(t, true)
		})
	}
}
