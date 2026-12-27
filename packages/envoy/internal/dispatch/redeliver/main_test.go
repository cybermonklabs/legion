package redeliver_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	githubtest.WarmKey()
	os.Exit(storetest.Main(m))
}
