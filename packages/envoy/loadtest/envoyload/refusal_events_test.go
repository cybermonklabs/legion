package envoyload

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/shapetest"
	"github.com/sjawhar/envoy/listenerwire"
)

// docsRefusalCauses is each cause docs/architecture.md lists between the markers of its section
// "Registration refusals", in the docs' order.
func docsRefusalCauses(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "architecture.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	begin, end := strings.Index(text, "<!-- registration-refusal-causes:begin -->"), strings.Index(text, "<!-- registration-refusal-causes:end -->")
	if begin < 0 || end < begin {
		t.Fatal("docs/architecture.md holds no refusal causes between the markers of \"Registration refusals\"")
	}
	var causes []string
	for line := range strings.Lines(text[begin:end]) {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "- `")
		if !ok {
			continue
		}
		cause, _, ok := strings.Cut(rest, "`")
		if !ok || cause == "" {
			t.Fatalf("a refusal cause item names no cause: %s", line)
		}
		causes = append(causes, cause)
	}
	if len(causes) == 0 {
		t.Fatal("docs/architecture.md lists no refusal cause between its markers")
	}
	return causes
}

func TestEveryRefusalCauseOfTheDocsHasAMaker(t *testing.T) {
	t.Parallel()
	causes := docsRefusalCauses(t)
	for _, cause := range causes {
		maker, ok := refusalMakers[cause]
		switch {
		case !ok:
			t.Errorf("the refusal cause %s of docs/architecture.md has no maker", cause)
		case maker.cause != cause:
			t.Errorf("the maker filed under %s makes %s", cause, maker.cause)
		case !slices.Contains(refusalRoutes, maker.route):
			t.Errorf("the maker of %s takes the route %q, not one of %v", cause, maker.route, refusalRoutes)
		case maker.status < 400 || maker.status > 599:
			t.Errorf("the maker of %s waits for the answer %d, not a refusal", cause, maker.status)
		case maker.make == nil:
			t.Errorf("the maker of %s makes nothing", cause)
		}
	}
	for cause := range refusalMakers {
		if !slices.Contains(causes, cause) {
			t.Errorf("the maker of %s makes a cause docs/architecture.md does not list", cause)
		}
	}
	if kind, ok := RegisteredEventMakers()[registrationRefusalEvent]; !ok || kind != "event" {
		t.Errorf("events.go's registry holds %s as %q, want an event", registrationRefusalEvent, kind)
	}
}

// fakeRefusalActions is a session driver with the refusal extension and nothing else: it answers
// each registration at the event's listener (target) with what answer gives it and every other
// request, a maker's setup, 200; it holds a broker stand-in of its own and an authorization whose
// reloads it keeps.
type fakeRefusalActions struct {
	Sessions
	target   string
	answer   func(r *http.Request, body []byte) (int, string)
	standIn  *BrokerStandIn
	auth     AuthClusterSpec
	reloads  []AuthClusterSpec
	requests []fakeRefusalRequest
	refusals []fakeRefusalRequest
	started  []string
	tags     []string
}

type fakeRefusalRequest struct {
	instance string
	request  *http.Request
	body     []byte
}

func (f *fakeRefusalActions) ListenerRequest(ctx context.Context, instance string, build func(listenerURL, bearer string) (*http.Request, error)) (RefusalAnswer, error) {
	if !slices.Contains([]string{"listener-a", "edge-a", "listener-b"}, instance) {
		return RefusalAnswer{}, errors.New("no such generation")
	}
	r, err := build("http://"+instance+".invalid", "the-bearer")
	if err != nil {
		return RefusalAnswer{}, err
	}
	var body []byte
	if r.Body != nil {
		if body, err = io.ReadAll(r.Body); err != nil {
			return RefusalAnswer{}, err
		}
	}
	request := fakeRefusalRequest{instance, r, body}
	f.requests = append(f.requests, request)
	if instance != f.target || r.URL.Path != refusalSubscribePath {
		return RefusalAnswer{At: time.Now().UTC(), Status: http.StatusOK, Body: `{}`}, nil
	}
	f.refusals = append(f.refusals, request)
	status, text := f.answer(r, body)
	return RefusalAnswer{At: time.Now().UTC(), Status: status, Body: text}, nil
}

func (f *fakeRefusalActions) ListenerBuildTags(instance string) ([]string, error) {
	if !slices.Contains([]string{"listener-a", "edge-a", "listener-b"}, instance) {
		return nil, errors.New("no such generation")
	}
	return f.tags, nil
}

func (f *fakeRefusalActions) ChangeBrokerStandIn(change func(*BrokerStandIn) error) error {
	return change(f.standIn)
}

func (f *fakeRefusalActions) ReloadAuthorization(_ context.Context, change func(AuthClusterSpec) (AuthClusterSpec, error)) (AuthClusterSpec, error) {
	before := f.auth
	next, err := change(before)
	if err != nil {
		return before, err
	}
	f.auth = next
	f.reloads = append(f.reloads, next)
	return before, nil
}

type fakeRefusalReplicas struct {
	ReplicaController
	f *fakeRefusalActions
}

func (r fakeRefusalReplicas) StartReplacement(_ context.Context, old ReplicaProcess, id string) (ReplicaProcess, error) {
	r.f.started = append(r.f.started, "start "+id)
	return ReplicaProcess{MachineID: old.MachineID, InstanceID: id}, nil
}
func (r fakeRefusalReplicas) WaitReady(context.Context, ReplicaProcess) error {
	r.f.started = append(r.f.started, "ready")
	return nil
}
func (r fakeRefusalReplicas) SIGTERM(_ context.Context, p ReplicaProcess) error {
	r.f.started = append(r.f.started, "sigterm "+p.InstanceID)
	return nil
}
func (r fakeRefusalReplicas) Wait(_ context.Context, p ReplicaProcess) (ReplicaWaitResult, error) {
	r.f.started = append(r.f.started, "wait "+p.InstanceID)
	return ReplicaWaitResult{InstanceID: p.InstanceID, Signal: "terminated"}, nil
}

// refusalTestAuth is an authorization holding a listener generation, an edge generation and a
// session, as a run's.
func refusalTestAuth(t *testing.T) AuthClusterSpec {
	t.Helper()
	listener, err := NewListenerGenerationUser("listener-a", "machine-a", "password")
	if err != nil {
		t.Fatal(err)
	}
	edge, err := NewEdgeGenerationUser("edge-a", "machine-e", []string{workloadProject}, "password")
	if err != nil {
		t.Fatal(err)
	}
	return AuthClusterSpec{Users: append([]AuthUserSpec{listener, edge}, NewHarnessUsers("password", false)...)}
}

// refusalTestStandIn is a broker stand-in serving the run's own identities.
func refusalTestStandIn(t *testing.T) *BrokerStandIn {
	t.Helper()
	standIn, err := NewBrokerStandIn(BrokerStandInConfig{BearerToken: "the-bearer", Identities: map[string]oauthwire.Introspection{},
		ProjectRepos: map[string][]string{workloadProject: {"example/load"}}})
	if err != nil {
		t.Fatal(err)
	}
	return standIn
}

// refusalEvent is the scheduled registration_refusal of cause, sent to the generation that cause's
// maker names in a run.
func refusalEvent(cause string, count int) ScheduledEvent {
	params := map[string]any{"cause": cause, "count": count, "listener": "listener-a"}
	switch {
	case refusalMakers[cause].edge:
		params["listener"], params["claim_listener"] = "edge-a", "listener-a"
	case refusalMakers[cause].route == refusalAtStart:
		params["listener"], params["machine_id"] = "listener-b", "machine-b"
	}
	return ScheduledEvent{Name: registrationRefusalEvent, Phase: "refusals", Params: params}
}

// refusalFixture is an event context whose sessions driver carries the refusal extension, answering
// each request with the status the maker of cause waits for.
func refusalFixture(t *testing.T, cause string) (*EventContext, *fakeRefusalActions) {
	t.Helper()
	event := refusalEvent(cause, 1)
	f := &fakeRefusalActions{auth: refusalTestAuth(t), standIn: refusalTestStandIn(t), target: event.Params["listener"].(string), tags: []string{refusalBuildTag}}
	maker := refusalMakers[cause]
	f.answer = func(*http.Request, []byte) (int, string) { return maker.status, `{"error":"refused"}` }
	e := &EventContext{Sessions: f, SettleBound: time.Second, Sleep: func(context.Context, time.Duration) error { return nil },
		Replicas:          []ReplicaProcess{{MachineID: "machine-b", InstanceID: "listener-b-old"}},
		ReplicaController: fakeRefusalReplicas{f: f}}
	return e, f
}

func refusalAnswers(t *testing.T, record EventRecord) []RefusalAnswer {
	t.Helper()
	answers, ok := record.Fields["answers"].([]RefusalAnswer)
	if !ok {
		t.Fatalf("the record's answers are %T", record.Fields["answers"])
	}
	return answers
}

func TestEachRefusalMakerSendsItsCountAndRecordsEachAnswer(t *testing.T) {
	t.Parallel()
	for _, cause := range docsRefusalCauses(t) {
		maker := refusalMakers[cause]
		if maker.route == refusalAtStart {
			// The start's maker registers until the gate opens (TestTheNotReadyMakerRegistersAtAStartingGeneration).
			continue
		}
		t.Run(cause, func(t *testing.T) {
			t.Parallel()
			e, f := refusalFixture(t, cause)
			before := f.auth
			record, err := RunEvent(context.Background(), e, refusalEvent(cause, 3))
			if err != nil {
				t.Fatalf("the maker failed: %v", err)
			}
			if record.Outcome != "made" || record.Fields["cause"] != cause || record.Fields["route"] != string(maker.route) {
				t.Errorf("record %+v", record)
			}
			answers := refusalAnswers(t, record)
			if len(answers) != 3 || len(f.refusals) != 3 {
				t.Errorf("%d answers recorded of %d registrations at the listener, want 3", len(answers), len(f.refusals))
			}
			for _, a := range answers {
				if a.Status != maker.status || a.Body == "" || a.At.IsZero() {
					t.Errorf("answer %+v", a)
				}
			}
			for _, r := range f.requests {
				if maker.fault != (r.request.Header.Get(refusalFaultHeader) == cause) {
					t.Errorf("a request of the maker of %s carries the fault header %q", cause, r.request.Header.Get(refusalFaultHeader))
				}
			}
			switch last := len(f.reloads) - 1; {
			case maker.route != refusalByReload && last >= 0:
				t.Errorf("the maker of %s, on the route %s, reloaded the authorization", cause, maker.route)
			case maker.route == refusalByReload && (last < 1 || last%2 != 1 || !slices.EqualFunc(f.reloads[last].Users, before.Users, authUsersEqual)):
				t.Errorf("the maker of %s reloaded %d times and left the authorization changed", cause, len(f.reloads))
			}
			if answer, ok := f.standIn.Answer("absent"); !ok || answer.Active {
				t.Errorf("the maker of %s left the stand-in out or answering an unknown token", cause)
			}
		})
	}
}

func authUsersEqual(a, b AuthUserSpec) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// subscribeBody is the registration a request carries, and whether it carries one that decodes.
func subscribeBody(body []byte) (listenerwire.SubscribeRequest, bool) {
	var registration listenerwire.SubscribeRequest
	return registration, json.Unmarshal(body, &registration) == nil
}

func TestEachRequestMakerSendsTheShapeItsCauseRefuses(t *testing.T) {
	t.Parallel()
	for cause, check := range map[string]func(r fakeRefusalRequest) bool{
		"method": func(r fakeRefusalRequest) bool { return r.request.Method != http.MethodPost },
		"content_type_not_json": func(r fakeRefusalRequest) bool {
			return len(r.body) > 0 && r.request.Header.Get("Content-Type") != "application/json"
		},
		"body_too_large": func(r fakeRefusalRequest) bool { return len(r.body) > refusalBodyLimit },
		"invalid_json": func(r fakeRefusalRequest) bool {
			return r.request.Header.Get("Content-Type") == "application/json" && !json.Valid(r.body)
		},
		"session_id_missing": func(r fakeRefusalRequest) bool { b, ok := subscribeBody(r.body); return ok && b.SessionID == "" },
		"port":               func(r fakeRefusalRequest) bool { b, ok := subscribeBody(r.body); return ok && b.Port > 0 },
		"not_requested": func(r fakeRefusalRequest) bool {
			b, ok := subscribeBody(r.body)
			return ok && b.SessionID != "" && (b.Delivery == nil || !b.Delivery.Consumer)
		},
		"invalid_session_id": func(r fakeRefusalRequest) bool {
			b, ok := subscribeBody(r.body)
			return ok && strings.Contains(b.SessionID, ".")
		},
		"too_large": func(r fakeRefusalRequest) bool {
			// No wider than the largest registration production makes: the listener weighs each
			// pair of a filter's subjects (bus.ReduceFilterSubjects), so tens of thousands of short
			// topics outlast the maker's 10-second wait for the answer.
			b, ok := subscribeBody(r.body)
			return ok && len(strings.Join(b.Topics, " ")) > refusalFilterBytes && len(r.body) < refusalBodyLimit &&
				len(b.Topics) <= len(shapetest.Planned("legion-controller", "ses_largest_holder"))
		},
		"unauthorized": func(r fakeRefusalRequest) bool {
			return strings.HasPrefix(r.request.Header.Get("Authorization"), "Bearer ") && r.request.Header.Get("Authorization") != "Bearer the-bearer"
		},
		"edge_credential_refused": func(r fakeRefusalRequest) bool {
			return r.instance == "edge-a" && r.request.Header.Get("Authorization") == "Bearer the-bearer"
		},
		"host_not_allowed": func(r fakeRefusalRequest) bool { return r.request.Host != "" && r.request.Host != r.request.URL.Host },
		"identity_issuer_unavailable": func(r fakeRefusalRequest) bool {
			raw, ok := strings.CutPrefix(r.request.Header.Get("Authorization"), "Bearer ")
			return ok && strings.Count(raw, ".") == 2
		},
		"token_refused": func(r fakeRefusalRequest) bool {
			return strings.HasPrefix(r.request.Header.Get("Authorization"), "DPoP ") && r.request.Header.Get("DPoP") != ""
		},
		"session_not_bound": func(r fakeRefusalRequest) bool {
			b, ok := subscribeBody(r.body)
			return ok && strings.HasPrefix(r.request.Header.Get("Authorization"), "DPoP ") && b.SessionID != ""
		},
		"topic_not_in_project": func(r fakeRefusalRequest) bool {
			b, ok := subscribeBody(r.body)
			return ok && r.instance == "edge-a" && slices.ContainsFunc(b.Topics, func(topic string) bool { return strings.HasPrefix(topic, "notifications.agent.") })
		},
		"repository_not_in_project": func(r fakeRefusalRequest) bool {
			b, ok := subscribeBody(r.body)
			return ok && r.instance == "edge-a" && slices.ContainsFunc(b.Topics, func(topic string) bool { return strings.HasPrefix(topic, "notifications.github.") })
		},
	} {
		t.Run(cause, func(t *testing.T) {
			t.Parallel()
			e, f := refusalFixture(t, cause)
			if _, err := RunEvent(context.Background(), e, refusalEvent(cause, 2)); err != nil {
				t.Fatal(err)
			}
			if len(f.refusals) != 2 {
				t.Fatalf("%d registrations at the listener, want 2", len(f.refusals))
			}
			for _, r := range f.refusals {
				if !check(r) {
					t.Errorf("the maker of %s sent %s %s with %s and %d bytes: no shape that cause refuses", cause, r.request.Method, r.request.URL, r.request.Header, len(r.body))
				}
			}
		})
	}
}

func TestEachStandInMakerChangesTheAnswerOnlyForItsOwnToken(t *testing.T) {
	t.Parallel()
	for cause, check := range map[string]func(oauthwire.Introspection, bool) bool{
		"token_not_active": func(a oauthwire.Introspection, ok bool) bool { return ok && !a.Active },
		"membership_held":  func(a oauthwire.Introspection, ok bool) bool { return ok && a.Active && a.Held },
		"membership_lapsed": func(a oauthwire.Introspection, ok bool) bool {
			return ok && a.Active && !a.Held && a.NotHeldUntil > 0 && a.NotHeldUntil < time.Now().Unix()
		},
		"token_not_admitted": func(a oauthwire.Introspection, ok bool) bool {
			return ok && a.Active && !slices.Contains(a.Projects, workloadProject)
		},
		"broker_unreachable":   func(_ oauthwire.Introspection, ok bool) bool { return !ok },
		"repositories_unknown": func(_ oauthwire.Introspection, ok bool) bool { return !ok },
	} {
		t.Run(cause, func(t *testing.T) {
			t.Parallel()
			e, f := refusalFixture(t, cause)
			var seen []bool
			f.answer = func(r *http.Request, body []byte) (int, string) {
				token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "DPoP ")
				answer, ok := f.standIn.Answer(token)
				b, _ := subscribeBody(body)
				seen = append(seen, check(answer, ok) && (!ok || !answer.Active || answer.Session == b.SessionID))
				return refusalMakers[cause].status, `{"error":"refused"}`
			}
			if _, err := RunEvent(context.Background(), e, refusalEvent(cause, 2)); err != nil {
				t.Fatal(err)
			}
			if len(seen) != 2 || slices.Contains(seen, false) {
				t.Errorf("the stand-in answered the refused requests' tokens %v, want the change of %s at each", seen, cause)
			}
		})
	}
}

func TestEachReloadMakerRefusesOnlyItsListenersSubjects(t *testing.T) {
	t.Parallel()
	for cause, subject := range map[string]string{
		"token_check_failed":      "$KV.envoy_dpop_proofs.>",
		"known_record_unreadable": KnownSessionReadSubjects()[0],
		"edge_bus_unavailable":    EdgeReleaseWriteSubjects()[0],
		"no_grant":                SessionConsumerCreateSubjects()[0],
		"registry_unavailable":    "$KV.envoy_sessions.>",
		"store_unavailable":       InterestPutSubjects()[0],
		"answer_store_error":      "$KV.envoy_known_sessions.>",
	} {
		t.Run(cause, func(t *testing.T) {
			t.Parallel()
			e, f := refusalFixture(t, cause)
			target := "listener-a"
			if refusalMakers[cause].edge {
				target = "edge-a"
			}
			var denied []bool
			f.answer = func(*http.Request, []byte) (int, string) {
				for _, u := range f.auth.Users {
					denies := slices.Contains(u.Permissions.PublishDeny, subject)
					if denies != (u.InstanceID == target) {
						denied = append(denied, false)
						return http.StatusOK, `{}`
					}
				}
				denied = append(denied, true)
				return refusalMakers[cause].status, `{"error":"refused"}`
			}
			if _, err := RunEvent(context.Background(), e, refusalEvent(cause, 2)); err != nil {
				t.Fatal(err)
			}
			if len(denied) != 2 || slices.Contains(denied, false) {
				t.Errorf("at each request the authorization refused %s to the target alone: %v", subject, denied)
			}
		})
	}
}

// readyStartReplicas starts a generation as the run does: its start returns only once the
// generation is ready, here once its gate has opened, or a second after the start where no
// registration opens it, so a maker that registers only after the start sees the gate open.
type readyStartReplicas struct {
	fakeRefusalReplicas
	open  <-chan struct{}
	ready *atomic.Bool
}

func (r readyStartReplicas) StartReplacement(ctx context.Context, old ReplicaProcess, id string) (ReplicaProcess, error) {
	select {
	case <-r.open:
	case <-time.After(time.Second):
	}
	r.ready.Store(true)
	return r.fakeRefusalReplicas.StartReplacement(ctx, old, id)
}

func TestTheNotReadyMakerRegistersAtAStartingGeneration(t *testing.T) {
	t.Parallel()
	e, f := refusalFixture(t, "not_ready")
	open, ready := make(chan struct{}), &atomic.Bool{}
	e.ReplicaController = readyStartReplicas{fakeRefusalReplicas{f: f}, open, ready}
	refused := 0
	f.answer = func(*http.Request, []byte) (int, string) {
		if ready.Load() || refused == 2 {
			return http.StatusBadRequest, `{"error":"port is not supported"}`
		}
		if refused++; refused == 2 {
			close(open)
		}
		return http.StatusServiceUnavailable, `{"error":"service starting"}`
	}
	record, err := RunEvent(context.Background(), e, refusalEvent("not_ready", 2))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"start listener-b", "ready", "sigterm listener-b", "wait listener-b"}; !slices.Equal(f.started, want) {
		t.Errorf("replica calls %v, want %v", f.started, want)
	}
	if got := refusalAnswers(t, record); len(got) != 3 || got[2].Status != http.StatusBadRequest {
		t.Errorf("answers %+v, want the two while starting and the first once the gate opened", got)
	}
	e, f = refusalFixture(t, "not_ready")
	f.answer = func(*http.Request, []byte) (int, string) {
		return http.StatusBadRequest, `{"error":"port is not supported"}`
	}
	if record, err := RunEvent(context.Background(), e, refusalEvent("not_ready", 1)); err == nil || record.Outcome != "failed" {
		t.Errorf("a start whose gate was open at the first answer made %+v, %v", record.Outcome, err)
	}
}

func TestARefusalMakerFailsOnAnotherAnswerOrWithoutTheExtension(t *testing.T) {
	t.Parallel()
	e, f := refusalFixture(t, "port")
	f.answer = func(*http.Request, []byte) (int, string) { return http.StatusOK, `{}` }
	record, err := RunEvent(context.Background(), e, refusalEvent("port", 2))
	if err == nil || record.Outcome != "failed" || len(refusalAnswers(t, record)) != 1 {
		t.Errorf("a registration answered 200 made %s with %v and its answers %v", record.Outcome, err, record.Fields["answers"])
	}

	e, f = refusalFixture(t, "store_unavailable")
	before := f.auth
	f.answer = func(*http.Request, []byte) (int, string) { return http.StatusOK, `{}` }
	if _, err := RunEvent(context.Background(), e, refusalEvent("store_unavailable", 1)); err == nil {
		t.Error("a reload maker answered 200 passed")
	}
	if !slices.EqualFunc(f.auth.Users, before.Users, authUsersEqual) {
		t.Error("a reload maker that failed left the authorization changed")
	}

	e, f = refusalFixture(t, "consumer_error")
	f.tags = []string{faultBuildTag}
	if _, err := RunEvent(context.Background(), e, refusalEvent("consumer_error", 1)); err == nil || !strings.Contains(err.Error(), refusalBuildTag) || len(f.requests) > 0 {
		t.Errorf("a fault cause at a listener built with %v, without %s, was made (%v) with %d requests", f.tags, refusalBuildTag, err, len(f.requests))
	}

	e = &EventContext{Sessions: plainSessions{}}
	record, err = RunEvent(context.Background(), e, refusalEvent("port", 1))
	if err == nil || !strings.Contains(err.Error(), "RefusalActions") || record.Outcome != "failed" {
		t.Errorf("a session driver without the refusal extension made %s: %v", record.Outcome, err)
	}
	for name, params := range map[string]map[string]any{
		"no cause":                          {"listener": "listener-a"},
		"an unknown cause":                  {"cause": "other", "listener": "listener-a"},
		"no listener":                       {"cause": "port"},
		"an edge cause without its project": {"cause": "topic_not_in_project", "listener": "edge-a"},
	} {
		e, _ := refusalFixture(t, "port")
		if _, err := RunEvent(context.Background(), e, ScheduledEvent{Name: registrationRefusalEvent, Params: params}); err == nil {
			t.Errorf("%s was made", name)
		}
	}
}

// plainSessions is a session driver without the refusal extension.
type plainSessions struct{ Sessions }
