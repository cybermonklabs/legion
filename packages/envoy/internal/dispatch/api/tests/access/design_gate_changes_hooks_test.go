//go:build testhooks

package access_test

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func seedHiddenDesignGateChange(t *testing.T, tour *testserver.RouteTour, f *testserver.SightFixture) {
	t.Helper()
	apitest.SeedExec(t, tour.Database, "record a design-gate change of HIDDEN's issue", `insert into design_gate_changes (issue, changed_at) values ($1, $2)`,
		f.Hidden.Issue, time.Date(2026, time.December, 7, 12, 0, 0, 0, time.UTC))
}
