//go:build testhooks

package checks_test

import (
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func newRepairFixtureFrom(t *testing.T, specRoots string, documentClock *clocktest.Fake) testserver.RepairFixture {
	t.Helper()
	return testserver.NewRepairFixtureWith(t, 0, nil, specRoots, documentClock)
}
