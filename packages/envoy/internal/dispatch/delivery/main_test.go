package delivery_test

import (
	"flag"
	"os"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// TestMain sets the package's default -parallel (deliveryTestParallelism), and removes the NATS
// server the package's tests share (testnats.Main), the databases their pools are cloned on
// (storetest.Run) and the origin each merge-window harness copies (mergewindowtest.Run). It is in
// the external test package because mergewindowtest imports this one.
func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(delivery.TestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	os.Exit(storetest.Run(func() int { return mergewindowtest.Run(func() int { return testnats.Main(m) }) }))
}
