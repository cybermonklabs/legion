//go:build testhooks

package sight_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const (
	bodyEnters  = "enters layer"
	bodyEnded   = "has its whole body in layer"
	bodyAsks    = "asks for its caller in layer"
	bodyAnswers = "answers in layer"
	bodyHandler = "reaches the handler past layer"
)

type bodyStep struct {
	what   string
	row    int
	read   bool
	status int
}

func (step bodyStep) String() string {
	if step.status != 0 {
		return fmt.Sprintf("%s %d with %d", step.what, step.row, step.status)
	}
	return fmt.Sprintf("%s %d", step.what, step.row)
}

type bodyTrace struct {
	mu      sync.Mutex
	probing bool
	steps   []bodyStep
	row     int
	caller  *core.LazyViewer
	probes  map[int]*core.LazyViewer
	left    map[int]bool
	reads   map[int]bool
	early   map[int]bool
}

type bodyTraceKey struct{}

func traceOf(r *http.Request) *bodyTrace { return r.Context().Value(bodyTraceKey{}).(*bodyTrace) }

func (trace *bodyTrace) note(what string, status int) {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	trace.steps = append(trace.steps, bodyStep{what: what, row: trace.row, status: status, read: trace.caller != nil && trace.caller.Read.Load()})
	if what == bodyEnded {
		for row, caller := range trace.probes {
			trace.early[row] = trace.early[row] || caller != nil && caller.Read.Load()
		}
	}
}

func (trace *bodyTrace) has(what string) bool {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	return slices.ContainsFunc(trace.steps, func(step bodyStep) bool { return step.what == what })
}

func (trace *bodyTrace) enter(row int, r *http.Request) *http.Request {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	trace.row = row
	trace.steps = append(trace.steps, bodyStep{what: bodyEnters, row: row})
	caller, carried := r.Context().Value(core.RequestViewerKey{}).(*core.LazyViewer)
	if carried && trace.probing {
		caller = &core.LazyViewer{Caller: caller.Caller}
		r = r.WithContext(context.WithValue(r.Context(), core.RequestViewerKey{}, caller))
	}
	trace.caller, trace.probes[row] = caller, caller
	return r
}

func (trace *bodyTrace) leave(row int, r *http.Request) {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	if r == nil && trace.left[row] {
		return
	}
	trace.left[row] = true
	probed := []*core.LazyViewer{trace.probes[row]}
	if r != nil {
		carried, _ := r.Context().Value(core.RequestViewerKey{}).(*core.LazyViewer)
		probed = append(probed, carried)
	}
	trace.reads[row] = trace.reads[row] || slices.ContainsFunc(probed, func(caller *core.LazyViewer) bool { return caller != nil && caller.Read.Load() })
}

func (trace *bodyTrace) fault() string {
	ended := slices.IndexFunc(trace.steps, func(step bodyStep) bool { return step.what == bodyEnded })
	if handled := slices.IndexFunc(trace.steps, func(step bodyStep) bool { return step.what == bodyHandler }); handled >= 0 && (ended < 0 || handled < ended) {
		return "its handler runs before the body came"
	}
	if ended < 0 || !trace.steps[ended].read || slices.ContainsFunc(trace.steps[:ended], func(step bodyStep) bool { return step.what == bodyAnswers }) {
		return ""
	}
	if ended+1 == len(trace.steps) {
		return "nothing follows its body"
	}
	next := trace.steps[ended+1]
	unreadable := []int{http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity}
	if next.what == bodyAsks || next.what == bodyAnswers && slices.Contains(unreadable, next.status) {
		return ""
	}
	return next.String() + " by the caller as read before the body came"
}

type tracedAnswer struct {
	http.ResponseWriter
	trace *bodyTrace
}

func (w tracedAnswer) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w tracedAnswer) WriteHeader(status int) {
	if !w.trace.has(bodyAnswers) {
		w.trace.note(bodyAnswers, status)
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w tracedAnswer) Write(data []byte) (int, error) {
	if !w.trace.has(bodyAnswers) {
		w.trace.note(bodyAnswers, http.StatusOK)
	}
	return w.ResponseWriter.Write(data)
}

func tracedLayers() []api.RouteLayerForTest {
	table := api.RouteLayerTableForTest()
	for row := range table {
		wrap := api.RouteLayerWrapForTest(&table[row])
		table[row] = api.RouteLayerWrappedForTest(table[row], func(s *api.ServerForTest, route core.ApiRouteForTest, next http.HandlerFunc) http.HandlerFunc {
			layer := wrap(s, route, func(w http.ResponseWriter, r *http.Request) {
				traceOf(r).leave(row, r)
				next(w, r)
			})
			return func(w http.ResponseWriter, r *http.Request) {
				trace := traceOf(r)
				if _, keyed := w.(*core.KeyedAnswer); !keyed {
					w = tracedAnswer{w, trace}
				}
				layer(w, trace.enter(row, r))
				trace.leave(row, nil)
			}
		})
	}
	return table
}

type tracedBody struct {
	io.Reader
	trace *bodyTrace
	ended bool
}

func (body *tracedBody) Read(p []byte) (int, error) {
	n, err := body.Reader.Read(p)
	if errors.Is(err, io.EOF) && !body.ended {
		body.ended = true
		body.trace.note(bodyEnded, 0)
	}
	return n, err
}

func uploads(route core.ApiRouteForTest) bool {
	return route.Body.Kind == routing.BodyUpload || !route.Decoded() && route.Method == http.MethodPost &&
		(strings.HasSuffix(route.Pattern, "/artifacts") || strings.HasSuffix(route.Pattern, "/versions"))
}

func bodyOf(t *testing.T, route core.ApiRouteForTest) (data []byte, contentType string) {
	t.Helper()
	if !uploads(route) {
		return []byte(testserver.RouteProbeBodyAs(route, "a-session")), "application/json"
	}
	form, contentType, err := apitest.MultipartUpload(map[string]string{"name": "notes.txt", "actor": `{"kind":"session","id":"a-session"}`}, "notes.txt", "text/plain", []byte("Some notes.\n"))
	if err != nil {
		t.Fatal(err)
	}
	return form.Bytes(), contentType
}

type bodyCaller struct {
	name string
	sign func(r *http.Request, target string)
}

func bodyCallers(t *testing.T, rig *testserver.PrivateProjectRig) []bodyCaller {
	t.Helper()
	token := func(name, token string) bodyCaller {
		return bodyCaller{name, func(r *http.Request, target string) {
			signed := rig.Caller.Caller.Signed(t, r.Method, apitest.TestServerURL+target, token)
			r.Header.Set("Authorization", signed.Header.Get("Authorization"))
			r.Header.Set("DPoP", signed.Header.Get("DPoP"))
			r.RemoteAddr = apitest.BrokerTestAddress
		}}
	}
	named := personsToken(lossLimitedMember, cipheroauth.ProjectScopeNamed)(rig.Caller.Jkt)
	named.Projects = []string{veiledProject}
	rig.Broker.Says("a-named-token", named)
	approves := apitest.ApproveOnlyAnswer(rig.Caller.Jkt)
	approves.Person = lossLimitedMember
	rig.Broker.Says("an-approve-only-token", approves)
	rig.Broker.Says("a-daemon-token", testserver.LiveDaemonTokenOf(rig.Caller.Jkt, veiledProject))
	return []bodyCaller{
		{"a full member", func(r *http.Request, _ string) { r.Header.Set("X-Dispatch-User", lossFullMember) }},
		token("the project's daemon", "a-daemon-token"),
		{"a limited member", func(r *http.Request, _ string) { r.Header.Set("X-Dispatch-User", lossLimitedMember) }},
		token("a limited member's token for one project", "a-named-token"),
		token("a limited member's approve-only token", "an-approve-only-token"),
		{"the shared token", func(r *http.Request, _ string) { r.Header.Set("Authorization", "Bearer agent-token") }},
	}
}

type bodyWalk struct {
	gates   *gateWalk
	callers []bodyCaller
	asked   atomic.Pointer[bodyTrace]
	age     time.Duration
}

func newBodyWalk(t *testing.T, version core.ApiVersionForTest) *bodyWalk {
	t.Helper()
	walk := &bodyWalk{gates: newGateWalk(t, version)}
	walk.callers = bodyCallers(t, walk.gates.rig)
	*api.ServerAgeOfCallerReadForTest(walk.gates.rig.Served) = func(time.Duration) time.Duration {
		if trace := walk.asked.Load(); trace != nil {
			trace.note(bodyAsks, 0)
		}
		return walk.age
	}
	return walk
}

func (walk *bodyWalk) each(t *testing.T, target string, probing bool, visit func(route core.ApiRouteForTest, sent string, trace *bodyTrace)) {
	t.Helper()
	rig := walk.gates.rig
	at := slices.IndexFunc(walk.gates.targets, func(to gateTarget) bool { return to.name == target })
	layers := tracedLayers()
	for _, route := range walk.gates.routes {
		if !requestkit.RouteWrites(route) || testserver.MadeUp(route) {
			continue
		}
		served := requestkit.Of(rig.Served.Server).DecideBrokerToken(api.RouteContextForTest(api.ServerThroughLayersForTest(rig.Served, layers,
			testserver.RunningInstead(route, func(w http.ResponseWriter, r *http.Request) {
				traceOf(r).note(bodyHandler, 0)
				w.WriteHeader(http.StatusNoContent)
			}))))
		mux := http.NewServeMux()
		mux.HandleFunc(route.Method+" "+route.Pattern, api.WithMountedRouteForTest(route, core.LoneCRWarnerForTest{}, served))
		path := testserver.ReadOnlyProbePath(route.Pattern)
		if kind := sweepKind(route.Pattern); kind != "" {
			path = sweepPath(route.Pattern, walk.gates.targets[at].ids[kind])
		}
		data, contentType := bodyOf(t, route)
		for _, caller := range walk.callers {
			for _, keyed := range []bool{false, true} {
				trace := &bodyTrace{probing: probing, row: len(layers), probes: map[int]*core.LazyViewer{}, left: map[int]bool{}, reads: map[int]bool{}, early: map[int]bool{}}
				request := httptest.NewRequest(route.Method, path, &tracedBody{Reader: bytes.NewReader(data), trace: trace})
				request.ContentLength = int64(len(data))
				request.Header.Set("Content-Type", contentType)
				caller.sign(request, path)
				sent := fmt.Sprintf("%s %s as %s", route.Method, route.Pattern, caller.name)
				if keyed {
					request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
					sent += " with an Idempotency-Key"
				}
				walk.asked.Store(trace)
				mux.ServeHTTP(httptest.NewRecorder(), request.WithContext(context.WithValue(request.Context(), bodyTraceKey{}, trace)))
				visit(route, sent, trace)
			}
		}
	}
	walk.asked.Store(nil)
}

var readsTheActorOfItsBody = []routing.CallerKind{
	routing.CallerLegionDaemon, routing.CallerRoleHolderDaemon, routing.CallerStepWriter, routing.CallerFollower,
	routing.CallerSubscriptionRemover, routing.CallerNamedSession, routing.CallerIssuePlan,
}

func layersFlagged(flags ...api.ViewerLayerForTest) []int {
	var rows []int
	table := api.RouteLayerTableForTest()
	for row := range table {
		if slices.Contains(flags, api.RouteLayerViewerForTest(&table[row])) {
			rows = append(rows, row)
		}
	}
	return rows
}

// TestEachV1LayerAsksForItsCallerOnceTheBodyCame and its twin for v2 send each write of the route table with a body, and
// take the read of its caller for an old one. No handler runs before the body has come, and the layer in which the body ends
// asks for the caller again before it answers by the caller or goes on. Then each layer gets a caller that nobody has read: a
// layer that reads it has its flag, and what the late caller gate reads, a flagged layer further out has refused already.
func TestEachV1LayerAsksForItsCallerOnceTheBodyCame(t *testing.T) {
	t.Parallel()
	holdLayersToTheBody(t, core.ApiV1)
}

func TestEachV2LayerAsksForItsCallerOnceTheBodyCame(t *testing.T) {
	t.Parallel()
	holdLayersToTheBody(t, core.ApiV2)
}

func holdLayersToTheBody(t *testing.T, version core.ApiVersionForTest) {
	walk := newBodyWalk(t, version)
	late := layersFlagged(api.ViewerRepeatedForTest)
	if len(late) != 1 {
		t.Fatalf("the layers %v only repeat what another one judged, want the late caller gate alone", late)
	}

	walk.age = time.Minute
	inLateGate, want := map[string]bool{}, map[string]bool{}
	walk.each(t, veiledProject, false, func(route core.ApiRouteForTest, sent string, trace *bodyTrace) {
		name := route.Method + " " + route.Pattern
		if !route.Decoded() && slices.Contains(readsTheActorOfItsBody, route.Caller.Kind) {
			want[name] = true
		}
		for _, step := range trace.steps {
			if step.what == bodyEnded && step.row == late[0] {
				inLateGate[name] = true
			}
		}
		if fault := trace.fault(); fault != "" {
			t.Errorf("%s: %s: %v", sent, fault, trace.steps)
		}
	})
	for name := range want {
		if !inLateGate[name] {
			t.Errorf("%s: no caller's body ended in the late caller gate, which reads the body's actor", name)
		}
	}
	t.Logf("the body of %d routes ended in the late caller gate, and %d routes read its actor there", len(inLateGate), len(want))

	walk.age = 0
	readers, lateReaders := map[int]map[string]string{}, map[string]bool{}
	walk.each(t, veiledProject, true, func(route core.ApiRouteForTest, sent string, trace *bodyTrace) {
		name := route.Method + " " + route.Pattern
		for row, read := range trace.reads {
			if !read {
				continue
			}
			if readers[row] == nil {
				readers[row] = map[string]string{}
			}
			readers[row][name] = sent
			if row == late[0] {
				lateReaders[name] = true
			}
		}
		answered := slices.IndexFunc(trace.steps, func(step bodyStep) bool { return step.what == bodyAnswers })
		ended := slices.IndexFunc(trace.steps, func(step bodyStep) bool { return step.what == bodyEnded })
		for _, row := range layersFlagged(api.ViewerAfterBodyForTest) {
			if trace.early[row] && (answered < 0 || answered > ended) {
				t.Errorf("%s: layer %d reads its caller before the body came: %v", sent, row, trace.steps)
			}
		}
	})
	for _, row := range layersFlagged(api.ViewerNoneForTest) {
		if len(readers[row]) != 0 {
			t.Errorf("layer %d reads its caller and has no flag, on %d routes: %v", row, len(readers[row]), slices.Sorted(maps.Values(readers[row])))
		}
	}

	walk.each(t, secretProject, true, func(route core.ApiRouteForTest, sent string, trace *bodyTrace) {
		if lateReaders[route.Method+" "+route.Pattern] && slices.ContainsFunc(trace.steps, func(step bodyStep) bool { return step.what == bodyEnters && step.row == late[0] }) {
			t.Errorf("%s: the late caller gate judges a caller who does not see the target, and no layer further out refused them: %v", sent, trace.steps)
		}
	})
	t.Logf("the late caller gate reads its caller on %d routes", len(lateReaders))
}
