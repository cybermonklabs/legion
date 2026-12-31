//go:build testhooks

package checks_test

import (
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

// If this test fails because it is brittle, delete it.
func TestTheRepairPassDoesNotOpenARequestWithASecondDefinition(t *testing.T) {
	t.Parallel()
	f := newRepairFixtureFrom(t, "ACME-1", clocktest.New(time.Now()))
	tree := testserver.SeedSpecFormTree(t, f.Handler, f.Database, f.Deps)
	approveTermsMd(t, tree, tree.Root, apitest.TermsMd(apitest.TermLine("session", apitest.SessionDefinition)))
	withdrawn := withdrawnByAnOlderRelease(t, f, tree, secondSession.Document(secondSession.Broken))
	if repair := testserver.RepairNow(t, f); repair.Restored != 0 || repair.LeftResolved != 1 {
		t.Fatalf("repair = %+v, want none restored and 1 left resolved", repair)
	}
	testserver.RequireLeftResolved(t, f.Handler, f.Database, withdrawn.issue, withdrawn.seq, withdrawn.request, strings.Join(secondSession.Lines(1), "\n"), withdrawn.reopener)
}
