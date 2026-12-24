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

func xidSpec(seed uint64) (string, []string) { return xidwindowtest.XidSpec(xidProject, seed) }

type xidFixture struct {
	handler      http.Handler
	database     *store.Store
	deps         Deps
	tracer       *xidwindowtest.XidTracer
	issueKey     string
	specID       string
	spec         string
	quotes       []string
	spare        []string
	spareTaken   int
	comments     []string
	asks         []string
	revision     int
	verification bool
}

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
	fixture.handler, fixture.database, fixture.deps = newTestServer(t, options)
	awaitQuietDatabase(t, fixture.database, false)
	fixture.deps.Docs.(*docs.Service).ScheduleSettlement(fixture.specID)
	t.Logf("xid fixture: spec of %d bytes, %d requirement cells, %d open anchored comments and %d open anchored asks, seeded in %s from template %q",
		len(spec), len(fixture.quotes), len(fixture.comments), len(fixture.asks), time.Since(started).Round(time.Millisecond), key)
	return fixture
}

func (f *xidFixture) takeSpare(t *testing.T) string {
	t.Helper()
	if f.spareTaken == len(f.spare) {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): all %d spare cells of the fixture are taken", len(f.spare))
	}
	quote := f.spare[f.spareTaken]
	f.spareTaken++
	return quote
}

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
