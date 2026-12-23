package headsreads_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/headsreads"
	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

const deliveryPackage = "github.com/sjawhar/envoy/internal/dispatch/delivery"

func TestABreakOfTheHeadsReadsInventoryIsReported(t *testing.T) {
	t.Parallel()
	linttest.RunTestPass(t, analysistest.TestData(), headsreads.Analyzer, deliveryPackage)
}
