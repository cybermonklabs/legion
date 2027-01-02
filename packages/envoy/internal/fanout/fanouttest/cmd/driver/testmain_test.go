//go:build natslive

package main

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/internal/testkit/cmdtest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

const asDriver = "DRIVER_UNDER_TEST"

func TestMain(m *testing.M) {
	if os.Getenv(asDriver) != "" {
		main()
	}
	os.Exit(cmdtest.Run(func() int { return testwait.Run(m) }))
}
