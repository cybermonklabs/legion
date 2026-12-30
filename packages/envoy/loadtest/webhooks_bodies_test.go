package main

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/verify"
	"github.com/sjawhar/envoy/internal/webhook"
)

// toldSpy keeps what the listener's route tells the bus and the CI records of each delivery.
type toldSpy struct {
	routeSpy
	mu   sync.Mutex
	told []string
}

func (s *toldSpy) tell(kind string, value any) {
	b, err := json.Marshal(value)
	if err != nil {
		b = []byte(err.Error())
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.told = append(s.told, kind+" "+string(b))
}

func (s *toldSpy) since() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	told := s.told
	s.told = nil
	return told
}

func (s *toldSpy) PublishEachWithin(_ context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) error {
	item.Timestamp = ""
	s.tell("published", item)
	published(item.Topic, false, false)
	return nil
}

func (s *toldSpy) Record(_ context.Context, o contracts.CIObservation) error {
	s.tell("check", o)
	return nil
}

func (s *toldSpy) RecordSuite(_ context.Context, o contracts.CIObservation) error {
	s.tell("suite", o)
	return nil
}

func (s *toldSpy) RecordHeld(_ context.Context, o contracts.CIObservation) ([]contracts.CIHead, error) {
	s.tell("held check", o)
	return nil, nil
}

func (s *toldSpy) RecordSuiteEvent(_ context.Context, o contracts.SuiteEventObservation) error {
	s.tell("suite event", o)
	return nil
}

func (s *toldSpy) RecordSuiteEventHeld(_ context.Context, o contracts.SuiteEventObservation) ([]contracts.CIHead, error) {
	s.tell("held suite event", o)
	return nil, nil
}

func (s *toldSpy) RecordStatusHeld(_ context.Context, o contracts.StatusObservation) (int, error) {
	s.tell("status", o)
	return 1, nil
}

func (s *toldSpy) PublishCI(_ context.Context, item contracts.Envelope) (bus.StoredAck, error) {
	item.Timestamp = ""
	s.tell("lane", item)
	return bus.StoredAck{}, nil
}

var webhookSentActions = map[string][]string{
	"check_run":                   {"completed", "created"},
	"check_suite":                 {"completed", "requested"},
	"issue_comment":               {"created", "edited"},
	"issues":                      {"edited", "opened"},
	"merge_group":                 {"checks_requested", "destroyed"},
	"pull_request":                {"closed", "converted_to_draft", "edited", "labeled", "opened", "ready_for_review", "reopened", "review_requested", "synchronize"},
	"pull_request_review":         {"submitted"},
	"pull_request_review_comment": {"created"},
	"push":                        {""},
	"status":                      {""},
	"sub_issues":                  {"sub_issue_added"},
	"workflow_job":                {"completed", "in_progress", "queued", "waiting"},
	"workflow_run":                {"completed", "in_progress", "requested"},
}

func eachSentAction(t *testing.T, each func(d webhookDraw)) {
	t.Helper()
	seq := int64(0)
	for _, event := range slices.Sorted(maps.Keys(webhookBodies)) {
		if len(webhookSentActions[event]) == 0 {
			t.Errorf("the test names no action of %s, which the sender sends", event)
		}
		for _, action := range webhookSentActions[event] {
			seq++
			each(webhookDraw{event: event, action: action, head: testHead("acme/widgets", 7), at: time.Now(), run: 1, seq: seq})
		}
	}
}

func TestGitHubsExampleUnderTheSendersFieldsTellsTheListenerTheSame(t *testing.T) {
	t.Parallel()
	const secret = "the copy's webhook secret"
	spy := &toldSpy{}
	srv := httptest.NewServer(webhook.GitHubHandler(secret, "@legion", "999999", spy, spy, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
		webhook.WithCILane(spy, nil), webhook.WithStatusApp(webhookTargetApp)))
	t.Cleanup(srv.Close)
	answer := func(d webhookDraw, body []byte) (int, []string) {
		req, err := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader(string(body)))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-GitHub-Event", d.event)
		req.Header.Set("X-GitHub-Delivery", d.guid())
		req.Header.Set("X-Hub-Signature-256", verify.GithubSignature(secret, body))
		req.Header.Set("X-GitHub-Hook-Installation-Target-Type", "integration")
		req.Header.Set("X-GitHub-Hook-Installation-Target-ID", webhookTargetApp)
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode, spy.since()
	}
	eachSentAction(t, func(d webhookDraw) {
		small, err := json.Marshal(webhookBodies[d.event](d))
		if err != nil {
			t.Fatal(err)
		}
		full, err := webhookBody(d)
		if err != nil {
			t.Errorf("%s %s: %v", d.event, d.action, err)
			return
		}
		wantStatus, want := answer(d, small)
		gotStatus, got := answer(d, full)
		if gotStatus != http.StatusOK || gotStatus != wantStatus {
			t.Errorf("the route answered GitHub's example of %s %s %d and the sender's own fields %d, want 200 for both", d.event, d.action, gotStatus, wantStatus)
		}
		if len(want) == 0 {
			t.Errorf("the route did nothing with the sender's own fields of %s %s, so the comparison shows nothing", d.event, d.action)
		}
		if !slices.Equal(got, want) {
			t.Errorf("GitHub's example of %s %s tells the bus and the CI records\n%s\nwant what the sender's own fields tell\n%s",
				d.event, d.action, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	})
}

func TestEachDeliveryHasTheSizeThatProductionsHas(t *testing.T) {
	t.Parallel()
	eachSentAction(t, func(d webhookDraw) {
		body, err := webhookBody(d)
		if err != nil {
			t.Errorf("%s %s: %v", d.event, d.action, err)
			return
		}
		if strings.Contains(string(body), "@legion") {
			t.Errorf("the body of %s %s mentions @legion, which wakes a session", d.event, d.action)
		}
		if webhookWithoutExample[d.event] {
			return
		}
		if size, ok := webhookBodySizes[d.event]; ok {
			if low, high := size.Median*95/100, size.Median*115/100; len(body) < low || len(body) > high {
				t.Errorf("the body of %s %s has %d bytes, want production's middle size %d, from %d to %d", d.event, d.action, len(body), size.Median, low, high)
			}
		} else if len(body) < 5000 {
			t.Errorf("the body of %s %s has %d bytes, fewer than GitHub's example", d.event, d.action, len(body))
		}
	})
}

func TestTheRecordNamesTheMeanBodyBesideProductions(t *testing.T) {
	t.Parallel()
	counts := &webhookBodyCounts{}
	counts.add("status", 900)
	counts.add("check_run", 13_000)
	counts.add("check_run", 14_000)
	got := counts.record()
	if got.MeanBytes != 9300 || got.ProductionMeanBytes != webhookProductionMeanBytes || got.ProductionMeanSource == "" || got.EventsSource == "" || len(got.Events) != 2 {
		t.Fatalf("the record says %+v, want a mean of 9300 bytes over two events with production's mean and its sources", got)
	}
	check, status := got.Events[0], got.Events[1]
	if check.Event != "check_run" || check.Sent != 2 || check.MeanBytes != 13_500 || check.Production == nil || *check.Production != webhookBodySizes["check_run"] {
		t.Errorf("the check runs' line is %+v, want 2 sent of 13500 bytes beside production's %+v", check, webhookBodySizes["check_run"])
	}
	if status.Event != "status" || status.Sent != 1 || status.MeanBytes != 900 || status.Production != nil {
		t.Errorf("the statuses' line is %+v, want 1 sent of 900 bytes and no size of production", status)
	}
	var none *webhookBodyCounts
	none.add("push", 1)
}
