//go:build testhooks

package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/xidwindowtest"
)

// xidSpec is the fixture spec, xidwindowtest.XidSpec on the fixture's project: about 40 KB of tables
// and prose as the harness's large specs, and its requirement cells.
func xidSpec(seed uint64) (string, []string) { return xidwindowtest.XidSpec(xidProject, seed) }

// xidFixture is a server on a traced pool holding one issue whose spec is xidSpec with twenty open
// anchors on it, written by a session through the API as the harness's seed writes them.
type xidFixture struct {
	handler  http.Handler
	database *store.Store
	deps     Deps
	// served is the server Register mounted, whose Background.RelayIntent a step settles a
	// delivery intent through on its own goroutine (relaySeededIntents): no outbox runs beside
	// this fixture, so nothing of the relay's falls inside a measured window.
	served   *server
	tracer   *xidwindowtest.XidTracer
	issueKey string
	specID   string
	// spec is the spec's text as the steps run on the fixture have left it (revise, accepted).
	spec   string
	quotes []string
	// spare are requirement cells no fixture anchor quotes, for the measured request's own;
	// takeSpare hands each out once.
	spare      []string
	spareTaken int
	comments   []string
	asks       []string
	// revision is the number the spec's revision token stands at (revise).
	revision int
	// verification is set once the issue's Verification document is uploaded
	// (uploadVerification).
	verification bool
}

// newXidFixture builds the fixture on a server with options, whose tracer it sets, and with spec
// as the issue's spec (xidSpec(1) when empty). Its database is a clone of a template seeded once
// per test binary for spec and the options the seeding reads (xidFixtureKey, seedXidTemplate),
// and the fields its steps address are the seed's (xidSeeds). Its server is the row's own, on the
// clone and with the row's options: its tracer, its document store, its listener.
//
// Each write arms its document's settlement and loads no room of it (docs.Service's
// publishLiveWrite). Under xidFixtureSettlesNothing, the default, the settlement the seed's last
// write armed stays armed through the test, and no room of the spec is resident. Under twenty
// milliseconds' it runs, and loads the spec's room as it settles, which the requests after it meet
// resident; each caller of such a fixture waits for it before it measures (newBlockAskFixture's
// awaitSettledDocuments, runXidSteps with settled). The clone's server has made no write, so once
// its own boot's work has ended (awaitQuietDatabase), the fixture arms the spec's settlement on it
// as that last write armed it on the seed's server (docs.Service.ScheduleSettlement), and the
// measured request meets the spec as it would on the server that seeded it. Where twenty
// milliseconds' settlements ran, the template holds the spec settled, so the one armed here
// writes nothing.
//
// The log line says how long this test took to get its fixture - the clone (and the templates,
// for the first test of a key), the server and that wait - and from which template; the test
// that seeded the template also says how long the seeding took.
func newXidFixture(t *testing.T, options testServerOptions, spec string) *xidFixture {
	t.Helper()
	started := time.Now()
	fixture := &xidFixture{tracer: xidwindowtest.NewXidTracer()}
	if options.settle == 0 {
		options.settle = xidFixtureSettlesNothing
	}
	_, fixture.quotes = xidSpec(1)
	if spec == "" {
		spec, _ = xidSpec(1)
	}
	fixture.spec = spec
	seeding := testServerOptions{settle: options.settle, parentStatusRuleProjects: options.parentStatusRuleProjects}
	key := xidFixtureKey(spec, seeding)
	options.store = storetest.OpenFilled(t, storetest.Filled{Key: key, Fill: func(_ context.Context, database *store.Store) error {
		seedXidTemplate(t, key, database, seeding, spec, fixture.quotes)
		return nil
	}})
	seed := xidSeedOf(t, key)
	fixture.issueKey, fixture.specID = seed.issueKey, seed.specID
	fixture.comments, fixture.asks, fixture.spare = slices.Clone(seed.comments), slices.Clone(seed.asks), slices.Clone(seed.spare)
	options.tracer = fixture.tracer
	// A transaction-id window measures the statements of one request, so this server runs no relay
	// and no LISTEN hub beside it. A step that needs a delivery settled relays it itself
	// (relaySeededIntents), on the test's own goroutine, outside every measured window.
	fixture.handler, fixture.database, fixture.deps, fixture.served = newRegisteredTestServer(t, options)
	awaitQuietDatabase(t, fixture.database, false)
	fixture.deps.Docs.(*docs.Service).ScheduleSettlement(fixture.specID)
	t.Logf("xid fixture: spec of %d bytes, %d requirement cells, %d open anchored comments and %d open anchored asks, seeded in %s from template %q",
		len(spec), len(fixture.quotes), len(fixture.comments), len(fixture.asks), time.Since(started).Round(time.Millisecond), key)
	return fixture
}

// takeSpare hands out a spare cell no step on f has anchored yet, so each anchored write of a run
// lands on a cell of its own, as on a fixture of its own.
func (f *xidFixture) takeSpare(t *testing.T) string {
	t.Helper()
	if f.spareTaken == len(f.spare) {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): all %d spare cells of the fixture are taken", len(f.spare))
	}
	quote := f.spare[f.spareTaken]
	f.spareTaken++
	return quote
}

// suggest opens a session's anchored suggestion on a spare requirement cell.
func (f *xidFixture) suggest(t *testing.T) xidSuggestion {
	t.Helper()
	quote := f.takeSpare(t)
	replaceWith := strings.Replace(quote, "holds", "stands", 1)
	created := sessionRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.issueKey+"/comments", map[string]any{
		"body": "This requirement no longer holds as worded.", "anchor": map[string]any{"artifact": "spec", "quote": quote},
		"suggestion": map[string]string{"replace_with": replaceWith}, "actor": sessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("open suggestion: status=%d body=%s", created.Code, created.Body.String())
	}
	return xidSuggestion{Comment: decodeBody[model.Comment](t, created), quote: quote, replaceWith: replaceWith}
}
