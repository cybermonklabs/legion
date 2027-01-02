package legionregistry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/listener/answer"
	"github.com/sjawhar/envoy/internal/listener/legionregistrytest"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/pace"
)

const v1BodyLimit = 4 << 20

func TestABatchFailureAnswersItsOwnStatusWithWhatItWrote(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		cause  error
		status int
		retry  string
		code   string
	}{
		{"a key NATS refuses", fmt.Errorf("write legion agent key role.x: %w", bus.ErrInvalidSubject), http.StatusBadRequest, "", ""},
		{"a key too long", fmt.Errorf("write legion agent key role.x: %w", bus.ErrTooLarge), http.StatusRequestEntityTooLarge, "", ""},
		{"a session another write claimed", &legionagents.ConflictError{SessionID: "ses-raced", Issue: "INFRA-448", Role: "tester"}, http.StatusConflict, "", ""},
		{"a write the bucket did not answer", errors.New("nats: timeout"), http.StatusServiceUnavailable, "1", listenerwire.CodeBusUnanswered},
		{"a key that moved under each claim", fmt.Errorf("claim legion agent ses-raced: %w", natsgo.ErrKeyRevisionMismatch), http.StatusServiceUnavailable, "1", listenerwire.CodeStoreConflict},
	} {
		recorder := httptest.NewRecorder()
		writeLegionAgentError(recorder, &legionagents.PartialWriteError{Written: 2, Total: 3, Err: &legionagents.BatchError{Index: 2, Err: tc.cause}})
		failure := legionregistrytest.Decode[legionAgentBatchFailure](t, recorder.Body.String())
		if recorder.Code != tc.status || recorder.Header().Get("Retry-After") != tc.retry {
			t.Fatalf("%s: %d (Retry-After %q) %s, want %d (Retry-After %q)", tc.name, recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String(), tc.status, tc.retry)
		}
		if failure.Code != tc.code {
			t.Fatalf("%s: the answer's code is %q, want %q", tc.name, failure.Code, tc.code)
		}
		if failure.Written != 2 || !strings.Contains(failure.Error, "wrote 2 of 3 legion agents, then entries[2]: "+tc.cause.Error()) {
			t.Fatalf("%s: body %s, want written 2 and the failed entry's cause", tc.name, recorder.Body.String())
		}
	}
}

func TestTheAgentRegistryNamesAMissingBucketAgainEachMinute(t *testing.T) {
	t.Parallel()
	const watched = 5 * time.Minute
	for _, row := range []struct {
		name    string
		cause   error
		repeats bool
	}{
		{"a missing bucket", natsgo.ErrBucketNotFound, true},
		{"a refused open, which is no missing bucket", natsgo.ErrPermissionViolation, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				logs := &cmdtest.LockedBuffer{}
				start := time.Now()
				var named []time.Duration
				lines := func() int { return strings.Count(logs.String(), "legion agent registry unavailable") }
				registry := startLegionAgentRegistry(nil, logging.NewWithWriter("test", logs), func(context.Context, *natsgo.Conn) (*legionagents.Store, error) {
					return nil, row.cause
				}, legionAgentRetryFirstWait, legionAgentRetryMaxWait)
				defer registry.stop()
				for written := 0; time.Since(start) <= watched; synctest.Sleep(time.Second) {
					if got := lines(); got > written {
						written = got
						named = append(named, time.Since(start))
					}
				}
				if !row.repeats {
					if !slices.Equal(named, []time.Duration{0}) {
						t.Fatalf("the registry named the refusal at %v, want once, at its first open", named)
					}
					return
				}
				last := time.Duration(0)
				for _, at := range append(named, watched) {
					if at-last > pace.MissingStoreLine {
						t.Fatalf("the registry named the missing bucket at %v over %s, want no two lines further apart than %s", named, watched, pace.MissingStoreLine)
					}
					last = at
				}
				if most := int(2*watched/pace.MissingStoreLine) + 1; len(named) == 0 || named[0] != 0 || len(named) > most {
					t.Fatalf("the registry named the missing bucket at %v, want its first line at its first open and at most %d lines", named, most)
				}
			})
		})
	}
}

func TestClosingALegionAgentRegistryDoesNotWaitForAnOpenUnderWay(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		var opens atomic.Int32
		inOpen := make(chan struct{})
		release := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		registry := startLegionAgentRegistry(nil, logging.NewWithWriter("test", &cmdtest.LockedBuffer{}), func(context.Context, *natsgo.Conn) (*legionagents.Store, error) {
			if opens.Add(1) == 2 {
				close(inOpen)
				<-release
			}
			return nil, errors.New("nats: timeout")
		}, 10*time.Millisecond, 40*time.Millisecond)
		defer registry.stop()
		defer unblock()
		testwait.Receive(t, "the retry to start its second open", inOpen)

		testwait.Returns(t, "registry close to return while its open is still blocked", func() {
			registry.Close(context.Background())
		})
		unblock()
		testwait.Receive(t, "the retry to end once its open returns", registry.retried)
		if n := opens.Load(); n != 2 {
			t.Fatalf("the registry opened %d times, want no open after close", n)
		}
	})
}

func newLegionAgentRegistry(store *legionagents.Store) *Registry {
	r := &Registry{}
	r.state.Store(&legionAgentState{store: store})
	return r
}

type registryListener struct {
	*legionregistrytest.Listener
	client   *bus.Client
	registry *Registry
}

func newRegistryListener(t *testing.T, client *bus.Client) *registryListener {
	t.Helper()
	agents, err := legionagents.Open(t.Context(), client.Conn, legionagents.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the legion agent registry: %v", err)
	}
	l := &registryListener{Listener: &legionregistrytest.Listener{Bucket: legionregistrytest.OpenBucket(t, client.Conn)}, client: client}
	l.serve(newLegionAgentRegistry(agents))
	return l
}

func (l *registryListener) serve(registry *Registry) {
	routes := http.NewServeMux()
	registry.Register(answer.Routes{Mux: routes}, "", logging.New("test"))
	l.registry, l.Routes = registry, routes
}

func (l *registryListener) ofIssue(t *testing.T, issue string) []string {
	t.Helper()
	keys, err := l.Bucket.Keys()
	if err != nil && !errors.Is(err, natsgo.ErrNoKeysFound) {
		t.Fatalf("list the registry's keys: %v", err)
	}
	var ids []string
	for _, key := range keys {
		if id, found := strings.CutPrefix(key, "issue."+issue+"."); found {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

func (l *registryListener) held() *legionagents.Store { return l.registry.state.Load().store }

// If this test fails because it is brittle, delete it.
func TestLegionAgentRoutesRefuseMovingASession(t *testing.T) {
	t.Parallel()
	l := newRegistryListener(t, parttest.Client(t))
	l.Want(t, http.StatusOK, http.MethodPut, "/v1/legion/agents/sessions/ses-tester", legionregistrytest.Entry("ses-tester", "INFRA-448", "tester", "2026-10-26T03:15:00Z"))
	got := l.Want(t, http.StatusConflict, http.MethodPut, "/v1/legion/agents/sessions/ses-tester", legionregistrytest.Entry("ses-tester", "INFRA-449", "tester", "2026-10-26T03:15:00Z"))
	if strings.TrimSpace(got) != `{"error":"legion agent ses-tester is recorded for INFRA-448 tester"}` {
		t.Fatalf("409 body = %s", got)
	}
	got = l.Want(t, http.StatusConflict, http.MethodPut, "/v1/legion/agents", `{"entries":[`+
		legionregistrytest.Entry("ses-reviewer", "INFRA-448", "reviewer", "2026-10-26T04:00:00Z")+`,`+
		legionregistrytest.Entry("ses-tester", "INFRA-448", "reviewer", "2026-10-26T03:15:00Z")+`]}`)
	if !strings.Contains(got, "entries[1]: legion agent ses-tester is recorded for INFRA-448 tester") {
		t.Fatalf("batch 409 body = %s", got)
	}
	if ids := l.ofIssue(t, "INFRA-448"); !slices.Equal(ids, []string{"ses-tester"}) {
		t.Fatalf("after the refusals INFRA-448 lists %v, want the tester alone", ids)
	}
	if ids := l.ofIssue(t, "INFRA-449"); len(ids) != 0 {
		t.Fatalf("the refused move listed %v under INFRA-449", ids)
	}
}

func TestALegionAgentRegistryWhoseFirstOpenFailsServesOnceItsRetryOpensIt(t *testing.T) {
	t.Parallel()
	l := newRegistryListener(t, parttest.Client(t))
	store := l.held()
	entry := legionregistrytest.Entry("ses-tester", "INFRA-448", "tester", "2026-10-26T03:15:00Z")
	var opens atomic.Int32
	logs := &cmdtest.LockedBuffer{}
	testwait.Bubble(t, func(t testing.TB) {
		fourthOpen := make(chan struct{})
		var failing atomic.Bool
		failing.Store(true)
		registry := startLegionAgentRegistry(l.client.Conn, logging.NewWithWriter("test", logs), func(context.Context, *natsgo.Conn) (*legionagents.Store, error) {
			if opens.Add(1) == 4 {
				close(fourthOpen)
			}
			if failing.Load() {
				return nil, errors.New("nats: timeout")
			}
			return store, nil
		}, 10*time.Millisecond, 40*time.Millisecond)
		defer registry.Close(context.Background())
		l.serve(registry)

		testwait.Receive(t, "the registry to reach its fourth open without a reconnect", fourthOpen)
		body := l.Want(t, http.StatusServiceUnavailable, http.MethodPut, "/v1/legion/agents/sessions/ses-tester", entry)
		if !strings.Contains(body, "envoy: the legion agent registry is unavailable: could not open the legion_agents bucket (a missing grant is the usual cause): nats: timeout") {
			t.Fatalf("the 503 = %s, want it to name the failed open", body)
		}
		var failure listenerwire.APIError
		if err := json.Unmarshal([]byte(body), &failure); err != nil || failure.Code != listenerwire.CodeLegionRegistryUnavailable {
			t.Fatalf("the 503 = %s (%v), want code %q", body, err, listenerwire.CodeLegionRegistryUnavailable)
		}

		failing.Store(false)
		testwait.Receive(t, "the registry to open on its own retry and stop retrying", registry.retried)
	})
	if served := l.held(); served != store {
		t.Fatalf("the registry serves another store than the one its last successful open returned")
	}
	l.Want(t, http.StatusOK, http.MethodPut, "/v1/legion/agents/sessions/ses-tester", entry)

	count := func(level, msg string) int {
		n := 0
		for line := range strings.SplitSeq(logs.String(), "\n") {
			var record map[string]any
			if json.Unmarshal([]byte(line), &record) == nil && record["level"] == level && record["msg"] == msg {
				n++
			}
		}
		return n
	}
	if n := count("ERROR", "legion agent registry unavailable: could not open the legion_agents bucket (a missing grant is the usual cause), so the /v1/legion/agents routes answer 503 while every other route serves; the listener retries the open in the background"); n != 1 {
		t.Fatalf("%d ERROR records name the failed open over %d opens, want 1:\n%s", n, opens.Load(), logs.String())
	}
	if n := count("INFO", "legion agent registry opened"); n != 1 {
		t.Fatalf("%d INFO records say the registry opened, want 1:\n%s", n, logs.String())
	}
}

func TestALegionAgentRegistryWhoseMoveToANewConnectionFailsOpensAgainOnTheLatest(t *testing.T) {
	t.Parallel()
	l := newRegistryListener(t, parttest.Client(t))
	closed, err := natsgo.Connect(testnats.URL(t))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	closed.Close()
	latest, err := natsgo.Connect(testnats.URL(t))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(latest.Close)

	entry := legionregistrytest.Entry("ses-tester", "INFRA-448", "tester", "2026-10-26T03:15:00Z")
	firstStore := l.held()
	latestStore, err := legionagents.Open(testwait.Context(t), latest, legionagents.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the registry bucket on the latest connection: %v", err)
	}
	moveErr := firstStore.Reopen(testwait.Context(t), closed)
	if moveErr == nil {
		t.Fatalf("the registry bucket moved to a closed connection")
	}
	moveCause := moveErr.Error()
	testwait.Bubble(t, func(t testing.TB) {
		var registry *Registry
		started := make(chan struct{})
		thirdOpen := make(chan struct{})
		released := make(chan struct{})
		release := sync.OnceFunc(func() { close(released) })
		var opens atomic.Int32
		var openedOn atomic.Pointer[natsgo.Conn]
		logs := &cmdtest.LockedBuffer{}
		registry = startLegionAgentRegistry(l.client.Conn, logging.NewWithWriter("test", logs), func(ctx context.Context, conn *natsgo.Conn) (*legionagents.Store, error) {
			switch opens.Add(1) {
			case 1:
				return nil, errors.New("nats: timeout")
			case 2:
				<-started
				if err := registry.Reconnect(context.Background(), closed); err != nil {
					t.Errorf("the reconnect hook without a store = %v, want nil", err)
				}
			case 3:
				close(thirdOpen)
				select {
				case <-released:
				case <-ctx.Done():
				}
			}
			openedOn.Store(conn)
			switch conn {
			case l.client.Conn:
				return firstStore, nil
			case latest:
				return latestStore, nil
			default:
				return nil, natsgo.ErrConnectionClosed
			}
		}, 10*time.Millisecond, 40*time.Millisecond)
		close(started)
		defer registry.Close(context.Background())
		defer release()
		l.serve(registry)

		testwait.Receive(t, "the retry to start its open after the failed move", thirdOpen)
		moves, failed := 0, 0
		for line := range strings.SplitSeq(logs.String(), "\n") {
			var record map[string]any
			if json.Unmarshal([]byte(line), &record) != nil {
				continue
			}
			if msg, _ := record["msg"].(string); strings.HasPrefix(msg, "legion agent registry did not move to the new NATS connection") {
				moves++
				if record["level"] == "ERROR" {
					failed++
				}
			}
		}
		if moves != 1 || failed != 1 {
			t.Fatalf("the log holds %d records of a failed move, %d of them ERROR, want one ERROR record:\n%s", moves, failed, logs.String())
		}
		if registry.state.Load().store != nil {
			t.Fatalf("the registry serves a store after its move to the new connection failed")
		}
		body := l.Want(t, http.StatusServiceUnavailable, http.MethodPut, "/v1/legion/agents/sessions/ses-tester", entry)
		var answer struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal([]byte(body), &answer); err != nil {
			t.Fatalf("the 503's body %s does not decode: %v", body, err)
		}
		_, cause, named := strings.Cut(answer.Error, "it opened the legion_agents bucket, then could not move it to the new NATS connection: ")
		if !named || cause != moveCause || !strings.HasPrefix(cause, "open legion agent ") || strings.Contains(answer.Error, "could not open the") {
			t.Fatalf("the 503 = %s, want it to name the failed move and its cause %q", body, moveCause)
		}
		release()

		if err := registry.Reconnect(context.Background(), latest); err != nil {
			t.Fatalf("the reconnect hook without a store = %v, want nil", err)
		}
		testwait.Receive(t, "the registry to finish opening on the latest connection", registry.retried)
		if openedOn.Load() != latest {
			t.Fatalf("the registry serves a store opened on another connection, want the latest")
		}
	})
	if served := l.held(); served != latestStore {
		t.Fatalf("the registry serves another store than the one its last successful open returned")
	}
	l.Want(t, http.StatusOK, http.MethodPut, "/v1/legion/agents/sessions/ses-tester", entry)
}

func TestLegionAgentRoutesRoundTripAnEntry(t *testing.T) {
	t.Parallel()
	l := newRegistryListener(t, parttest.Client(t))
	answered := legionregistrytest.Decode[legionagents.Entry](t, l.Want(t, http.StatusOK, http.MethodPut, "/v1/legion/agents/sessions/ses-tester",
		legionregistrytest.Entry("ses-tester", "INFRA-448", "tester", "2026-10-26T03:15:00Z")))
	if answered.RoleToken != "legion-infra-infra-448-tester" || answered.RecordedAt == "" || answered.Title != "Legion tester · INFRA-448" || answered.Harness != "omp" {
		t.Fatalf("answered %#v", answered)
	}
	if stored := l.Stored(t, "ses-tester"); stored != answered {
		t.Fatalf("the registry holds %#v, want the answered %#v", stored, answered)
	}

	const project = `{"answering":true,"updated_at":"2026-10-26T05:00:00Z"}`
	if got := strings.TrimSpace(l.Want(t, http.StatusOK, http.MethodPut, "/v1/legion/projects/infra", project)); got != project {
		t.Fatalf("the project's record was answered %s, want %s", got, project)
	}
	record, found, err := l.Bucket.Project("infra")
	if err != nil || !found || !record.Answering || record.UpdatedAt != "2026-10-26T05:00:00Z" {
		t.Fatalf("the registry holds project infra as %#v (found %t, %v), want it answering since the written time", record, found, err)
	}
}

func TestLegionAgentBatchRouteRecordsEveryEntry(t *testing.T) {
	t.Parallel()
	l := newRegistryListener(t, parttest.Client(t))
	claude := strings.Replace(legionregistrytest.Entry("ses-new-reviewer", "INFRA-448", "reviewer", "2026-10-26T02:00:00Z"), `"harness":"omp"`, `"harness":"claude"`, 1)
	entries := []string{
		legionregistrytest.Entry("ses-old-reviewer", "INFRA-448", "reviewer", "2026-10-26T01:00:00Z"), claude,
		legionregistrytest.Entry("ses-impl", "INFRA-448", "implementer", "2026-10-26T00:30:00Z"),
		legionregistrytest.Entry("ses-other", "INFRA-449", "reviewer", "2026-10-26T03:00:00Z"),
	}
	batch := func(entries []string) string { return `{"entries":[` + strings.Join(entries, ",") + `]}` }

	refused := slices.Clone(entries)
	refused[2] = strings.Replace(refused[2], `"harness":"omp"`, `"harness":"unsupported-harness"`, 1)
	if body := l.Want(t, http.StatusBadRequest, http.MethodPut, "/v1/legion/agents", batch(refused)); !strings.Contains(body, "entries[2]:") || !strings.Contains(body, "unsupported-harness") {
		t.Fatalf("the refusal %s names neither entries[2] nor its harness", body)
	}
	if ids := l.ofIssue(t, "INFRA-448"); len(ids) != 0 {
		t.Fatalf("the refused batch wrote %v", ids)
	}

	answered := legionregistrytest.Decode[listenerwire.LegionAgentBatch](t, l.Want(t, http.StatusOK, http.MethodPut, "/v1/legion/agents", batch(entries)))
	if len(answered.Entries) != len(entries) {
		t.Fatalf("the batch answered %d entries, want %d: %#v", len(answered.Entries), len(entries), answered.Entries)
	}
	for i, answer := range answered.Entries {
		sent := legionregistrytest.Decode[legionagents.Entry](t, entries[i])
		sent.RecordedAt = answer.RecordedAt
		if answer.RecordedAt == "" || answer != sent || l.Stored(t, sent.SessionID) != answer {
			t.Fatalf("entry %d was answered %#v, want the sent %#v with its recording time, as the registry holds it", i, answer, sent)
		}
	}
}

func TestLegionAgentRoutesRefuseWhatTheRegistryDoesNotTake(t *testing.T) {
	t.Parallel()
	l := newRegistryListener(t, parttest.Client(t))
	good := legionregistrytest.Entry("ses-good", "INFRA-448", "tester", "2026-10-26T03:15:00Z")
	badRole := strings.Replace(legionregistrytest.Entry("ses-bad", "INFRA-448", "tester", "2026-10-26T03:15:00Z"), `"role":"tester"`, `"role":"controller"`, 1)
	wrongProject := strings.Replace(good, `"legion_project":"infra"`, `"legion_project":"example"`, 1)
	many := make([]string, legionagents.MaxBatch+1)
	for i := range many {
		many[i] = legionregistrytest.Entry("ses-"+strconv.Itoa(i), "INFRA-448", "tester", "2026-10-26T03:15:00Z")
	}
	for _, tc := range []struct {
		name, method, target, body string
		status                     int
		says                       string
	}{
		{"no session id", http.MethodPut, "/v1/legion/agents/sessions/", good, http.StatusBadRequest, "session_id is required"},
		{"a path naming another session", http.MethodPut, "/v1/legion/agents/sessions/ses-other", good, http.StatusBadRequest, "is not the path's"},
		{"a path id the registry refuses", http.MethodPut, "/v1/legion/agents/sessions/ses.bad", good, http.StatusBadRequest, "session_id"},
		{"the controller's role on an issue", http.MethodPut, "/v1/legion/agents/sessions/ses-bad", badRole, http.StatusBadRequest, "issue"},
		{"a token built from another project", http.MethodPut, "/v1/legion/agents/sessions/ses-good", wrongProject, http.StatusBadRequest, "role_token"},
		{"a body that is not JSON", http.MethodPut, "/v1/legion/agents/sessions/ses-good", "{", http.StatusBadRequest, "invalid json"},
		{"a batch with a bad member", http.MethodPut, "/v1/legion/agents", `{"entries":[` + good + `,` + badRole + `]}`, http.StatusBadRequest, "entries[1]"},
		{"a batch without entries", http.MethodPut, "/v1/legion/agents", `{}`, http.StatusBadRequest, "entries is required"},
		{"a batch past its bound", http.MethodPut, "/v1/legion/agents", `{"entries":[` + strings.Join(many, ",") + `]}`, http.StatusRequestEntityTooLarge, "at most 256"},
		{"a body past the /v1 body limit", http.MethodPut, "/v1/legion/agents", `{"entries":[],"pad":"` + strings.Repeat("x", v1BodyLimit) + `"}`, http.StatusRequestEntityTooLarge, bodybudget.BodyTooLarge(v1BodyLimit)},
		{"no project", http.MethodPut, "/v1/legion/projects/", `{"answering":true,"updated_at":"2026-10-26T05:00:00Z"}`, http.StatusBadRequest, "legion_project is required"},
		{"a project without its answer", http.MethodPut, "/v1/legion/projects/infra", `{"updated_at":"2026-10-26T05:00:00Z"}`, http.StatusBadRequest, "answering is required"},
	} {
		if got := l.Want(t, tc.status, tc.method, tc.target, tc.body); !strings.Contains(got, tc.says) {
			t.Fatalf("%s: body %.300s, want it to say %s", tc.name, got, tc.says)
		}
	}
	if ids := l.ofIssue(t, "INFRA-448"); len(ids) != 0 {
		t.Fatalf("after every refusal INFRA-448 lists %v, want nothing written", ids)
	}
}

func TestLegionAgentsSurviveAListenerRestart(t *testing.T) {
	t.Parallel()
	server, uri := testnats.Start(t)
	connect := func() *bus.Client {
		client, err := bus.Connect([]string{uri}, bus.WithReplicas(1))
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(client.Close)
		return client
	}
	client := connect()
	before := newRegistryListener(t, client)
	answered := legionregistrytest.Decode[legionagents.Entry](t, before.Want(t, http.StatusOK, http.MethodPut, "/v1/legion/agents/sessions/ses-tester",
		legionregistrytest.Entry("ses-tester", "INFRA-448", "tester", "2026-10-26T03:15:00Z")))

	server.Stop(t)
	testwait.Until(t, "the client to see the stopped server", func() (string, bool) {
		status := client.Conn.Status()
		return status.String(), status != natsgo.CONNECTED
	})
	recorder := before.Do(t, http.MethodPut, "/v1/legion/agents", `{"entries":[`+legionregistrytest.Entry("ses-other", "INFRA-448", "reviewer", "2026-10-26T04:00:00Z")+`]}`)
	if failure := legionregistrytest.Decode[legionAgentBatchFailure](t, recorder.Body.String()); recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" ||
		failure.Written != 0 || !strings.Contains(failure.Error, "wrote 0 of 1") {
		t.Fatalf("a batch with NATS down = %d %s, want a 503 to retry, naming none written", recorder.Code, recorder.Body.String())
	}
	server.Start(t)

	after := newRegistryListener(t, connect())
	if stored := after.Stored(t, "ses-tester"); stored != answered {
		t.Fatalf("after the restart = %#v, want %#v", stored, answered)
	}
	if ids := after.ofIssue(t, "INFRA-448"); !slices.Equal(ids, []string{"ses-tester"}) {
		t.Fatalf("after the restart INFRA-448 lists %v", ids)
	}
}

func TestALegionRegistryRecordThatDoesNotDecodeIsAServerError(t *testing.T) {
	t.Parallel()
	client := parttest.Client(t)
	l := newRegistryListener(t, client)
	kv, err := client.JS().KeyValue(bus.LegionAgentBucket)
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	const key, unreadable = "session.ses-bad", "not a registry record"
	if _, err := kv.Put(key, []byte(unreadable)); err != nil {
		t.Fatalf("store %s: %v", key, err)
	}
	entry := legionregistrytest.Entry("ses-bad", "INFRA-448", "tester", "2026-10-26T03:15:00Z")
	for _, tc := range []struct {
		name, target, body string
		batch              bool
	}{
		{name: "an entry write", target: "/v1/legion/agents/sessions/ses-bad", body: entry},
		{name: "a batch write", target: "/v1/legion/agents", body: `{"entries":[` + entry + `]}`, batch: true},
	} {
		recorder := l.Do(t, http.MethodPut, tc.target, tc.body)
		if recorder.Code != listenerwire.FaultStatus || recorder.Header().Get("Retry-After") != "" {
			t.Fatalf("%s over it = %d (Retry-After %q) %s, want %d with no Retry-After: a retry reads the same record",
				tc.name, recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String(), listenerwire.FaultStatus)
		}
		failure := legionregistrytest.Decode[struct {
			Code    string `json:"code"`
			Error   string `json:"error"`
			Written *int   `json:"written"`
		}](t, recorder.Body.String())
		if failure.Code != listenerwire.CodeMalformedRecord || !strings.Contains(failure.Error, "legion agent ses-bad") {
			t.Fatalf("%s over it answered %s, want the code %s and the entry's name", tc.name, recorder.Body.String(), listenerwire.CodeMalformedRecord)
		}
		if tc.batch && (failure.Written == nil || *failure.Written != 0) {
			t.Fatalf("%s over it answered %s, want written 0", tc.name, recorder.Body.String())
		}
	}
	stored, err := kv.Get(key)
	if err != nil || string(stored.Value()) != unreadable {
		t.Fatalf("%s after the writes = %v (%v), want it untouched", key, stored, err)
	}
}
