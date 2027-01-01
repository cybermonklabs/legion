package main

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/testopen"
)

func watchPersonalTokenFile(t *testing.T, path string) personalTokenFileWatch {
	t.Helper()
	return testopen.Watch(t, path)
}
