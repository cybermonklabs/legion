//go:build !race

package docs

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The document service's own write transactions under xidwindowtest's xid rig (INFRA-636, plan test
// T1): settlement's version write, the edit-notice sweep and the task-progress reconciliation run
// no HTTP route, so these tests run them directly under a marked context (xidwindowtest.MarkXid) on
// documents the size of the load harness's large specs, and judge each transaction as the API's
// xid window tests judge a route's.
//
// Two background transactions of the plan's scope have no test here. The block-index backfill's
// owed arms (ReconcileBlockIndex) keep D6 at base on this fixture - their largest gap is about
// 3 ms and their gaps a fraction of their statements, even with hundreds of references - so a
// test of them could not be red now; the tick's window arm, which writes in transactions of its
// own, is judged below. RestoreDecidedWordings does no document work under its xid (only the
// reconciliation of its asks' own references on short questions, planAskReferences), and
// reaching it needs the reworded state an earlier release leaves.
//
// This file and anchor_blocks_xid_window_test.go build without the race detector (`//go:build
// !race`), as the API's and delivery's window tests do. Under it the rig judges no gap
// (xidwindowtest.XidJudgesGaps) and the shape is the same rule in either build, so a race run of
// these tests proved nothing the plain run does not: docs_alone_test (BUILD.bazel) runs them alone
// on its runner, judging shape and gaps both.

// xidDeps is what xidService builds its document service on database from, settling after an
// hour.
func xidDeps(database *store.Store) Deps {
	return Deps{
		Store:    database,
		Events:   events.NewBroker(),
		Identity: headerIdentity(database),
		Origins:  testOrigins,
		Settle:   time.Hour,
	}
}

// settlementTemplateKey names the template the settlement window tests clone (storetest.Filled).
const settlementTemplateKey = "docs settlement fixture"

// settlementSeeded is what settlementTemplate's Fill wrote: the document's id and the size of its
// text. Every clone holds the template's rows, so it is every clone's; storetest makes the
// template inside a sync.Once, which every caller of OpenFilled passes before it reads this.
var settlementSeeded struct {
	artifactID string
	specBytes  int
}
