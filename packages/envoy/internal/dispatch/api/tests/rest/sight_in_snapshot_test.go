//go:build testhooks

package rest_test

import (
	"bufio"
	"context"
	"errors"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
)

const snapshotRowPattern = "/issues/{key}/widgets"

var errNoWidgets = errors.New("no widgets there")

type snapshotRow struct {
	handler  http.Handler
	served   *api.ServerForTest
	database *store.Store
	deps     core.Deps
	logs     logtest.Buffer
	route    core.ApiRouteForTest
	issue    string
	other    string
	document string
	first    context.Context
}

func newSnapshotRow(t *testing.T) *snapshotRow {
	t.Helper()
	row := &snapshotRow{route: requestkit.MountRowForTest(core.RouteRowForTest{Method: http.MethodGet, Pattern: snapshotRowPattern,
		Caller: core.CallerRuleForTest{Kind: core.CallerSignedInForTest}, Sight: core.SightPathForTest, SightInSnapshot: true, Versions: core.OnlyV2ForTest})[0]}
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Logger: slog.New(slog.NewTextHandler(&row.logs, nil))})
	row.handler, row.served, row.database, row.deps = handler, served, database, deps
	apitest.CreateTestProject(t, handler, "WIDGET")
	for title, key := range map[string]*string{"Count the widgets": &row.issue, "Count them again": &row.other} {
		*key = apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": "WIDGET", "title": title}, "alice")).Key
	}
	row.document = testserver.CreateProjectDocument(t, handler, "WIDGET", "widgets.md", "# Widgets\n").ID
	return row
}

func (row *snapshotRow) serve(login, key string, from context.Context, next http.HandlerFunc) *httptest.ResponseRecorder {
	return row.serveTo(model.Actor{Kind: "user", ID: login, Credential: core.PersonCredentialForTest, Proven: true}, key, from, next)
}

func (row *snapshotRow) serveTo(caller model.Actor, key string, from context.Context, next http.HandlerFunc) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, "/api/v2/issues/"+key+"/widgets", nil).WithContext(from)
	request.SetPathValue("key", key)
	request.SetPathValue("id", key)
	request = core.AdmitCallerForTest(request, *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: caller, Human: caller.Kind == "user"}))
	request = core.RequestWithViewer(request, caller)
	row.first = request.Context()
	response := httptest.NewRecorder()
	response.Header().Set("X-Before", "kept")
	api.ServerHoldToSightClassForTest(row.served, row.route, next)(finalAnswer{response}, request)
	return response
}

type finalAnswer struct{ *httptest.ResponseRecorder }

func (answer finalAnswer) WriteHeader(status int) {
	if status >= http.StatusOK {
		answer.ResponseRecorder.WriteHeader(status)
	}
}

func (row *snapshotRow) read(r *http.Request) error { return row.readOf(r, row.route.ProjectOf, r) }

func (row *snapshotRow) readOf(r *http.Request, of core.ProjectPathForTest, path core.PathValues) error {
	batch := &pgx.Batch{}
	if err := apiaccess.QueueSeen(r.Context(), batch, of, path, errNoWidgets, func(model.Viewer) {}); err != nil {
		return err
	}
	return row.database.Pool.SendBatch(r.Context(), batch).Close()
}

func TestAnAnswerWithoutTheReadingOfItsSnapshotFails(t *testing.T) {
	t.Parallel()
	for _, private := range []bool{false, true} {
		row := newSnapshotRow(t)
		name := "no private project"
		if private {
			testserver.MakeProjectPrivate(t, row.database, row.deps, "WIDGET")
			name = "a private project"
		}
		for _, tc := range []struct {
			name, login string
			answer      func(w http.ResponseWriter, r *http.Request)
		}{
			{"a body", "alice", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("X-Widgets", "3")
				_, _ = w.Write([]byte("three widgets"))
			}},
			{"a created row", "alice", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusCreated) }},
			{"a redirect", "alice", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/three-widgets", http.StatusFound) }},
			{"not modified", "alice", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotModified) }},
			{"a flush", "alice", func(w http.ResponseWriter, _ *http.Request) { _ = http.NewResponseController(w).Flush() }},
			{"nothing", "alice", func(http.ResponseWriter, *http.Request) {}},
			{"a batch that is never sent", "alice", func(w http.ResponseWriter, r *http.Request) {
				if err := apiaccess.QueueSeen(r.Context(), &pgx.Batch{}, row.route.ProjectOf, r, errNoWidgets, func(model.Viewer) {}); err != nil {
					t.Errorf("put the reading into a batch: %v", err)
				}
				w.WriteHeader(http.StatusOK)
			}},
			{"a refusal that is passed over", "bob", func(w http.ResponseWriter, r *http.Request) {
				if err := row.read(r); err == nil {
					t.Error("bob's reading refused nothing")
				}
				_, _ = w.Write([]byte("three widgets"))
			}},
			{"a yes about another issue", "alice", func(w http.ResponseWriter, r *http.Request) {
				if err := row.readOf(r, row.route.ProjectOf, core.StepPathForTest{"key": row.other}); err != nil {
					t.Errorf("alice's reading of %s: %v", row.other, err)
				}
				_, _ = w.Write([]byte("three widgets"))
			}},
			{"a yes about a row of another kind", "alice", func(w http.ResponseWriter, r *http.Request) {
				if err := row.readOf(r, core.ProjectPathArtifactForTest, core.StepPathForTest{"key": row.issue, "id": row.document}); err != nil {
					t.Errorf("alice's reading of %s: %v", row.document, err)
				}
				_, _ = w.Write([]byte("three widgets"))
			}},
		} {
			if tc.login == "bob" && !private {
				continue
			}
			t.Run(name+", "+tc.name, func(t *testing.T) {
				before := row.logs.Len()
				response := row.serve(tc.login, row.issue, t.Context(), tc.answer)
				if response.Code != http.StatusInternalServerError || strings.Contains(response.Body.String(), "three widgets") ||
					response.Header().Get("X-Widgets") != "" || response.Header().Get("Location") != "" || response.Header().Get("X-Before") != "kept" {
					t.Errorf("answered %d %v %s, want 500 with nothing of the route's own answer", response.Code, response.Header(), response.Body)
				}
				if logged := row.logs.String()[before:]; !strings.Contains(logged, "GET /api/v2"+snapshotRowPattern) || !strings.Contains(logged, "SightInSnapshot") {
					t.Errorf("the log names neither the route nor its column: %s", logged)
				}
			})
		}
	}
}

func TestAnAnswerAfterTheReadingOfItsSnapshotStands(t *testing.T) {
	t.Parallel()
	row := newSnapshotRow(t)
	for _, private := range []bool{false, true} {
		if private {
			testserver.MakeProjectPrivate(t, row.database, row.deps, "WIDGET")
		}
		answered := row.serve("alice", row.issue, t.Context(), func(w http.ResponseWriter, r *http.Request) {
			if err := row.read(r); err != nil {
				t.Errorf("alice's reading with a private project %t: %v", private, err)
			}
			w.WriteHeader(http.StatusEarlyHints)
			w.Header().Set("X-Widgets", "3")
			_, _ = w.Write([]byte("three widgets"))
		})
		if answered.Code != http.StatusOK || answered.Body.String() != "three widgets" || answered.Header().Get("X-Widgets") != "3" {
			t.Errorf("with a private project %t: %d %v %s, want the route's own answer", private, answered.Code, answered.Header(), answered.Body)
		}
		refused := row.serve("alice", row.issue, t.Context(), func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadRequest) })
		if refused.Code != http.StatusBadRequest {
			t.Errorf("a refusal before the reading, with a private project %t: %d, want 400", private, refused.Code)
		}
	}
	gone, leave := context.WithCancel(t.Context())
	before := row.logs.Len()
	if left := row.serve("alice", row.issue, gone, func(http.ResponseWriter, *http.Request) { leave() }); left.Body.Len() != 0 || row.logs.Len() != before {
		t.Errorf("a caller who left was answered %d %s, and the log says %s", left.Code, left.Body, row.logs.String()[before:])
	}
}

func TestALaterReadingThatRefusesIsAnAnswer(t *testing.T) {
	t.Parallel()
	for _, begun := range []bool{false, true} {
		row := newSnapshotRow(t)
		before := row.logs.Len()
		answered := row.serve("bob", row.issue, t.Context(), func(w http.ResponseWriter, r *http.Request) {
			if err := row.read(r); err != nil {
				t.Errorf("bob's first reading: %v", err)
			}
			if begun {
				_, _ = w.Write([]byte("three widgets"))
			}
			testserver.MakeProjectPrivate(t, row.database, row.deps, "WIDGET")
			if err := row.read(r); err == nil {
				t.Error("bob's second reading, after the project went private, refused nothing")
			}
			if core.ProjectSeen(r.Context())("WIDGET") {
				t.Error("after the second reading the request still answers by the first one")
			}
			_, _ = w.Write([]byte(" and no more"))
		})
		if answered.Code != http.StatusOK || !strings.HasSuffix(answered.Body.String(), " and no more") || row.logs.Len() != before {
			t.Errorf("with an answer that had begun %t: %d %s, want the route's own answer; the log says %s", begun, answered.Code, answered.Body, row.logs.String()[before:])
		}
	}
}

type hijackable struct{ http.ResponseWriter }

func (hijackable) Hijack() (net.Conn, *bufio.ReadWriter, error) { return nil, nil, nil }

func TestAConnectionIsTakenOverOnlyAfterTheReadingOfItsSnapshot(t *testing.T) {
	t.Parallel()
	row := newSnapshotRow(t)
	for _, reads := range []bool{false, true} {
		var taken error
		request := httptest.NewRequest(http.MethodGet, "/api/v2/issues/"+row.issue+"/widgets", nil)
		request.SetPathValue("key", row.issue)
		request = core.AdmitCallerForTest(request, *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{
			Actor: model.Actor{Kind: "user", ID: "alice", Credential: core.PersonCredentialForTest, Proven: true}, Human: true}))
		api.ServerHoldToSightClassForTest(row.served, row.route, func(w http.ResponseWriter, r *http.Request) {
			if reads {
				if err := row.read(r); err != nil {
					t.Errorf("alice's reading: %v", err)
				}
			}
			_, _, taken = http.NewResponseController(w).Hijack()
		})(hijackable{httptest.NewRecorder()}, request)
		if (taken == nil) != reads {
			t.Errorf("after a reading %t, the connection is taken over with %v", reads, taken)
		}
	}
}

func TestTheReadingOfASnapshotRefusesInTheGatesWords(t *testing.T) {
	t.Parallel()
	row := newSnapshotRow(t)
	refusalOf := func(login, key string, from context.Context) error {
		var refused error
		row.serve(login, key, from, func(w http.ResponseWriter, r *http.Request) {
			refused = row.read(r)
			w.WriteHeader(http.StatusNotFound)
		})
		return refused
	}
	sent := &apicode.Refused{Code: apicode.IssueNotFound, Message: `no issue whose id starts with "WID"`}
	short := core.WithUnknownPrefix(t.Context(), func() error { return sent })
	if got := refusalOf("bob", "WIDGET-999", t.Context()); !errors.Is(got, errNoWidgets) {
		t.Errorf("a missing issue where no project is private: %v, want the route's own words", got)
	}
	if got := refusalOf("bob", "WIDGET-999", short); !errors.Is(got, sent) {
		t.Errorf("a missing issue after a short id, where no project is private: %v, want %v", got, sent)
	}
	asking := core.AdmitCallerForTest(httptest.NewRequest(http.MethodGet, "/", nil), *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{
		Actor: model.Actor{Kind: "user", ID: "bob", Credential: core.PersonCredentialForTest, Proven: true}, Human: true})).Context()
	past, batch := asof.WithCut(core.WithUnknownPrefix(asking, func() error { return sent }), apitest.DatabaseCut(t, row.database)), &pgx.Batch{}
	err := apiaccess.QueueSeen(past, batch, row.route.ProjectOf, core.StepPathForTest{"key": "WIDGET-999"}, errNoWidgets, func(model.Viewer) {})
	if err == nil {
		err = row.database.Pool.SendBatch(past, batch).Close()
	}
	if !errors.Is(err, sent) {
		t.Errorf("a missing issue after a short id, at a past time: %v, want %v", err, sent)
	}
	testserver.MakeProjectPrivate(t, row.database, row.deps, "WIDGET")
	ofIssue := row.route
	ofDocument := requestkit.MountRowForTest(core.RouteRowForTest{Method: http.MethodGet, Pattern: "/artifacts/{id}/widgets",
		Caller: core.CallerRuleForTest{Kind: core.CallerSignedInForTest}, Sight: core.SightPathForTest, SightInSnapshot: true, Versions: core.OnlyV2ForTest,
		IDs: &routing.IDRoute{Kind: "artifact", NotFound: apicode.NotFound, NotFoundMessage: "no drawer of widgets"}})[0]
	for _, asked := range []struct {
		route core.ApiRouteForTest
		name  string
	}{{ofIssue, "WIDGET-999"}, {ofIssue, row.issue}, {ofDocument, "5d4a3b2c-1e0f-4a9b-8c7d-6e5f4a3b2c1e"}, {ofDocument, "no-id-at-all"}, {ofDocument, row.document}} {
		key := asked.name
		row.route = asked.route
		row.route.SightInSnapshot = false
		want := row.serve("bob", key, t.Context(), func(http.ResponseWriter, *http.Request) { t.Errorf("the gate passes bob on to %s", key) })
		row.route = asked.route
		got := row.serve("bob", key, t.Context(), func(w http.ResponseWriter, r *http.Request) {
			row.served.WriteHandlerError(w, r, row.read(r))
		})
		if got.Code != http.StatusNotFound || got.Code != want.Code || got.Body.String() != want.Body.String() || !maps.EqualFunc(got.Header(), want.Header(), slices.Equal) {
			t.Errorf("%s: the snapshot answers %d %v %s and the gate %d %v %s", key, got.Code, got.Header(), got.Body, want.Code, want.Header(), want.Body)
		}
		if got := refusalOf("bob", key, short); !errors.Is(got, sent) {
			t.Errorf("%s after a short id: %v, want %v", key, got, sent)
		}
	}
}

func TestAShortIDKeepsTheRefusalOfAnUnknownOne(t *testing.T) {
	t.Parallel()
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := testserver.CreateTestIssue(t, handler, "TEST", "Ask about widgets")
	ask := testserver.OpenAskAs(t, handler, issue, "session-short-id", "How many widgets?")
	var route core.ApiRouteForTest
	for _, mounted := range api.ServerRoutesForTest(served) {
		if mounted.Method == http.MethodGet && mounted.Pattern == "/api/v2/asks/{id}" {
			route = mounted
		}
	}
	for _, tc := range []struct{ sent, want string }{{ask[:8], ask[:8]}, {ask, ""}} {
		request := httptest.NewRequest(http.MethodGet, "/api/v2/asks/"+tc.sent, nil)
		request.SetPathValue("id", tc.sent)
		request = core.AdmitCallerForTest(request, *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{
			Actor: model.Actor{Kind: "user", ID: "alice", Credential: core.PersonCredentialForTest, Proven: true}, Human: true}))
		ran := false
		api.ServerResolveIDPrefixesForTest(served, route, func(_ http.ResponseWriter, r *http.Request) {
			ran = true
			unknown := core.UnknownPrefixOf(r.Context())
			if r.PathValue("id") != ask || (unknown == nil) != (tc.want == "") {
				t.Fatalf("%s reached the route as %s with a refusal %t", tc.sent, r.PathValue("id"), unknown != nil)
			}
			if unknown != nil {
				if refusal := unknown().Error(); !strings.Contains(refusal, tc.want) || strings.Contains(refusal, ask) || r.PathValue("id") != tc.sent {
					t.Errorf("the refusal kept for %s says %q and leaves the path at %s", tc.sent, refusal, r.PathValue("id"))
				}
			}
		})(httptest.NewRecorder(), request)
		if !ran {
			t.Errorf("%s did not reach the route", tc.sent)
		}
	}
}

func TestAViewerAskedForBeforeItsBatchFails(t *testing.T) {
	t.Parallel()
	row := newSnapshotRow(t)
	testserver.MakeProjectPrivate(t, row.database, row.deps, "WIDGET")
	for name, sees := range map[string]func(context.Context) bool{
		"with an error": func(ctx context.Context) bool {
			viewer, err := row.served.RequestViewer(ctx)
			return err == nil || viewer.Reads("WIDGET")
		},
		"for a reference":        func(ctx context.Context) bool { return core.ReferenceSeen(ctx)("WIDGET") },
		"for a project":          func(ctx context.Context) bool { return core.ProjectSeen(ctx)("WIDGET") },
		"for a filter":           func(ctx context.Context) bool { return len(core.SeenProjects(ctx, []string{"WIDGET"})) != 0 },
		"and not whether it was": func(ctx context.Context) bool { viewer, _ := core.ViewerFrom(ctx); return viewer.Reads("WIDGET") },
	} {
		for _, first := range []bool{false, true} {
			for _, status := range []int{http.StatusOK, http.StatusNotFound} {
				for _, reads := range []bool{false, true} {
					before := row.logs.Len()
					response := row.serve("alice", row.issue, t.Context(), func(w http.ResponseWriter, r *http.Request) {
						if reads {
							if err := row.read(r); err != nil {
								t.Errorf("alice's reading: %v", err)
							}
						}
						ctx := r.Context()
						if first {
							ctx = row.first
						}
						if sees(ctx) != reads {
							t.Errorf("asked %s, from the request's first context %t and after the batch %t, the viewer reads the project: %t", name, first, reads, !reads)
						}
						w.WriteHeader(status)
					})
					want := status
					if !reads {
						want = http.StatusInternalServerError
					}
					if response.Code != want {
						t.Errorf("asked %s, from the request's first context %t and after the batch %t: %d, want %d", name, first, reads, response.Code, want)
					}
					if logged := row.logs.String()[before:]; !reads && (!strings.Contains(logged, "GET /api/v2"+snapshotRowPattern) || !strings.Contains(logged, "asks the request for the viewer before")) {
						t.Errorf("asked %s: the log does not name the route and its fault: %s", name, logged)
					}
				}
			}
		}
	}
}

func TestAShortIDLeavesTheViewerToTheSnapshotToo(t *testing.T) {
	t.Parallel()
	row := newSnapshotRow(t)
	testserver.MakeProjectPrivate(t, row.database, row.deps, "WIDGET")
	alice := model.Actor{Kind: "user", ID: "alice", Credential: core.PersonCredentialForTest, Proven: true}
	read := core.WithRequestViewer(t.Context(), alice)
	if viewer, err := row.served.RequestViewer(read); err != nil || !viewer.Reads("WIDGET") {
		t.Fatalf("the reading of the short id: %+v, %v", viewer, err)
	}
	early := row.serve("alice", row.issue, read, func(w http.ResponseWriter, r *http.Request) {
		if core.ProjectSeen(r.Context())("WIDGET") {
			t.Error("before its batch the route gets the viewer that the short id was read by")
		}
		w.WriteHeader(http.StatusOK)
	})
	if early.Code != http.StatusInternalServerError {
		t.Errorf("a viewer asked for before its batch, after a short id: %d, want 500", early.Code)
	}
	if !core.ProjectSeen(row.first)("WIDGET") {
		t.Error("the layers around the gate lost the viewer that the short id was read by")
	}
	changed := newSnapshotRow(t)
	read = core.WithRequestViewer(t.Context(), alice)
	if viewer, err := changed.served.RequestViewer(read); err != nil || !viewer.Reads("WIDGET") {
		t.Fatalf("the reading of the short id: %+v, %v", viewer, err)
	}
	testserver.MakeProjectPrivateFor(t, changed.database, changed.deps, "WIDGET", "bob")
	refused := changed.serve("alice", changed.issue, read, func(w http.ResponseWriter, r *http.Request) {
		changed.served.WriteHandlerError(w, r, changed.read(r))
	})
	if refused.Code != http.StatusNotFound {
		t.Errorf("a change between the short id and the batch: %d %s, want 404", refused.Code, refused.Body)
	}
	if !core.ProjectSeen(changed.first)("WIDGET") {
		t.Error("the batch changed the viewer that the layers around the gate read the short id by")
	}
}

func TestATokenSeesTheProjectsThatItListsAfterAShortIDToo(t *testing.T) {
	t.Parallel()
	row := newSnapshotRow(t)
	apitest.CreateTestProject(t, row.handler, "GADGET")
	testserver.MakeProjectPrivate(t, row.database, row.deps, "WIDGET")
	testserver.MakeProjectPrivate(t, row.database, row.deps, "GADGET")
	token := model.Actor{Kind: "session", ID: "s-job", Credential: &model.Credential{Session: "s-job", ProjectScope: cipheroauth.ProjectScopeNamed, Projects: []string{"WIDGET"}}}
	read := core.WithRequestViewer(t.Context(), token)
	before, err := row.served.RequestViewer(read)
	if err != nil || !before.Reads("WIDGET") || before.Reads("GADGET") {
		t.Fatalf("the reading of the short id: %+v, %v, want WIDGET and not GADGET", before, err)
	}
	for name, from := range map[string]context.Context{"after a short id": read, "after a whole id": t.Context()} {
		answered := row.serveTo(token, row.issue, from, func(w http.ResponseWriter, r *http.Request) {
			if err := row.read(r); err != nil {
				t.Errorf("%s, the token's reading: %v", name, err)
			}
			for where, ctx := range map[string]context.Context{"the route": r.Context(), "a layer around the gate": row.first} {
				if viewer, err := row.served.RequestViewer(ctx); err != nil || !slices.Equal(viewer.Sees, before.Sees) || viewer.Restricted != before.Restricted ||
					!core.ProjectSeen(ctx)("WIDGET") || core.ProjectSeen(ctx)("GADGET") {
					t.Errorf("%s, %s gets %+v, %v, want %+v", name, where, viewer, err, before)
				}
			}
			w.WriteHeader(http.StatusOK)
		})
		if answered.Code != http.StatusOK {
			t.Errorf("%s: %d %s, want 200", name, answered.Code, answered.Body)
		}
	}
}

func TestARouteWithoutAnAnswerYetStillRefusesByItself(t *testing.T) {
	t.Parallel()
	row := newSnapshotRow(t)
	row.serve("alice", row.issue, t.Context(), func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		if viewer, err := row.served.RequestViewer(row.first); err != nil || viewer.Person != "alice" {
			t.Errorf("after a refusal before the batch the request reads its viewer itself: %+v, %v", viewer, err)
		}
	})
}
