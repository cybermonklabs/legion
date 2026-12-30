package app_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	storetest.SetDefaultDecorators(asof.Decorate)
	os.Exit(cmdtest.Run(func() int {
		return storetest.RunProcesses(1, 1, func(int) int { return mergewindowtest.Main(m) }, true)
	}))
}
