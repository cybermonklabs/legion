package main

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func main() {
	testing.Init()
	os.Exit(storetest.Run(func() int { return 0 }))
}
