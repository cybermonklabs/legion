package main

import (
	"testing"

	"github.com/sjawhar/envoy/testopen"
)

func watchPersonalTokenFile(t *testing.T, path string) personalTokenFileWatch {
	t.Helper()
	return testopen.Watch(t, path)
}
