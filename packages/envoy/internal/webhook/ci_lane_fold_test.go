package webhook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// foldSHA is the head of the check runs below.
const foldSHA = "6dcb09b5b57875f334f61aebed695e2e4193db5e"

// failingLane is the CI lane of a bus client that fails the next fail publishes with a failure the
// stream did not confirm, and counts every publish it is asked for.
type failingLane struct {
	lane  CILane
	mu    sync.Mutex
	fail  int
	calls int
}

func (l *failingLane) PublishCI(ctx context.Context, item contracts.Envelope) (bus.StoredAck, error) {
	l.mu.Lock()
	l.calls++
	failing := l.fail > 0
	if failing {
		l.fail--
	}
	l.mu.Unlock()
	if failing {
		return bus.StoredAck{}, errors.New("nats: no response from stream")
	}
	return l.lane.PublishCI(ctx, item)
}

func (l *failingLane) failNext(n int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.fail, l.calls = n, 0
}

func (l *failingLane) called() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.calls
}

// foldedCheckRun is a completed check_run delivery of the run id named name in octo-org/octo-repo,
// listing the pull request number, of GitHub Actions' suite 900, as GitHub sends a body.
func foldedCheckRun(t *testing.T, number, id int, name string) []byte {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"action": "completed",
		"check_run": map[string]any{
			"id": id, "name": name, "head_sha": foldSHA, "status": "completed", "conclusion": "success",
			"started_at": "2026-12-19T03:40:00Z", "completed_at": "2026-12-19T03:41:00Z",
			"html_url":      fmt.Sprintf("https://github.com/octo-org/octo-repo/runs/%d", id),
			"app":           map[string]any{"id": 15368, "slug": "github-actions"},
			"check_suite":   map[string]any{"id": 900, "head_branch": "feature"},
			"pull_requests": []any{map[string]any{"number": number}},
		},
		"repository": map[string]any{"name": "octo-repo", "full_name": "octo-org/octo-repo", "owner": map[string]any{"login": "octo-org"}},
		"sender":     map[string]any{"login": "github-actions[bot]", "type": "Bot"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// foldedChecks is the checks of the CI record of pull request number at foldSHA, each as the
// bucket stores it, and none where the bucket holds no record.
func foldedChecks(t *testing.T, kv jetstream.KeyValue, number int) map[string]json.RawMessage {
	t.Helper()
	entry, err := kv.Get(testnats.Context(t), cistore.Key("octo-org", "octo-repo", fmt.Sprint(number), foldSHA))
	if errors.Is(err, jetstream.ErrKeyNotFound) {
		return nil
	}
	if err != nil {
		t.Fatalf("read the record of #%d: %v", number, err)
	}
	var record struct {
		Checks map[string]json.RawMessage `json:"checks"`
	}
	if err := json.Unmarshal(entry.Value(), &record); err != nil {
		t.Fatalf("decode the record of #%d: %v", number, err)
	}
	return record.Checks
}

// laneCopies is how many messages the CI events stream holds under the message id delivery.
func laneCopies(t *testing.T, held []*nats.RawStreamMsg, delivery string) int {
	t.Helper()
	copies := 0
	for _, msg := range held {
		if msg.Header.Get(nats.MsgIdHdr) == delivery {
			copies++
		}
	}
	return copies
}

// A check_run delivery is folded into the listener's CI record first and published on the CI lane
// after. With the lane on, one signed delivery gives one lane message, under its delivery GUID on
// its repository's check_run subject, and the same record the route without the lane writes. With
// the lane failing three publishes, the route tries three times and answers 503, and the record
// already holds the run; GitHub's redelivery of the same delivery is answered 200 and stores one
// copy on the lane.
func TestACheckRunIsFoldedFirstThenPublished(t *testing.T) {
	rig := newCILaneRig(t, smallStream)
	store, err := cistore.Open(t.Context(), bustest.Fixture(rig.client.Conn), logging.New("listener"), cistore.WithReplicas(1), cistore.WithTTL(time.Hour))
	if err != nil {
		t.Fatalf("open the listener's CI store: %v", err)
	}
	if err := store.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("the CI store's cache is not ready: %v", err)
	}
	js, err := jetstream.New(rig.client.Conn)
	if err != nil {
		t.Fatal(err)
	}
	kv, err := js.KeyValue(testnats.Context(t), bus.CIStateBucket)
	if err != nil {
		t.Fatalf("bind the CI bucket: %v", err)
	}
	previous := ciLanePause
	ciLanePause = 10 * time.Millisecond
	t.Cleanup(func() { ciLanePause = previous })
	lane := &failingLane{lane: rig.client}
	registry := metrics.New()
	withLane := GitHubHandler("s", "@legion", "", rig.client, store, NewBodyBudget(DefaultBodyBudget, nil),
		WithCILane(lane, registry.NewCounter(ciLaneCounter, "test")))
	withoutLane := GitHubHandler("s", "@legion", "", rig.client, store, NewBodyBudget(DefaultBodyBudget, nil))

	// The route without the lane, as before this change, folds the run into pull request 41's
	// record; the route with it folds the same run into 42's, the same way, and publishes it.
	if rec := postToLane(t, withoutLane, contracts.GithubCheckRun, uuid.NewString(), foldedCheckRun(t, 41, 7001, "build")); rec.Code != http.StatusOK {
		t.Fatalf("the route without the lane answered %d %q, want 200", rec.Code, rec.Body.String())
	}
	first := uuid.NewString()
	body := foldedCheckRun(t, 42, 7001, "build")
	if rec := postToLane(t, withLane, contracts.GithubCheckRun, first, body); rec.Code != http.StatusOK {
		t.Fatalf("the route with the lane answered %d %q, want 200", rec.Code, rec.Body.String())
	}
	base, folded := foldedChecks(t, kv, 41), foldedChecks(t, kv, 42)
	if len(base) != 1 || len(folded) != len(base) || string(folded["build"]) != string(base["build"]) {
		t.Fatalf("the route with the lane folded the checks %s, want the route without it's %s", folded, base)
	}
	held := rig.messages(t)
	if len(held) != 1 || laneCopies(t, held, first) != 1 {
		t.Fatalf("the CI events stream holds %d messages, %d under %s, want the delivery once", len(held), laneCopies(t, held, first), first)
	}
	if want := contracts.GithubCISubject("octo-org", "octo-repo", contracts.GithubCheckRun); held[0].Subject != want {
		t.Fatalf("the delivery is on %s, want %s", held[0].Subject, want)
	}
	var stored contracts.Envelope
	if err := json.Unmarshal(held[0].Data, &stored); err != nil || stored.Payload != string(body) {
		t.Fatalf("the stored envelope (%v) carries the payload %q, want the body GitHub sent", err, stored.Payload)
	}

	// The lane fails every try: the record already holds the run, and GitHub is answered 503.
	second := uuid.NewString()
	failed := foldedCheckRun(t, 43, 7002, "test")
	lane.failNext(ciLaneFoldedTries)
	if rec := postToLane(t, withLane, contracts.GithubCheckRun, second, failed); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("with the lane failing the route answered %d %q, want 503", rec.Code, rec.Body.String())
	}
	if calls := lane.called(); calls != ciLaneFoldedTries {
		t.Fatalf("the route tried the lane %d times, want %d", calls, ciLaneFoldedTries)
	}
	if checks := foldedChecks(t, kv, 43); checks["test"] == nil {
		t.Fatalf("after the lane failed, pull request 43's record holds the checks %s, want the run test folded", checks)
	}
	if held := rig.messages(t); laneCopies(t, held, second) != 0 {
		t.Fatalf("the CI events stream holds the failed delivery %s", second)
	}

	// GitHub's redelivery: the same delivery folds again and is stored on the lane once.
	if rec := postToLane(t, withLane, contracts.GithubCheckRun, second, failed); rec.Code != http.StatusOK {
		t.Fatalf("the redelivery was answered %d %q, want 200", rec.Code, rec.Body.String())
	}
	held = rig.messages(t)
	if len(held) != 2 || laneCopies(t, held, second) != 1 {
		t.Fatalf("the CI events stream holds %d messages, %d under %s, want the redelivery's one copy beside the first delivery", len(held), laneCopies(t, held, second), second)
	}
}
