package testconsumer

import (
	"testing"

	fixture "github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
)

func TestSeed(t *testing.T) { fixture.Seed(func(string) {}) }
