//go:build testhooks

package api

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The xid fixture: the load harness's large spec with twenty open anchors on it, behind a traced
// pool. The window tests (xid_window_test.go, a plain-build file) measure on it, and so does the
// write-phase batch test (write_batch_test.go), which the race build runs too, so the fixture
// lives in a file both builds compile.

// xidProject is the fixture's project key.
const xidProject = "XID"

// xidAnchoredComments and xidAnchoredAsks are the fixture's open anchors: twenty, as on the
// harness's large specs once their comments have accumulated.
const (
	xidAnchoredComments = 12
	xidAnchoredAsks     = 8
)

// xidFixtureSettlesNothing is the settle delay of a fixture that settles nothing during its test,
// newXidFixture's default: a delay past every -timeout this package runs under, so no settlement
// of the seeding runs during a test. An hour is not past them: the race targets run the package
// under a 70-minute deadline (deadline = 4200 in BUILD.bazel, which sets Go's timeout), where a
// settlement armed an hour out in the binary's first 9.5 minutes fires before the binary's
// deadline, and docs.Service.IdleForTest, which counts a settlement armed to fire before that
// deadline as work, would hold the quiet wait until it fired.
const xidFixtureSettlesNothing = 24 * time.Hour

// xidFixtureKey is the key of the template seedXidTemplate seeds for spec under seeding, the
// options its writes read (storetest.Filled): a hash of the spec, which fixture C's transport ask
// block changes; the settle delay, which decides whether the seed's settlements run (twenty
// milliseconds) or stay owed (xidFixtureSettlesNothing); and the parent-status rule, under which
// the issue is created. The other options a caller passes are its row's server's alone, which no
// write of the seed reads: the tracer; persistence, the document store, which stores and loads as
// the default store does until TestXidWindowDocumentRebuild makes it fail one load after the
// fixture is built (invalidLoadOnceStore); and envoyURL, the listener, which none of the seed's
// writes calls, since none mentions a session and the issue has no route.
func xidFixtureKey(spec string, seeding testServerOptions) string {
	sum := sha256.Sum256([]byte(spec))
	return fmt.Sprintf("api xid fixture: spec %x, settle %s, parent status projects %q", sum[:8], seeding.settle, seeding.parentStatusRuleProjects)
}

// xidSeed is what a template's seed wrote that the steps on a fixture address: the issue, its
// spec, the anchored comments and asks on it, and spare cells none of them quotes.
type xidSeed struct {
	issueKey, specID string
	comments, asks   []string
	spare            []string
}

// xidSeeds is the seed of each template newXidFixture clones, by the template's key
// (xidFixtureKey): written once per test binary by the template's Fill (seedXidTemplate), as
// readCorpusBuilt is for the priorities corpus, and read by every fixture cloned from it, which
// storetest.OpenFilled hands over only after that Fill has returned. The lock keeps the map whole
// while one template's Fill writes it and another fixture reads it.
var xidSeeds = struct {
	sync.Mutex
	byKey map[string]xidSeed
}{byKey: map[string]xidSeed{}}

// xidSeedOf is the seed of the template of key.
func xidSeedOf(t *testing.T, key string) xidSeed {
	t.Helper()
	xidSeeds.Lock()
	defer xidSeeds.Unlock()
	seed, seeded := xidSeeds.byKey[key]
	if !seeded {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): template %q was cloned, but no seed of this test binary wrote it", key)
	}
	return seed
}

// seedXidTemplate writes the fixture's issue and its twenty anchors into database, the template of
// key, through the API of a server of its own, as the harness's seed writes them, and keeps the
// seed in xidSeeds. The server runs on seeding, the options its writes read, with no tracer. It
// then waits for the work those writes left running (awaitQuietDatabase), each settlement too where
// the fixture settles in twenty milliseconds, so the template holds the settled spec and the block
// ask its settlement opens; under xidFixtureSettlesNothing the spec's settlement stays owed, as on a
// server that seeded the fixture for its own test. The server stops before seedXidTemplate returns,
// so no session of its holds the template once Fill has returned (newStoppableTestServer). Its
// document service's Shutdown settles each document it holds that owes a settlement, so the seed
// first lets go of the spec's room (docs.Service.Evict), which stops the armed settlement, and
// fails where the stop changed what the template owes.
func seedXidTemplate(t *testing.T, key string, database *store.Store, seeding testServerOptions, spec string, quotes []string) {
	t.Helper()
	started := time.Now()
	seeding.store = database
	handler, deps, _, stop := newStoppableTestServer(t, seeding)
	defer stop()
	issue := createInteractionIssue(t, handler, xidProject, "Large spec under review", spec)
	seed := xidSeed{issueKey: issue.Key, specID: issue.PrimaryArtifactID}

	anchors := xidAnchoredComments + xidAnchoredAsks
	step := len(quotes) / (anchors + 4)
	anchored := map[int]bool{}
	for i := range anchors {
		index := i * step
		anchored[index] = true
		quote := quotes[index]
		if i < xidAnchoredComments {
			created := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+seed.issueKey+"/comments", map[string]any{
				"body":   fmt.Sprintf("Seed comment %d: does %q still hold after the migration?", i, quote),
				"anchor": map[string]any{"artifact": "spec", "quote": quote}, "actor": sessionActor(),
			})
			if created.Code != http.StatusCreated {
				t.Fatalf("seed anchored comment %d: status=%d body=%s", i, created.Code, created.Body.String())
			}
			seed.comments = append(seed.comments, decodeBody[model.Comment](t, created).ID)
			continue
		}
		created := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+seed.issueKey+"/asks", map[string]any{
			"question": fmt.Sprintf("Seed ask %d: who owns %q?", i, quote),
			"options":  []map[string]string{{"label": "Platform"}, {"label": "Product"}},
			"anchor":   map[string]any{"artifact": "spec", "quote": quote}, "actor": sessionActor(),
		})
		if created.Code != http.StatusCreated {
			t.Fatalf("seed anchored ask %d: status=%d body=%s", i, created.Code, created.Body.String())
		}
		seed.asks = append(seed.asks, decodeBody[model.Ask](t, created).ID)
	}
	for index := len(quotes) - 1; index >= 0 && len(seed.spare) < 8; index-- {
		if !anchored[index] {
			seed.spare = append(seed.spare, quotes[index])
		}
	}
	awaitQuietDatabase(t, database, seeding.settle < xidFixtureSettlesNothing)
	owed := xidSettlementsOwed(t, database)
	if err := deps.Docs.(*docs.Service).Evict(testwait.Context(t), seed.specID); err != nil {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): let go of the seeded spec's room before the seed's server stops: %v", err)
	}
	stop()
	if left := xidSettlementsOwed(t, database); left != owed {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): the template owed %d settlements once its seeding's work had ended and %d once the seed's server stopped; the stop must leave it as the seeding did", owed, left)
	}
	xidSeeds.Lock()
	xidSeeds.byKey[key] = seed
	xidSeeds.Unlock()
	t.Logf("xid fixture: seeding template %q took %s", key, time.Since(started).Round(time.Millisecond))
}

// xidSettlementsOwed counts the documents of database that owe a settlement.
func xidSettlementsOwed(t *testing.T, database *store.Store) int {
	t.Helper()
	var owed int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from doc_settlements_pending`).Scan(&owed); err != nil {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): count the documents that owe a settlement: %v", err)
	}
	return owed
}

// xidSuggestion is a session's open suggestion on a spare cell: the comment, the cell it quotes
// and the text its accept leaves there.
type xidSuggestion struct {
	model.Comment
	quote, replaceWith string
}
