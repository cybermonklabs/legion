package ownerlocks_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/ownerlocks"
)

// If this test fails because it is brittle, delete it.
func TestARefusedLockOfAnOwnerRowIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), ownerlocks.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/docs",
		"github.com/sjawhar/envoy/internal/dispatch/events",
		"github.com/sjawhar/envoy/internal/dispatch/otherstore",
		"github.com/sjawhar/envoy/internal/dispatch/store",
		"github.com/sjawhar/envoy/internal/lint/lockrule",
		"github.com/sjawhar/envoy/internal/linter")
}
