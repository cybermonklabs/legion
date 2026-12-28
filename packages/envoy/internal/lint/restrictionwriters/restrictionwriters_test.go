package restrictionwriters_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/restrictionwriters"
)

func TestAWriteThatHidesRowsAsksWhetherRowSecurityIsOn(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), restrictionwriters.Analyzer,
		"github.com/sjawhar/envoy/cmd/dispatch-seed",
		"github.com/sjawhar/envoy/internal/dispatch/access",
		"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed")
}
