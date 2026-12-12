package main

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestTheRigsInterestRecordsHoldBothOwnTopics(t *testing.T) {
	t.Parallel()
	set := recordSet{name: "example", count: 2, variant: 1}
	for index := range set.count {
		record := interestRecord(set, index, 123, "example-role")
		want := append(topics(index, "example-role"), contracts.TopicForms(contracts.LegacyAgentSubject(record.SessionID))...)
		slices.Sort(want)
		got := slices.Sorted(slices.Values(record.Topics))
		if !slices.Equal(got, want) {
			t.Errorf("session %s topics = %q, want %q", record.SessionID, got, want)
		}
	}
}
