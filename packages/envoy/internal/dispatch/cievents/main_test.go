package cievents

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

// TestMain runs the package's tests through testwait.Run, removes the databases they clone their
// pools from (storetest.Run), and shuts down the NATS server the listener-record comparison shares
// (testnats.Main). It is the package's one TestMain.
func TestMain(m *testing.M) {
	os.Exit(storetest.Run(func() int { return testnats.Main(m) }))
}
