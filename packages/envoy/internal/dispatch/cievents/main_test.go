package cievents

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestMain(m *testing.M) {
	os.Exit(storetest.Run(func() int { return testnats.Main(m) }))
}
