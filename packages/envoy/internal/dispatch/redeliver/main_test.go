package redeliver_test

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	githubtest.WarmKey()
	os.Exit(storetest.Run(func() int { return testnats.Main(m) }))
}
