package app_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/testlimits"
)

// processesAtOnce is how many Dispatch processes the tests of this binary may run at one time.
var processesAtOnce int

func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	storetest.SetDefaultDecorators(asof.Decorate)
	os.Exit(cmdtest.Run(func() int {
		return storetest.RunProcesses(testlimits.MaxProcessesAtOnce, 1, func(processes int) int {
			processesAtOnce = processes
			return mergewindowtest.Main(m)
		}, true)
	}))
}
