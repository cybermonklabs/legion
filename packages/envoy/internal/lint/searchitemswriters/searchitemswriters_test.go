package searchitemswriters

import (
	"fmt"
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

const (
	serverPackage = "github.com/sjawhar/envoy/cmd/server"
	apiPackage    = "github.com/sjawhar/envoy/internal/dispatch/api"
)

// census is the testdata's: the store's two writers, and the search's drain as the one stop.
var census = Census{
	Writers: Writers,
	Stops:   []Stop{{Function{"internal/dispatch/api/api.go", "server.drainSearchItemsBeforeSearch"}, "the worker's batch, run only where no worker runs"}},
}

// The lock is held in the pass of each package, at the // want rows of store's and api's files: a
// write before the lock, a write with none across lines in capitals, an unexported writer whose
// one caller takes no lock, an exported writer whose caller takes the lock, an unexported writer
// handed to a call as a value under the lock, a copy, a function literal a package-level
// declaration holds, and a write under a constant of the lock's name and statement in api are
// reported; so is a write after a call of a helper that takes no lock, that takes it on a branch,
// that can answer before it takes it, that takes another lock through ExecLockWait or that runs
// the lock's SQL spelled out, and a write before a call of the store's lockSearchItems. The
// worker's batch, which takes the lock through lockSearchItems, the fill's batch, which takes it in
// a function literal, the upsert both call under the lock, an unexported writer whose one caller
// takes the lock first, a write after a helper that takes the lock in its one result or as a
// statement of its own, each writer the routes reach, which takes the lock itself, a read of
// search_items, writes of its queue, its fill's record and the word counts, and a write in a test
// file are not.
//
// The routes are held in the root, cmd/server, at the writes' own lines: a route that reaches a
// write through a call, a goroutine it starts, a writer it hands a call and an interface whose
// method writes, and one that reaches a copy, are reported, with the chain of calls; the search,
// which reaches the worker's batch past the census's stop, and a route that reads search_items and
// writes other tables, are not.
func TestAWriteOutsideTheLockOrOnARoutesPathIsReported(t *testing.T) {
	t.Parallel()
	reaches := func(line int, fn, route, chain string) string {
		return fmt.Sprintf("cmd/server: internal/dispatch/store/search_items.go:%d: searchitemswriters: %s writes search_items, and the route %s reaches it (%s). Every writer of search_items takes the search items lock",
			line, fn, route, chain)
	}
	linttest.Expect(t, linttest.Reported(t, analysistest.TestData(), newAnalyzer(census), linttest.Elsewhere, serverPackage, apiPackage, storePackage),
		reaches(60, "store.Store.Relabel", "POST /api/v1/issues/{key}/move", "api.server.moveIssue -> store.Store.Relabel"),
		reaches(66, "store.Store.Refill", "POST /api/v1/refill", "api.server.refill -> store.Store.Refill"),
		reaches(72, "store.Store.Clear", "PATCH /api/v1/items/{id}", "api.server.editItem -> store.Store.Clear"),
		reaches(78, "store.Store.Rewrite", "PATCH /api/v1/items/{id}", "api.server.editItem -> store.Store.Rewrite"),
		reaches(84, "store.Store.CopyItems", "POST /api/v1/import", "api.server.importItems -> store.Store.CopyItems"),
	)
}

// A census gone stale is reported: in store's pass, the lock's constant gone and the two writers
// Writers names, one gone and one that writes search_items no more, at the package clause and at
// the declaration; in the root, a stop whose function is gone, at api's clause, one no route
// reaches, and one past which no write of search_items lies, each at its declaration.
func TestAStaleEntryOfACensusIsReported(t *testing.T) {
	t.Parallel()
	stale := Census{
		Writers: Writers,
		Stops: []Stop{
			{Function{"internal/dispatch/api/api.go", "server.gone"}, "a stop whose function is gone"},
			{Function{"internal/dispatch/api/api.go", "server.unreached"}, "a stop no route reaches"},
			{Function{"internal/dispatch/api/api.go", "server.drainsNothing"}, "a stop past which no write lies"},
		},
	}
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "stale"), newAnalyzer(stale), linttest.Elsewhere, serverPackage, storePackage),
		"cmd/server: internal/dispatch/api/api.go:39: searchitemswriters: searchitemswriters.Stops names api.server.drainsNothing, past which the rule sees no write of search_items",
		"cmd/server: internal/dispatch/api/api.go:3: searchitemswriters: the rule finds no function api.server.gone, which searchitemswriters.Stops names as a stop of the route walk",
		"cmd/server: internal/dispatch/api/api.go:44: searchitemswriters: searchitemswriters.Stops names api.server.unreached, which no route's handler reaches any more",
	)
}

func TestLockExemptionKeepsRoutesOtherWritersAndCensusChecks(t *testing.T) {
	t.Parallel()
	const file = "internal/dispatch/store/offline.go"
	offline := Census{
		Writers: []Function{{file, "OfflineCopy"}, {file, "OtherWrite"}, {file, "NoWrite"}},
		LockExemptions: []LockExemption{
			{Function{file, "OfflineCopy"}, "the offline copy writes without a serving process"},
			{Function{file, "NoWrite"}, "a former writer"},
			{Function{file, "Gone"}, "a removed writer"},
			{Function{"internal/dispatch/store/moved.go", "OtherWrite"}, "a writer named in the wrong file"},
		},
	}
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "offline"), newAnalyzer(offline), linttest.Elsewhere, serverPackage, storePackage),
		"cmd/server: internal/dispatch/store/offline.go:12: searchitemswriters: store.OfflineCopy writes search_items, and the route POST /api/v1/offline-copy reaches it (api.server.copy -> store.OfflineCopy). Every writer of search_items takes the search items lock",
	)
}
