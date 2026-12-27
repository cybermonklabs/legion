package delivery_test

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
)

const deliveryTestParallelism = 4

const lazyTemplatesEnv = "DISPATCH_TEST_LAZY_TEMPLATES"

func TestMain(m *testing.M) {
	lazy, set := os.LookupEnv(lazyTemplatesEnv)
	if set && lazy != "1" {
		fmt.Fprintf(os.Stderr, "%s=%q is invalid; set 1 or leave it unset\n", lazyTemplatesEnv, lazy)
		os.Exit(1)
	}
	if err := flag.Set("test.parallel", strconv.Itoa(deliveryTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	os.Exit(mergewindowtest.Run(func() int {
		return storetest.RunProcesses(0, 0, func(int) int { return testnats.Main(m) }, !set)
	}))
}

