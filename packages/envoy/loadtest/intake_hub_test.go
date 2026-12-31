package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/verify"
)

func filledIntakeHub(t *testing.T, records string) (url string, js nats.JetStreamContext, nc *nats.Conn, args []string) {
	t.Helper()
	_, url = testnats.Start(t)
	bustest.ProvisionURL(t, url, 1)
	args = []string{"-nats", url, "-records", records, "-checks", "2", "-replicas", "1", "-handled-max-bytes", "1048576", "-out", filepath.Join(t.TempDir(), "fill.json")}
	if err := runIntakeFill(args, io.Discard); err != nil {
		t.Fatal(err)
	}
	nc, js, err := openIntakeHub(url, "test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	return url, js, nc, args
}

func TestTheVerifierAnswersForARecordThatTheFillMade(t *testing.T) {
	t.Parallel()
	_, js, nc, args := filledIntakeHub(t, "3")
	if rec := readTestJSON[intakeFillRecord](t, args[len(args)-1]); rec.Held != 3 {
		t.Errorf("the fill says the hub holds %d records, want 3", rec.Held)
	}
	if err := runIntakeFill(args, io.Discard); err == nil {
		t.Error("a second fill took a CI store that holds records already")
	}
	kv, err := js.KeyValue(bus.CIStateBucket)
	if err != nil {
		t.Fatal(err)
	}
	head := madeHead(2)
	owner, repo, _ := strings.Cut(head.Repo, "/")
	key := cistore.Key(owner, repo, "2", head.SHA)
	question, err := json.Marshal(map[string]any{"kind": "verify", "owner": owner, "repo": repo, "number": "2", "sha": head.SHA, "generation": 1, "claim_id": "claim"})
	if err != nil {
		t.Fatal(err)
	}
	asked, err := kv.Put("verify."+key, question)
	if err != nil {
		t.Fatal(err)
	}
	logger := logging.New("intake test")
	requests := cistore.NewVerifyWatch(logger)
	defer requests.End(context.Background())
	writer, err := cistore.OpenWriter(nc, js, logger, requests)
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan int64, 1)
	go func() { done <- answerVerifies(ctx, writer, newLogger("test", io.Discard)) }()
	testwait.Eventually(t, "the question to be answered and taken away", func() bool {
		_, err := kv.Get("verify." + key)
		return err != nil
	})
	stop()
	if answered := testwait.Receive(t, "the verifier to end", done); answered != 1 {
		t.Errorf("the verifier counts %d answers, want 1", answered)
	}
	entry, err := kv.Get(key)
	if err != nil {
		t.Fatal(err)
	}
	var state cistore.State
	if err := json.Unmarshal(entry.Value(), &state); err != nil {
		t.Fatal(err)
	}
	if state.VerifiedRev != asked || len(state.Checks) != 2 {
		t.Errorf("the record is verified at %d with %d checks, want the question's %d and the fill's 2", state.VerifiedRev, len(state.Checks), asked)
	}
}

func TestOnlyTheHandledValueProvesAnAcceptedDeliveryHandled(t *testing.T) {
	t.Parallel()
	_, js, _, _ := filledIntakeHub(t, "1")
	kv, err := js.KeyValue(intakeHandledBucket)
	if err != nil {
		t.Fatal(err)
	}
	for _, put := range []struct{ route, id, value string }{
		{"github", "done", "handled"}, {"github", "taken", "claimed until later"}, {"slack", "Ev1", "handled"},
		{"slack", "wrong-route", "handled"}, {"github", "not-owed", "handled"},
	} {
		if _, err := kv.PutString(intakeHandledKey(put.route, put.id), put.value); err != nil {
			t.Fatal(err)
		}
	}
	keys, err := acceptedKeys(strings.NewReader(`{"id":"done"}
{"id":"done","attempt":2}
{"id":"taken"}
{"id":"Ev1","route":"slack"}
{"id":"wrong-route"}
{"id":"never"}
`))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	record, err := writeHandled(kv, keys, &out)
	if err != nil {
		t.Fatal(err)
	}
	if want := (intakeHandledRecord{Accepted: 5, Handled: 2, Others: map[string]int{"claimed": 1}, Absent: 2}); !reflect.DeepEqual(record, want) {
		t.Errorf("the count is %+v, want %+v", record, want)
	}
	ids := map[string]bool{}
	for lines := json.NewDecoder(&out); lines.More(); {
		var line handledDelivery
		if err := lines.Decode(&line); err != nil || line.At.IsZero() {
			t.Fatalf("a line gives %+v, %v", line, err)
		}
		ids[line.ID] = true
	}
	if want := map[string]bool{"done": true, "Ev1": true}; !reflect.DeepEqual(ids, want) {
		t.Errorf("the handled ids are %v, want %v", ids, want)
	}
}

func TestAStreamIsCurrentOnlyWithALeaderAndEveryFollower(t *testing.T) {
	t.Parallel()
	current, behind, offline := &nats.PeerInfo{Current: true}, &nats.PeerInfo{}, &nats.PeerInfo{Current: true, Offline: true}
	for name, tc := range map[string]struct {
		replicas int
		cluster  *nats.ClusterInfo
		current  bool
	}{
		"one replica has nobody to wait for": {1, nil, true},
		"both followers are current":         {3, &nats.ClusterInfo{Leader: "a", Replicas: []*nats.PeerInfo{current, current}}, true},
		"one follower catches up":            {3, &nats.ClusterInfo{Leader: "a", Replicas: []*nats.PeerInfo{current, behind}}, false},
		"one follower is offline":            {3, &nats.ClusterInfo{Leader: "a", Replicas: []*nats.PeerInfo{current, offline}}, false},
		"one follower is not named":          {3, &nats.ClusterInfo{Leader: "a", Replicas: []*nats.PeerInfo{current}}, false},
		"no leader":                          {3, &nats.ClusterInfo{Replicas: []*nats.PeerInfo{current, current}}, false},
	} {
		if why := notCurrent(&nats.StreamInfo{Config: nats.StreamConfig{Replicas: tc.replicas}, Cluster: tc.cluster}); (why == "") != tc.current {
			t.Errorf("%s: the reason is %q, want current %t", name, why, tc.current)
		}
	}
}

func TestTheBadEventsAreSignedAndOnlyTheFailingOnesStateIsBroken(t *testing.T) {
	t.Parallel()
	_, js, _, _ := filledIntakeHub(t, "1")
	kv, err := js.KeyValue(intakeHandledBucket)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	valid := map[string]bool{}
	status := http.StatusOK
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get("X-Hub-Signature-256") != verify.GithubSignature("s", body) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		valid[r.Header.Get("X-GitHub-Delivery")] = json.Valid(body)
		w.WriteHeader(status)
	}))
	defer receiver.Close()
	now := time.Unix(1_800_000_000, 0)
	record, err := sendBadEvents(t.Context(), receiver.Client(), kv, receiver.URL, "s", now)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if want := map[string]bool{record.Refused.ID: false, record.Failing.ID: true}; !reflect.DeepEqual(valid, want) {
		t.Errorf("the receiver took %v, want the refused one without JSON and the failing one with it: %v", valid, want)
	}
	status = http.StatusServiceUnavailable
	mu.Unlock()
	if _, err := kv.Get(intakeHandledKey(webhookGitHubRoute, record.Refused.ID)); err == nil {
		t.Error("the refused event has a state in the bucket, so its refusal would not be the body's")
	}
	if entry, err := kv.Get(intakeHandledKey(webhookGitHubRoute, record.Failing.ID)); err != nil || string(entry.Value()) == intakeHandledValue {
		t.Errorf("the failing event's state is %v, %v, want one that the handler does not know", entry, err)
	}
	if err := repairFailing(kv, record); err != nil {
		t.Fatal(err)
	}
	if entry, err := kv.Get(intakeHandledKey(webhookGitHubRoute, record.Failing.ID)); err != nil || string(entry.Value()) == intakeBrokenValue || string(entry.Value()) == intakeHandledValue {
		t.Errorf("the repaired event's state is %v, %v, want one with which the handler takes it", entry, err)
	}
	if _, err := sendBadEvents(t.Context(), receiver.Client(), kv, receiver.URL, "s", now.Add(time.Second)); err == nil || !strings.Contains(err.Error(), "503") {
		t.Errorf("a refused post gave %v, want an error with its status: the event is in no queue", err)
	}
}
