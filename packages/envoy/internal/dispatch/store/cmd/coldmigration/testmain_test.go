package main

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
	pgmigrate.DefaultDeadlineForTest(clock.DeadlineAt(testwait.MainGiveUpAt()))
	os.Exit(testwait.Run(m))
}
