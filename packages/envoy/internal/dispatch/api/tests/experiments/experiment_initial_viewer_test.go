//go:build testhooks

package experiments_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const (
	experimentSightRow    = "from projects p where p.key = btrim($1"
	experimentProjectLoad = "proven_sessions, created_at from projects where key = $1"
	experimentViewerRead  = access.Marker + "VisibleProjectsSQL */ "
)

type experimentGapStep int

const (
	experimentGapOff experimentGapStep = iota
	experimentGapAwaitsSight
	experimentGapAwaitsLoad
	experimentGapAwaitsViewer
	experimentGapDone
)

func (step experimentGapStep) String() string {
	return [...]string{"no armed step", "the sight check's project row", "the handler's project load",
		"the handler's first viewer read", "every step"}[step]
}

type experimentGapStatement struct{}

type experimentViewerGap struct {
	mu              sync.Mutex
	step            experimentGapStep
	revoke, regrant func() error
	err             error
}

func (g *experimentViewerGap) arm() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.step, g.err = experimentGapAwaitsSight, nil
}

func (g *experimentViewerGap) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(core.RequestViewerKey{}) == nil {
		return ctx
	}
	var step experimentGapStep
	switch {
	case strings.Contains(data.SQL, experimentSightRow):
		step = experimentGapAwaitsSight
	case strings.Contains(data.SQL, experimentProjectLoad) && len(data.Args) == 1 && data.Args[0] == "SBX":
		step = experimentGapAwaitsLoad
	case strings.HasPrefix(data.SQL, experimentViewerRead):
		step = experimentGapAwaitsViewer
	default:
		return ctx
	}
	return context.WithValue(ctx, experimentGapStatement{}, step)
}

func (g *experimentViewerGap) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	ended, matched := ctx.Value(experimentGapStatement{}).(experimentGapStep)
	if !matched || data.Err != nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.err != nil || ended != g.step {
		return
	}
	var err error
	switch g.step {
	case experimentGapAwaitsLoad:
		err = g.revoke()
	case experimentGapAwaitsViewer:
		err = g.regrant()
	}
	if err != nil {
		g.err = err
		return
	}
	g.step++
}

func (g *experimentViewerGap) requireMade(t *testing.T) {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.err != nil {
		t.Fatalf("change Bob's grant after %s: %v", g.step, g.err)
	}
	if g.step != experimentGapDone {
		t.Fatalf("UNKNOWN: the request never finished %s, so the grant was not removed after the project load "+
			"and restored after the first viewer read", g.step)
	}
}

func wantExperimentProjectHidden(t *testing.T, what string, response *httptest.ResponseRecorder, identities ...string) {
	t.Helper()
	body := response.Body.String()
	if code, _ := ExperimentTestServer.RefusalOf(t, response); response.Code != http.StatusNotFound || code != "PROJECT_NOT_FOUND" {
		t.Errorf("%s answered %d %s, want 404 PROJECT_NOT_FOUND", what, response.Code, body)
	}
	if body != experimentProjectRefusal {
		t.Errorf("%s body = %q, want %q", what, body, experimentProjectRefusal)
	}
	wire := experimentWireAs[experimentWire](t, response.Body.Bytes())
	for _, member := range experimentAnswerMembers {
		if value, held := wire[member]; held {
			t.Errorf("%s carries the answer member %s = %s", what, member, value)
		}
	}
	for _, identity := range identities {
		if strings.Contains(body, identity) {
			t.Errorf("%s names %q", what, identity)
		}
	}
}

// Bob, a restricted member listed on SBX, loses the grant after the experiment handler loads the
// project, and the grant comes back as soon as the handler's first viewer read ends. The sight
// check before the handler and every selection after that viewer read see the grant. Both routes
// answer the ordinary 404 PROJECT_NOT_FOUND, byte for byte the refusal Bob gets with no grant, and
// send nothing to the Store. Bob's reads before and after are served.
func TestExperimentReadsRefuseAProjectLostBeforeTheFirstViewerRead(t *testing.T) {
	t.Parallel()
	gap := new(experimentViewerGap)
	m := mountSignedInResultCache(t, newCacheProofReplies(), gap, "bob")
	change := func(sql string) error {
		n, err := m.database.Pool.Exec(t.Context(), sql)
		if err == nil && n.RowsAffected() != 1 {
			err = fmt.Errorf("affected %d rows, want 1", n.RowsAffected())
		}
		return err
	}
	must := func(sql string) {
		t.Helper()
		if err := change(sql); err != nil {
			t.Fatalf("change Bob's access: %v", err)
		}
	}
	const grant = `insert into project_access (project_key, principal_kind, principal, added_by)
		values ('SBX', 'person', 'bob', '{"kind":"user","id":"alice"}')`
	const revoke = `delete from project_access where project_key = 'SBX' and principal_kind = 'person' and principal = 'bob'`
	gap.revoke = func() error { return change(revoke) }
	gap.regrant = func() error { return change(grant) }
	read := func(t *testing.T, target string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, m.handler, http.MethodGet, target, nil, "")
	}

	collection := "/api/v2/projects/SBX/activity/experiments?" +
		url.Values{"from": {cacheStart}, "to": {"2026-12-27T00:00:00.000000009Z"}}.Encode()
	routes := []struct {
		name, target string
		served       func(*testing.T)
	}{
		{"item", cacheExperimentTarget(cacheStart), func(t *testing.T) {
			t.Helper()
			_, figures := cacheItem(t, m.handler, cacheStart, "live")
			compareCacheSession(t, figures, m.issue, m.issue+"-session-1")
		}},
		{"collection", collection, func(t *testing.T) {
			t.Helper()
			response := read(t, collection)
			apitest.WantStatus(t, "Bob's collection with the grant", response, http.StatusOK)
			listed := false
			for _, item := range apitest.DecodeBody[api.ExperimentLabelsReadForTest](t, response).Items {
				listed = listed || item.Label == cacheExperimentLabel
			}
			if !listed {
				t.Fatalf("Bob's collection with the grant = %s, want %s listed", response.Body.String(), cacheExperimentLabel)
			}
		}},
	}

	must(`update people set member_kind = 'restricted' where email = 'bob'`)
	ungranted := map[string]*httptest.ResponseRecorder{}
	for _, route := range routes {
		ungranted[route.name] = read(t, route.target)
		wantExperimentProjectHidden(t, "Bob's "+route.name+" request without the grant", ungranted[route.name],
			"SBX", cacheExperimentLabel, m.issue)
	}
	must(grant)

	for _, route := range routes {
		t.Run(route.name, func(t *testing.T) {
			route.served(t)
			before := m.store.statements.Load()
			gap.arm()
			response := read(t, route.target)
			gap.requireMade(t)
			if sent := m.store.statements.Load() - before; sent != 0 {
				t.Errorf("the refused %s sent %d statements to the Store, want none", route.name, sent)
			}
			wantExperimentProjectHidden(t, "the "+route.name+" whose first viewer read lost the project", response,
				"SBX", cacheExperimentLabel, m.issue, "-session-", "fixture-host")
			refused := ungranted[route.name]
			if response.Code != refused.Code || response.Body.String() != refused.Body.String() ||
				response.Header().Get("Content-Type") != refused.Header().Get("Content-Type") {
				t.Errorf("the %s answered %d %q as %q, want Bob's refusal without the grant %d %q as %q", route.name,
					response.Code, response.Body.String(), response.Header().Get("Content-Type"),
					refused.Code, refused.Body.String(), refused.Header().Get("Content-Type"))
			}
			route.served(t)
		})
	}
}
