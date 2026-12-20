package cievents

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// TestMain removes the databases the package's tests clone their pools from (storetest.Run), and
// shuts down the NATS server the listener-record comparison shares (testnats.MainRun). It is the
// package's one TestMain.
func TestMain(m *testing.M) {
	os.Exit(storetest.Run(func() int { return testnats.MainRun(m.Run) }))
}
