package eventinsert_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/eventinsert"
)

// An insert of a row of events outside the two writers is reported: in a constant (the plant), in
// any case and whitespace, built from a constant, from another package's variable, ending at the
// table's name, and around a call whose literals fill the gap. Each writer's one insert, a test
// file's, another table's, one into a table that events. qualifies (the ClickHouse event store's)
// and a read are not.
func TestAnInsertOutsideTheBrokerIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), eventinsert.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/events",
		"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest",
		"github.com/sjawhar/envoy/internal/dispatch/model")
}
