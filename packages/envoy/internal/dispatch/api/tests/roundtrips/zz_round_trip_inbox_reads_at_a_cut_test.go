//go:build testhooks

package roundtrips_test

import (
	"testing"
)

// TestTheInboxReadsSendAFixedNumberOfStatementsAtACut and the two cases after it sit in this file,
// the last of the package's test files, so that they come last in the test binary's list. api_test
// deals its tests to shards by their place in that list (rules_go's testsInShard), and the
// round-trip cases it skips still hold places, so round-trip cases added before its tests would
// move each later test to another shard.
//
//nolint:paralleltest // the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheInboxReadsSendAFixedNumberOfStatementsAtACut(t *testing.T) {
	testRoundTripReads(t, true, roundTripInboxGroup)
}

//nolint:paralleltest // the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheAssignedInboxReadsSendAFixedNumberOfStatementsAtACut(t *testing.T) {
	testRoundTripReads(t, true, roundTripAssignedInboxGroup)
}

//nolint:paralleltest // the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheProjectInboxReadsSendAFixedNumberOfStatementsAtACut(t *testing.T) {
	testRoundTripReads(t, true, roundTripProjectInboxGroup)
}
