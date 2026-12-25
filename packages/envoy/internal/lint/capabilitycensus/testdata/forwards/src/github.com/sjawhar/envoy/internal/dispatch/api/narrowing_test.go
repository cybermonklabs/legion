package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/indexer"
	"github.com/sjawhar/envoy/internal/dispatch/indexertest"
)

// A test's Stepper, of a package only this test file imports.
var _ indexer.Stepper = indexertest.Stepper{}
