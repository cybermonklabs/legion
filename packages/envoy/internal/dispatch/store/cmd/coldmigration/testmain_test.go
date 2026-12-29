package main

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
	pgmigrate.DefaultDeadlineForTest(testwait.MainGiveUpAt())
	os.Exit(testwait.Run(m))
}
