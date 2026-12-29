//go:build testhooks

package issues_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestAListsOwnFileHoldsTheRowsOfFrozenRoutesAlone(t *testing.T) {
	t.Parallel()
	testserver.RequireFrozenRows(t, "issueKeyPathAnswers", apitest.OwnKeys("issueKeyPathAnswers")...)
	built := func(added func() []issueKeyRow) []issueKeyRow { return added() }
	for _, row := range apitest.BeforeModules(issueKeyPathRows(), issueKeyPathRowsByModule, built) {
		testserver.RequireFrozenRows(t, "issueKeyPathRows", row.route)
	}
	for _, row := range apitest.BeforeModules(issueKeyBodyRows(), issueKeyBodyRowsByModule, built) {
		testserver.RequireFrozenRows(t, "issueKeyBodyRows", row.route)
	}
}
