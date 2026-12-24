package main

import (
	"log"
	"testing"
)

// A test that captures the default logger must give the log package its output and flags back
// when it ends: slog.SetDefault points log's output at the capturing handler and clears its
// flags, and setting the previous slog default back undoes neither, so a later test that reads
// the listener's log lines, as TestWebhookRatesCountsTheListenersOwnLineOfEachDelivery does,
// would find them in the finished buffer with no time (internal/logtest).
//
//nolint:paralleltest // it runs tests that swap the process's default logger, and reads the log package's process-wide output and flags.
func TestTheStandInTestsGiveTheLogPackageItsOutputBack(t *testing.T) {
	for _, test := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"TestStubChatPlaysASampledRun", TestStubChatPlaysASampledRun},
		{"TestStubLegionFeedsDispatchsOwnLegionIntake", TestStubLegionFeedsDispatchsOwnLegionIntake},
		{"TestStubMergeWindowReadsTheWorkersOwnLines", TestStubMergeWindowReadsTheWorkersOwnLines},
	} {
		output, flags := log.Writer(), log.Flags()
		t.Run(test.name, test.run)
		if log.Writer() != output || log.Flags() != flags {
			t.Errorf("after %s ended, log writes to %T with flags %d; want %T with flags %d", test.name, log.Writer(), log.Flags(), output, flags)
		}
	}
}
