//go:build natslive

package main

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

const asDriver = "DRIVER_UNDER_TEST"

func TestMain(m *testing.M) {
	if os.Getenv(asDriver) != "" {
		main()
	}
	os.Exit(testwait.Run(m))
}
