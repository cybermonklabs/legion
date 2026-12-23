package redeliver_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/githubtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	githubtest.WarmKey()
	os.Exit(storetest.Run(func() int { return testnats.Main(m) }))
}
