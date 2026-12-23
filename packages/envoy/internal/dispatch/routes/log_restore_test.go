package routes

import (
	"log"
	"testing"
)

//nolint:paralleltest // it reads the log package's process-wide output and flags, and runs two tests that replace the process's default logger (logtest.SetDefault).
func TestAssetTestsGiveTheLogPackageItsOutputBack(t *testing.T) {
	for _, test := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"TestStaticHandlerRetainedAssets", TestStaticHandlerRetainedAssets},
		{"TestStaticHandlerWritesNoResponseWhenTheClientCancelsWhileTheStoreReads", TestStaticHandlerWritesNoResponseWhenTheClientCancelsWhileTheStoreReads},
	} {
		output, flags := log.Writer(), log.Flags()
		t.Run(test.name, test.run)
		if log.Writer() != output || log.Flags() != flags {
			t.Errorf("after %s ended, log writes to %T with flags %d; want %T with flags %d", test.name, log.Writer(), log.Flags(), output, flags)
		}
	}
}
