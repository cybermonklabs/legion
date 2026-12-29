//go:build testhooks

package api

import (
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

// If this test fails because it is brittle, delete it.
func TestTheRepairPassDoesNotOpenARequestWithASecondDefinition(t *testing.T) {
	t.Parallel()
	f := newRepairFixtureFrom(t, "ACME-1", clocktest.New(time.Now()))
	tree := seedSpecFormTree(t, f.handler, f.database, f.deps)
	approveTermsMd(t, tree, tree.root, termsMd(termLine("session", sessionDefinition)))
	withdrawn := withdrawnByAnOlderRelease(t, f, tree, secondSession.document(secondSession.broken))
	if repair := repairNow(t, f); repair.Restored != 0 || repair.LeftResolved != 1 {
		t.Fatalf("repair = %+v, want none restored and 1 left resolved", repair)
	}
	requireLeftResolved(t, f.handler, f.database, withdrawn.issue, withdrawn.seq, withdrawn.request, strings.Join(secondSession.lines(1), "\n"), withdrawn.reopener)
}
