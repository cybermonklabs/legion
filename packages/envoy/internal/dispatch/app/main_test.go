package app_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
	api.PanicOnMisnamedAbsentForTest()
	storetest.SetDefaultParallel()
	storetest.SetDefaultDecorators(asof.Decorate)
	os.Exit(cmdtest.Run(func() int {
		return storetest.RunProcesses(1, 1, func(int) int {
			return mergewindowtest.Run(func() int {
				return testnats.MainRun(func() int { return testwait.Run(m) })
			})
		}, true)
	}))
}
