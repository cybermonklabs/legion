package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/jsapitap"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type operationEventSessions struct {
	Sessions
	*listenerControls
	client         *http.Client
	address        string
	listener       *listenertest.Listener
	credentials    OperationClient
	store          memoryStore
	recorder       *jsapitap.Recorder
	requestsAtOpen int
	scrapes        int
	doubleOutcome  bool
	changeReport   bool
	badNative      bool
	storedReport   []byte
	pendingStartup string
}

func (s *operationEventSessions) operationClient(context.Context, string) (OperationClient, error) {
	return s.credentials, nil
}

func (s *operationEventSessions) operationRequest(ctx context.Context, instance, method, path string, body []byte, want int) ([]byte, error) {
	answer, err := apiOperationRequest(ctx, s.client, s.address, method, path, body, want)
	if err != nil {
		return answer, err
	}
	if path == "/test/jsapi" {
		var command listenertest.APICommand
		if err := json.Unmarshal(body, &command); err != nil {
			return nil, err
		}
		if command.Action == "open" {
			if err := s.recorder.Flush(ctx); err != nil {
				return nil, err
			}
			s.requestsAtOpen = s.recorder.Counts()[s.credentials.InboxPrefix]
		}
		if command.Action == "call" && s.badNative {
			return []byte(`{"error":"independent native failure"}`), nil
		}
	}
	if strings.HasPrefix(path, "/test/events?") && s.changeReport {
		answer = bytes.ReplaceAll(answer, []byte(`"outcome":"success"`), []byte(`"outcome":"returned_error"`))
	}
	return answer, nil
}

func (s *operationEventSessions) releaseStartup(ctx context.Context, instance string) error {
	if err := s.listenerControls.Release(ctx, instance, s.pendingStartup); err != nil {
		return err
	}
	_, err := s.listenerControls.Await(ctx, instance, 0, func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventPassed && event.Barrier == listenertest.BarrierCensusBeforeFetch
	})
	if err == nil {
		s.pendingStartup = ""
	}
	return err
}

func (s *operationEventSessions) Events(ctx context.Context, instance string, after uint64) ([]listenertest.Event, error) {
	events, err := s.listenerControls.Events(ctx, instance, after)
	if err == nil && s.pendingStartup != "" {
		err = s.releaseStartup(ctx, instance)
	}
	return events, err
}

func (s *operationEventSessions) storeOperationEvidence(ctx context.Context, name string, body []byte) (ObjectRef, error) {
	if strings.HasSuffix(name, "/settled.json") {
		s.storedReport = bytes.Clone(body)
	}
	return s.store.InsertOnce(ctx, name, "application/json", body)
}

func (s *operationEventSessions) ScrapeListener(ctx context.Context, replica ReplicaProcess) (ListenerScrape, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.listener.URL+"/metrics", nil)
	if err != nil {
		return ListenerScrape{}, err
	}
	response, err := s.client.Do(req)
	if err != nil {
		return ListenerScrape{}, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return ListenerScrape{}, err
	}
	s.scrapes++
	if s.doubleOutcome && s.scrapes == 2 {
		var changed strings.Builder
		for line := range strings.Lines(string(body)) {
			if strings.HasPrefix(line, bus.JetStreamOperationOutcomesMetric+"{") && strings.Contains(line, `caller="stream_subjects"`) && strings.Contains(line, `outcome="success"`) {
				at := strings.LastIndexByte(strings.TrimSpace(line), ' ')
				count, err := strconv.ParseInt(strings.TrimSpace(line[at+1:]), 10, 64)
				if err != nil {
					return ListenerScrape{}, err
				}
				line = line[:at+1] + strconv.FormatInt(count+1, 10) + "\n"
			}
			changed.WriteString(line)
		}
		body = []byte(changed.String())
	}
	return ListenerScrape{Instance: replica.InstanceID, At: time.Now(), Status: response.StatusCode, Body: string(body)}, nil
}

func operationEventFixture(t *testing.T, countsOff, startupAfterSnapshot bool) (*EventContext, *operationEventSessions) {
	t.Helper()
	_, uri := testnats.Start(t)
	observer := testnats.Connect(t, uri)
	prefix := "_OPERATION.operation-a"
	recorder, err := jsapitap.New(observer, "_INBOX.operation-a", prefix)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = recorder.Close() })
	build := listenertest.Build{Tags: []string{listenertest.ObservationTag}}
	if countsOff {
		build.X = []string{"github.com/sjawhar/envoy/internal/bus.apiObservationCountsBuild=off"}
	}
	listener := listenertest.Start(t, listenertest.Options{
		Binary: listenertest.Binary(t, build), NATSURL: uri, MachineID: "operation-machine", Observe: true,
		Holds: []string{listenertest.BarrierListenerBeforeBind},
		Env:   []string{"ENVOY_INSTANCE_ID=operation-a", "ENVOY_INBOX_PREFIX=_INBOX.operation-a", "ENVOY_OBSERVATION_CLOCK=native"},
	})
	bind := listener.Control.Await(t, 0, "the listener before its first durable bind", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventReached && event.Barrier == listenertest.BarrierListenerBeforeBind
	})
	startup := listener.Control.Arm(t, listenertest.BarrierAPIAnswerBeforeAccounting, listenertest.Selector{Family: "STREAM.CREATE", Origin: "sdk"})
	listener.Control.Release(t, bind.Hold)
	listener.WaitForOutput(t, `"msg":"envoy-listener ready (NATS connected)"`)
	listener.Control.AwaitReached(t, bind.Seq, startup)
	var address string
	for line := range strings.Lines(listener.Output.Lines(listenertest.ControlListeningLine)) {
		var entry struct {
			Addr string `json:"addr"`
		}
		if err := json.Unmarshal([]byte(line), &entry); err == nil && entry.Addr != "" {
			address = entry.Addr
		}
	}
	if address == "" {
		t.Fatal("the listener named no observation address")
	}
	httpClient := &http.Client{Transport: &http.Transport{}}
	t.Cleanup(httpClient.CloseIdleConnections)
	s := &operationEventSessions{client: httpClient, address: address, listener: listener,
		credentials: OperationClient{URL: uri, InboxPrefix: prefix, NATSUser: "listener-operation-a-operation"},
		store:       newMemoryStore(), recorder: recorder, pendingStartup: startup.ID}
	s.listenerControls = &listenerControls{log: func(context.Context, string) (ListenerLog, error) {
		return ListenerLog{ControlAddr: address}, nil
	}}
	t.Cleanup(func() {
		s.listenerControls.clients.Range(func(_, client any) bool {
			client.(*listenertest.Control).CloseIdleConnections()
			return true
		})
	})
	// The ready line precedes the census's asynchronous bucket creation.
	if !startupAfterSnapshot {
		if err := s.releaseStartup(testwait.Context(t), "operation-a"); err != nil {
			t.Fatal(err)
		}
	}
	e := &EventContext{Sessions: s, SettleBound: 30 * time.Second,
		Replicas: []ReplicaProcess{{MachineID: "operation-machine", InstanceID: "operation-a"}}}
	return e, s
}

func operationEventSchedule() ScheduledEvent {
	return ScheduledEvent{Name: "api_operation", Phase: "one-times", Params: map[string]any{
		"listener": "operation-a", "method": "raw_consumer_names", "caller": "stream_subjects", "kind": "api",
	}}
}

func TestAPIOperationEventRunsTheNativeListenerAndMeasuresItsOutcome(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                                       string
		countsOff, double, report, native, startup bool
		want                                       RowVerdict
		wantDelta                                  int64
		wantError                                  string
	}{
		{name: "one real names page", want: RowPass, wantDelta: 1},
		{name: "counts off keeps the same native request", countsOff: true, want: RowFail, wantDelta: 0},
		{name: "a doubled outcome is measured not replaced with one", double: true, want: RowFail, wantDelta: 2},
		{name: "a changed settled report cannot change the native result", report: true, want: RowFail, wantDelta: 1},
		{name: "the HTTP native error is not copied from a successful report", native: true, want: RowFail, wantDelta: 0},
		{name: "unfinished census startup makes the control span ambiguous", startup: true, wantError: "native completion true, 2 settled stream_subjects operations", wantDelta: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			e, sessions := operationEventFixture(t, row.countsOff, row.startup)
			sessions.doubleOutcome, sessions.changeReport, sessions.badNative = row.double, row.report, row.native
			maker, ok := LookupEventMaker("api_operation")
			if !ok {
				t.Fatal("api_operation has no maker")
			}
			record, err := maker(testwait.Context(t), e, operationEventSchedule())
			if err := sessions.recorder.Flush(testwait.Context(t)); err != nil {
				t.Fatal(err)
			}
			requests := sessions.recorder.Requests()[sessions.credentials.InboxPrefix][sessions.requestsAtOpen:]
			if len(requests) != 1 || requests[0].Subject != bus.StreamConsumerNamesSubject || !strings.HasPrefix(requests[0].Reply, sessions.credentials.InboxPrefix+".") {
				t.Fatalf("native requests %+v, want one attributed CONSUMER.NAMES page", requests)
			}
			if row.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), row.wantError) || record.Outcome != "failed" {
					t.Fatalf("native operation: %v; record %+v; want ambiguous operation evidence", err, record)
				}
				opening, openOK := record.Fields["opening_cut"].(APICut)
				closing, closeOK := record.Fields["closing_cut"].(APICut)
				if !openOK || !closeOK || closing.OperationCount("stream_subjects", "api", "success", "none")-opening.OperationCount("stream_subjects", "api", "success", "none") != row.wantDelta {
					t.Fatalf("opening %+v, closing %+v; want measured delta %d despite ambiguous reports", opening, closing, row.wantDelta)
				}
				if operations, problems := apiOperationsOf([]EventRecord{record}); len(operations) != 0 || len(problems) == 0 || len(sessions.storedReport) != 0 {
					t.Fatalf("ambiguous event gave operations %v, problems %v and stored report %q", operations, problems, sessions.storedReport)
				}
				return
			}
			if err != nil || record.Outcome != "made" {
				t.Fatalf("native operation: %v; record %+v", err, record)
			}
			operations, problems := apiOperationsOf([]EventRecord{record})
			if len(problems) != 0 || len(operations) != 1 {
				t.Fatalf("operations %v, problems %v", operations, problems)
			}
			ev := operations[0]
			if ev.ProgramDelta == nil || *ev.ProgramDelta != row.wantDelta || APIOperationOf(ev).Verdict != row.want {
				t.Fatalf("operation %+v gives %s, want delta %d and %s", ev, APIOperationOf(ev).Verdict, row.wantDelta, row.want)
			}
			if row.native != (ev.Native.ReturnedError != nil) {
				t.Fatalf("the native result %+v did not retain the independent HTTP result", ev.Native)
			}
			raw, err := sessions.store.ReadObject(testwait.Context(t), ev.SettledReport.Object, ev.SettledReport.ObjectGeneration)
			if err != nil || !bytes.Equal(raw, sessions.storedReport) || sha256Hex(raw) != ev.SettledReport.SHA256 {
				t.Fatalf("stored settled report %q: %v, want byte-exact report with its hash", raw, err)
			}
			var report listenertest.Event
			if err := json.Unmarshal(raw, &report); err != nil || report.Barrier != listenertest.BarrierAPIOperationSettled || report.API == nil {
				t.Fatalf("stored object is no actual settled event: %q (%v)", raw, err)
			}
		})
	}
}

func TestAPIOperationEventsRejectUnreadableOrMissingEvidence(t *testing.T) {
	t.Parallel()
	one := int64(1)
	valid := APIOperationEvidence{Event: "native-call", Caller: "stream_subjects", Kind: "api", Native: APINativeResult{},
		Settled:       &APISettledOperation{Caller: "stream_subjects", Kind: "api", Outcome: "success", Code: "none"},
		SettledReport: apiSettledRef("settled.json"), ProgramDelta: &one, Coverage: APIOperationCoverage{Kind: APICoverageOneOperation}}
	unreadNative := func() any {
		var entries []map[string]any
		if err := json.Unmarshal(mustJSON([]APIOperationEvidence{valid}), &entries); err != nil {
			t.Fatal(err)
		}
		entries[0]["native"] = map[string]any{}
		return entries
	}
	for _, row := range []struct {
		name  string
		field any
		made  bool
	}{
		{"valid typed evidence", []APIOperationEvidence{valid}, true},
		{"valid decoded event fields", json.RawMessage(mustJSON([]APIOperationEvidence{valid})), true},
		{"missing field", nil, false},
		{"unreadable field", "not operation evidence", false},
		{"empty field", []APIOperationEvidence{}, false},
		{"missing settled report", []APIOperationEvidence{func() APIOperationEvidence { v := valid; v.Settled = nil; return v }()}, false},
		{"missing measured delta", []APIOperationEvidence{func() APIOperationEvidence { v := valid; v.ProgramDelta = nil; return v }()}, false},
		{"missing native result", json.RawMessage(`[{"event":"call","caller":"stream_subjects","kind":"api"}]`), false},
		{"an empty object is no native result", unreadNative(), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			record := EventRecord{Name: "api_operation", Outcome: "made", Fields: map[string]any{"api_operations": row.field}}
			ops, problems := apiOperationsOf([]EventRecord{record})
			if row.made && (len(ops) != 1 || len(problems) != 0) || !row.made && len(problems) == 0 {
				t.Fatalf("operations %v, problems %v; valid %v", ops, problems, row.made)
			}
		})
	}
	if operations, problems := apiOperationsOf(nil); len(operations) != 0 || len(problems) != 0 {
		t.Fatalf("absent events give %v, %v; want no manufactured operation or decode error", operations, problems)
	}
}

func TestAPIOperationControlRetainsHTTPFailures(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/test/jsapi" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"no native method"}`))
	}))
	defer server.Close()
	body, err := apiOperationRequest(testwait.Context(t), server.Client(), strings.TrimPrefix(server.URL, "http://"), http.MethodPost, "/test/jsapi", []byte(`{"action":"call","method":"wrong"}`), http.StatusOK)
	if err == nil || !bytes.Contains(body, []byte("no native method")) {
		t.Fatalf("answer %q, error %v; want the real HTTP refusal", body, err)
	}
}

func TestAPIOperationRunRequiresItsRealListenerControl(t *testing.T) {
	t.Parallel()
	base := func(t *testing.T) *RunFile {
		rf := counterTestRun(t, counterRunOptions{checks: "[h-v-traffic]", tags: "[envoy_observation_test]",
			events: counterTestEvent("api_operation", "4m", "listener: machine-0-a", "method: raw_consumer_names", "caller: stream_subjects", "kind: api")})
		rf.Observers = []string{ObserverCore, countersObserverName}
		return rf
	}
	for _, row := range []struct {
		name   string
		change func(*RunFile)
		want   string
	}{
		{"the actual operation route", nil, ""},
		{"a normal build has no route", func(rf *RunFile) { rf.Builds[0].Tags = nil }, "envoy_observation_test"},
		{"another check has no operation user", func(rf *RunFile) { rf.Checks = []string{"h-v-counters"} }, "h-v-traffic"},
		{"core alone has no control", func(rf *RunFile) { rf.Observers = []string{ObserverCore} }, "observer"},
		{"an unknown listener", func(rf *RunFile) { rf.Phases[0].Events[0].Params["listener"] = "absent" }, "absent"},
		{"an unstarted generation", func(rf *RunFile) { rf.Phases[0].Events[0].Params["listener"] = "machine-0-b" }, "first generation"},
		{"a different native method", func(rf *RunFile) { rf.Phases[0].Events[0].Params["method"] = "wrong" }, "raw_consumer_names"},
	} {
		t.Run(row.name, func(t *testing.T) {
			rf := base(t)
			if row.change != nil {
				row.change(rf)
			}
			_, err := ValidateRunFile(rf, nil)
			if row.want == "" && err != nil || row.want != "" && (err == nil || !strings.Contains(err.Error(), row.want)) {
				t.Fatalf("validation %v, want %q", err, row.want)
			}
		})
	}
}
