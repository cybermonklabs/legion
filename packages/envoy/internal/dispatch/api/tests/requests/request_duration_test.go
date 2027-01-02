//go:build testhooks

package requests_test

import (
	"context"
	"fmt"
	"maps"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore/prioritytest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const slowWrite = time.Hour

type slowWriter struct {
	*httptest.ResponseRecorder
	clock *clocktest.Fake
}

func (w *slowWriter) Write(body []byte) (int, error) {
	w.clock.Advance(slowWrite)
	return w.ResponseRecorder.Write(body)
}

func (w *slowWriter) Flush() {
	w.clock.Advance(slowWrite)
	w.ResponseRecorder.Flush()
}

type durationRig struct {
	handler  http.Handler
	server   *api.ServerForTest
	store    *store.Store
	observer *accesslog.Observer
	registry *metrics.Registry
	clock    *clocktest.Fake
	url      string
}

func newDurationRig(t *testing.T) durationRig {
	t.Helper()
	clock := clocktest.Held()
	registry := metrics.New()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Clock: clock, Files: filestest.NewMemory(), DocumentSocket: true})
	methods := []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}
	observer := accesslog.NewObserver(registry, methods)
	server := httptest.NewUnstartedServer(handler)
	server.Config.BaseContext = func(net.Listener) context.Context {
		return accesslog.WithObserver(context.Background(), observer)
	}
	server.Start()
	testcleanup.Add(t, server.Close)
	return durationRig{handler: handler, server: served, store: database, observer: observer, registry: registry, clock: clock, url: server.URL}
}

func (rig durationRig) series(t *testing.T, route, code string) (int64, float64) {
	t.Helper()
	labels := `{method="GET",route="` + route + `",code="` + code + `"}`
	var count int64
	var sum float64
	for line := range strings.SplitSeq(string(rig.registry.Text(accesslog.RequestDurationMetric)), "\n") {
		cut := strings.LastIndexByte(line, ' ')
		if cut < 0 {
			continue
		}
		switch line[:cut] {
		case accesslog.RequestDurationMetric + "_count" + labels:
			count, _ = strconv.ParseInt(line[cut+1:], 10, 64)
		case accesslog.RequestDurationMetric + "_sum" + labels:
			sum, _ = strconv.ParseFloat(line[cut+1:], 64)
		}
	}
	return count, sum
}

func (rig durationRig) timed(t *testing.T, route, code, target, login string, accepts ...string) float64 {
	t.Helper()
	count, sum := rig.series(t, route, code)
	response := &slowWriter{ResponseRecorder: httptest.NewRecorder(), clock: rig.clock}
	request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, login)
	request.Header["Accept"] = accepts
	rig.handler.ServeHTTP(response, request.WithContext(accesslog.WithObserver(request.Context(), rig.observer)))
	after, total := rig.series(t, route, code)
	if after != count+1 {
		t.Fatalf("GET %s answered %d %.200s and added %d observations under %s %s, want 1", target, response.Code, response.Body.String(), after-count, route, code)
	}
	return total - sum
}

func (rig durationRig) requireTimedAtItsLastWrite(t *testing.T, route, code, target, login string) {
	t.Helper()
	if took := rig.timed(t, route, code, target, login); took < slowWrite.Seconds() {
		t.Errorf("GET %s, a reply, was observed at %g s, before its write of %s ended", target, took, slowWrite)
	}
}

func (rig durationRig) requireTimedAtItsFirstByte(t *testing.T, route, code, target, login string, accepts ...string) {
	t.Helper()
	if took := rig.timed(t, route, code, target, login, accepts...); took >= slowWrite.Seconds() {
		t.Errorf("GET %s, a response that streams, was observed at %g s, past its first write of %s", target, took, slowWrite)
	}
}

// Each of the four forms of the priorities read adds one observation to its own series of
// accesslog.PrioritiesRequestDurationMetric, under the class of its status, and none to any other:
// under 2xx where it answers, and under 5xx where the table it reads is gone.
func TestThePrioritiesRoutesRecordEachForm(t *testing.T) {
	t.Parallel()
	rig := newDurationRig(t)
	const metric = accesslog.PrioritiesRequestDurationMetric
	requireRecorded := func(t *testing.T, request prioritytest.RouteForm, code string) {
		t.Helper()
		before := string(rig.registry.Text(metric))
		took := rig.timed(t, "/api/"+request.API+"/priorities", code, request.Target, "alice")
		after := string(rig.registry.Text(metric))
		for _, form := range prioritytest.RouteForms {
			for _, class := range []string{"2xx", "5xx"} {
				labels := `{api="` + form.API + `",form="` + form.Form + `",code="` + class + `"}`
				was, _ := accesslogtest.HistogramSeries(t, before, metric, labels)
				is, _ := accesslogtest.HistogramSeries(t, after, metric, labels)
				var wantCount int64
				var wantSum float64
				if form == request && class == code {
					wantCount, wantSum = 1, took
				}
				if count, sum := is.Count-was.Count, is.Sum-was.Sum; count != wantCount || math.Abs(sum-wantSum) > 1e-9 {
					t.Errorf("%s: added %d observations with sum %g s, want %d with sum %g s", labels, count, sum, wantCount, wantSum)
				}
			}
		}
	}
	for _, request := range prioritytest.RouteForms {
		t.Run(request.Name, func(t *testing.T) { requireRecorded(t, request, "2xx") })
	}
	t.Run("another route", func(t *testing.T) {
		before := string(rig.registry.Text(metric))
		rig.timed(t, "/api/v2/me", "2xx", "/api/v2/me", "alice")
		if after := string(rig.registry.Text(metric)); after != before {
			t.Fatalf("another route changed the priorities series:\nbefore:\n%s\nafter:\n%s", before, after)
		}
	})
	if _, err := rig.store.Pool.Exec(t.Context(), `alter table priority_members rename to priority_members_gone`); err != nil {
		t.Fatalf("take away the table that the priorities read reads: %v", err)
	}
	for _, request := range prioritytest.RouteForms {
		t.Run(request.Name+" that fails", func(t *testing.T) { requireRecorded(t, request, "5xx") })
	}
}

// One pattern answers both kinds, and the response decides: a document version's JSON is a reply,
// timed to the end of its last write, and a file version's bytes stream, timed to their first
// byte, a file stored as application/json too, since every file version is an attachment. All
// three are observed under the one route label, GET /api/v1/artifacts/{id}/versions/{number}.
// If this test fails because it is brittle, delete it.
func TestAVersionRouteTimesItsJSONAtTheLastWriteAndItsFileAtTheFirstByte(t *testing.T) {
	t.Parallel()
	rig := newDurationRig(t)
	owner := "/api/v1/issues/" + testserver.FileIssue(t, rig.handler)
	const route = "/api/v1/artifacts/{id}/versions/{number}"
	document := testserver.UploadVersions(t, rig.handler, owner, "notes.md", "text/markdown", []byte("# Notes\n\nA document."))
	file := testserver.UploadVersions(t, rig.handler, owner, "picture.png", "image/png", []byte("\x89PNG not really"))
	jsonFile := testserver.UploadVersions(t, rig.handler, owner, "data.json", "application/json", []byte(`{"stored":"as a file"}`))
	rig.requireTimedAtItsLastWrite(t, route, "2xx", "/api/v1/artifacts/"+document.ID+"/versions/1", "alice")
	rig.requireTimedAtItsFirstByte(t, route, "2xx", "/api/v1/artifacts/"+file.ID+"/versions/1", "alice")
	rig.requireTimedAtItsFirstByte(t, route, "2xx", "/api/v1/artifacts/"+jsonFile.ID+"/versions/1", "alice")
}

type streamingCase func(t *testing.T, rig durationRig, route string)

// Each route whose handler can answer with a non-JSON body or a hijack - each route whose shape
// answers a type other than JSON, and the two websockets - is driven through a reply and a
// response that streams, each observed at its own boundary: the reply at the end of its last
// write, the stream at its first byte, an upgrade at its 101 while its socket is still open.
// TestAVersionRouteTimesItsJSONAtTheLastWriteAndItsFileAtTheFirstByte drives
// GET /api/v1/artifacts/{id}/versions/{number}.
func TestEveryRouteThatCanStreamIsTimedByItsResponse(t *testing.T) {
	t.Parallel()
	versions := func(owner func(t *testing.T, rig durationRig) string, version func(owner string, artifact model.Artifact) string) streamingCase {
		return func(t *testing.T, rig durationRig, route string) {
			where := owner(t, rig)
			document := testserver.UploadVersions(t, rig.handler, where, "notes.md", "text/markdown", []byte("# Notes"))
			file := testserver.UploadVersions(t, rig.handler, where, "picture.png", "image/png", []byte("\x89PNG not really"))
			rig.requireTimedAtItsLastWrite(t, route, "2xx", version(where, document), "alice")
			rig.requireTimedAtItsFirstByte(t, route, "2xx", version(where, file), "alice")
		}
	}
	byID := func(prefix string) func(string, model.Artifact) string {
		return func(_ string, artifact model.Artifact) string { return prefix + artifact.ID + "/versions/1" }
	}
	bySlug := func(owner string, artifact model.Artifact) string {
		return owner + "/artifacts/" + artifact.Slug + "/versions/1"
	}
	issueOwner := func(t *testing.T, rig durationRig) string {
		return "/api/v1/issues/" + testserver.FileIssue(t, rig.handler)
	}
	going := func(prefix string) streamingCase {
		return func(t *testing.T, rig durationRig, route string) {
			testserver.SeedGoingProject(t, rig.handler, "GOS")
			asked := apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/going-requests", map[string]any{"words": "pelicans", "project": "GOS"}, "alice")
			if asked.Code != http.StatusCreated {
				t.Fatalf("ask: %d %s", asked.Code, asked.Body.String())
			}
			run := apitest.DecodeBody[apitest.AskedRun](t, asked)
			goingRig := testserver.GoingRoutesRig{Handler: rig.handler, Server: rig.server}
			if frames := goingRig.AwaitTerminal(t, run.ID); len(frames) != 1 ||
				frames[0] != fmt.Sprintf(`1 %s {"code":"%s"}`, contracts.GoingEventError, contracts.GoingErrorNoModelConfigured) {
				t.Fatalf("the record holds %v, want the one no-model-configured frame", frames)
			}
			rig.requireTimedAtItsLastWrite(t, route, "4xx", prefix+"00000000-0000-4000-8000-000000000000/stream", "alice")
			rig.requireTimedAtItsFirstByte(t, route, "2xx", prefix+run.ID+"/stream", "alice")
		}
	}
	rewriteDraft := func(prefix string) streamingCase {
		return func(t *testing.T, rig durationRig, route string) {
			ask := apitest.CreateAnswerListAsk(t, rig.handler, testserver.FileIssue(t, rig.handler), "Ship it?")
			rig.requireTimedAtItsLastWrite(t, route, "4xx", prefix+"00000000-0000-4000-8000-000000000000/rewrites/stream", "alice")
			rig.requireTimedAtItsFirstByte(t, route, "2xx", prefix+ask.ID+"/rewrites/stream", "alice")
		}
	}
	jsonOrStream := func(target func(t *testing.T, rig durationRig, ask string) string) streamingCase {
		return func(t *testing.T, rig durationRig, route string) {
			address := target(t, rig, apitest.CreateAnswerListAsk(t, rig.handler, testserver.FileIssue(t, rig.handler), "Ship it?").ID)
			rig.requireTimedAtItsLastWrite(t, route, "2xx", address, "alice")
			rig.requireTimedAtItsFirstByte(t, route, "2xx", address, "alice", apitest.EventStream)
		}
	}
	upgrade := func(target func(t *testing.T, rig durationRig) string) streamingCase {
		return func(t *testing.T, rig durationRig, route string) {
			url := "ws" + strings.TrimPrefix(rig.url, "http") + target(t, rig)
			refusedBefore, _ := rig.series(t, route, "4xx")
			if conn, _, err := gws.DefaultDialer.Dial(url, nil); err == nil {
				_ = conn.Close()
				t.Fatalf("an upgrade of %s with no caller was accepted", route)
			}
			testwait.Until(t, "the refused upgrade of "+route+" to be observed as a reply", func() (int64, bool) {
				refused, _ := rig.series(t, route, "4xx")
				return refused, refused == refusedBefore+1
			})
			conn, _, err := gws.DefaultDialer.Dial(url, http.Header{"X-Dispatch-User": {"alice"}})
			if err != nil {
				t.Fatalf("upgrade %s as alice: %v", route, err)
			}
			defer func() { _ = conn.Close() }()
			if upgraded, _ := rig.series(t, route, "1xx"); upgraded != 1 {
				t.Fatalf("the upgrade of %s holds %d observations under 1xx once its 101 was read, want 1 observed at its 101", route, upgraded)
			}
		}
	}
	cases := map[string]streamingCase{
		"GET /api/v2/artifacts/{id}/versions/{number}":                versions(issueOwner, byID("/api/v2/artifacts/")),
		"GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}": versions(issueOwner, bySlug),
		"GET /api/v1/projects/{key}/artifacts/{slug}/versions/{number}": versions(func(t *testing.T, rig durationRig) string {
			testserver.FileIssue(t, rig.handler)
			return "/api/v1/projects/FILES"
		}, bySlug),
		"GET /api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}": func(t *testing.T, rig durationRig, route string) {
			owner := "/api/v1/agents/" + apitest.AgentSession
			file := testserver.UploadVersions(t, rig.handler, owner, "picture.png", "image/png", []byte("\x89PNG not really"))
			rig.requireTimedAtItsLastWrite(t, route, "4xx", owner+"/artifacts/"+file.Slug+"/versions/9", "alice")
			rig.requireTimedAtItsFirstByte(t, route, "2xx", bySlug(owner, file), "alice")
		},
		"GET /api/v2/going-requests/{id}/stream": going("/api/v2/going-requests/"),
		"GET /api/v2/assistant-runs/{id}": jsonOrStream(func(t *testing.T, rig durationRig, _ string) string {
			run := apitest.StartCommandBarRun(t, rig.handler, "alice")
			apitest.WantStatus(t, "stop the run", apitest.DispatchRequest(t, rig.handler, http.MethodPatch, "/api/v2/assistant-runs/"+run, map[string]string{"state": "stopped"}, "alice"), http.StatusOK)
			return "/api/v2/assistant-runs/" + run
		}),
		"GET /api/v2/asks/{id}/rewrites/stream": rewriteDraft("/api/v2/asks/"),
		"GET /api/v2/asks/{id}/rewrite":         jsonOrStream(func(_ *testing.T, _ durationRig, ask string) string { return "/api/v2/asks/" + ask + "/rewrite" }),
		"GET /api/v2/definitions/{id}": jsonOrStream(func(t *testing.T, rig durationRig, ask string) string {
			var id string
			if err := rig.store.Pool.QueryRow(t.Context(), `
				insert into definitions (id, person, ask_id, words) values (gen_random_uuid(), 'alice', $1::uuid, '{node}') returning id::text`, ask).Scan(&id); err != nil {
				t.Fatalf("store a definition: %v", err)
			}
			return "/api/v2/definitions/" + id
		}),
		"GET /api/v2/going-runs/{id}/events": func(t *testing.T, rig durationRig, route string) {
			run := apitest.StartCommandBarRun(t, rig.handler, "alice")
			stopped := apitest.DispatchRequest(t, rig.handler, http.MethodPut, apitest.CommandBarRuns+"/"+run+"/state", map[string]string{"state": "stopped"}, "alice")
			if stopped.Code != http.StatusOK {
				t.Fatalf("stop run: %d %s", stopped.Code, stopped.Body.String())
			}
			rig.requireTimedAtItsLastWrite(t, route, "4xx", apitest.CommandBarRuns+"/00000000-0000-4000-8000-000000000000/events", "alice")
			rig.requireTimedAtItsFirstByte(t, route, "2xx", apitest.CommandBarRuns+"/"+run+"/events", "alice")
		},
		"GET /ws/live": upgrade(func(*testing.T, durationRig) string {
			return "/ws/live?" + url.Values{contracts.LiveSocketWebBuildParam: {"/assets/index-test.js"}}.Encode()
		}),
		"GET /ws/doc/{room}": upgrade(func(t *testing.T, rig durationRig) string {
			document := testserver.UploadVersions(t, rig.handler, "/api/v1/issues/"+testserver.FileIssue(t, rig.handler), "notes.md", "text/markdown", []byte("# Notes"))
			return "/ws/doc/" + document.ID + "?schema_version=" + strconv.Itoa(pmdoc.SchemaVersion())
		}),
	}
	for _, name := range slices.Sorted(maps.Keys(cases)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, route, _ := strings.Cut(name, " ")
			cases[name](t, newDurationRig(t), route)
		})
	}
}
