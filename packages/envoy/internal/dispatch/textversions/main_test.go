package textversions

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.MainEager(m, kindsTemplate, sweepTemplate, sizeTemplate, sweptSizeTemplate,
		issuesTemplate, filledIssuesTemplate, staleTemplate, keptRoundTemplate))
}
