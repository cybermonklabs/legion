package delivery_test

import (
	"flag"
	"os"
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

const deliveryTestParallelism = 4

func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(deliveryTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	os.Exit(storetest.Run(func() int { return mergewindowtest.Run(func() int { return testnats.Main(m) }) }))
}
