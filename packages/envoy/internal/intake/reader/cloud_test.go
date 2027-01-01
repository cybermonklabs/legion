package reader

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/queue"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/queue/queuetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/verify"
)

type confirmCountingQueue struct {
	queue.Queue
	confirmed chan<- struct{}
}

func (q confirmCountingQueue) Take(ctx context.Context, most int) ([]queue.Taken, error) {
	batch, err := q.Queue.Take(ctx, most)
	for ctx.Err() == nil && len(batch) == 0 && (err == nil || errors.Is(err, queue.ErrUnanswered)) {
		batch, err = q.Queue.Take(ctx, most)
	}
	for i, item := range batch {
		batch[i] = confirmCountingItem{Taken: item, confirmed: q.confirmed}
	}
	return batch, err
}

type confirmCountingItem struct {
	queue.Taken
	confirmed chan<- struct{}
}

func (m confirmCountingItem) Confirm(ctx context.Context) error {
	if err := m.Taken.Confirm(ctx); err != nil {
		return err
	}
	m.confirmed <- struct{}{}
	return nil
}

func TestQueuesReplayWithCurrentSignaturesAndIndependentLanes(t *testing.T) {
	for _, backend := range []string{"pubsub", "sqs"} {
		t.Run(backend, func(t *testing.T) {
			now := clocktest.New(time.Now())
			acknowledged := make(chan struct{}, 6)
			var fixture *queuetest.Fixture
			if backend == "pubsub" {
				fixture = queuetest.NewPubSub(t, nil)
			} else {
				fixture = queuetest.NewSQS(t, now.Now, nil)
			}
			ciPut, ciTake := fixture.Queue(t, "ci")
			otherPut, otherTake := fixture.Queue(t, "other")
			failedPut, _ := fixture.Queue(t, "failed")
			ciStarted := make(chan struct{})
			ciRelease := make(chan struct{})
			otherReady := make(chan string, 4)
			large := bytes.Repeat([]byte("x"), 12<<20)
			copy(large, `{"padding":"`)
			copy(large[len(large)-2:], `"}`)
			small := []byte(`{"ok":true}`)
			slack := []byte(`{"type":"event_callback","event_id":"Ev0TEST","event":{"type":"app_mention","text":"hello"}}`)
			makeGitHub := func(event string, body []byte) delivery.Message {
				return (delivery.Stored{Route: delivery.GitHub, Received: now.Now(), Body: body, Header: http.Header{
					"X-Github-Event": {event}, "X-Github-Delivery": {event + "-delivery"}, "Content-Type": {"application/json"},
					"X-Hub-Signature-256": {verify.GithubSignature("old-github", body)},
				}}).Message()
			}
			putCtx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			for _, event := range []string{"check_run", "workflow_job"} {
				if err := ciPut.Put(putCtx, makeGitHub(event, large)); err != nil {
					t.Fatal(err)
				}
			}
			seenCI := make(chan string, 2)
			runReader(t, Config{
				GitHubSecret: "new-github", SlackSecret: "new-slack", Clock: now,
				CI:    Lane{Queue: confirmCountingQueue{ciTake, acknowledged}, InHand: 1},
				Other: Lane{Queue: confirmCountingQueue{otherTake, acknowledged}, InHand: 2}, Failed: failedPut,
				Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					event := r.Header.Get("X-GitHub-Event")
					if r.URL.Path == "/webhook/slack" {
						if !signedRequestMatches(r, delivery.Slack, now.Now(), slack) {
							t.Error("old Slack event did not arrive with a fresh signature, timestamp, and original body")
						}
						otherReady <- "app_mention"
					} else if event == "check_run" || event == "workflow_job" {
						if !signedRequestMatches(r, delivery.GitHub, now.Now(), large) {
							t.Errorf("%s did not arrive with a new signature and its 12 MiB body", event)
						}
						if event == "check_run" {
							close(ciStarted)
							select {
							case <-ciRelease:
							case <-r.Context().Done():
							}
						}
						seenCI <- event
					} else {
						if !signedRequestMatches(r, delivery.GitHub, now.Now(), small) || r.Header.Get("X-GitHub-Delivery") != event+"-delivery" || r.Header.Get("Content-Type") != "application/json" {
							t.Errorf("%s did not arrive with the original headers/body and its new signature", event)
						}
						otherReady <- event
					}
					w.WriteHeader(http.StatusNoContent)
				}),
			})
			testwait.Receive(t, "check_run to start and hold a CI slot", ciStarted)
			for _, event := range []string{"push", "pull_request_review_comment", "repository_ruleset"} {
				if err := otherPut.Put(putCtx, makeGitHub(event, small)); err != nil {
					t.Fatal(err)
				}
			}
			past := now.Now().Add(-20 * time.Minute)
			if err := otherPut.Put(putCtx, (delivery.Stored{Route: delivery.Slack, Received: past, Body: slack,
				Header: http.Header{"Content-Type": {"application/json"}},
			}).Message()); err != nil {
				t.Fatal(err)
			}
			seen := map[string]bool{}
			for range 4 {
				seen[testwait.Receive(t, "other event while CI event is blocked", otherReady)] = true
			}
			for _, event := range []string{"push", "pull_request_review_comment", "repository_ruleset", "app_mention"} {
				if !seen[event] {
					t.Errorf("other lane did not handle %s", event)
				}
			}
			close(ciRelease)
			seen = map[string]bool{}
			for range 2 {
				seen[testwait.Receive(t, "CI event", seenCI)] = true
			}
			if !seen["check_run"] || !seen["workflow_job"] {
				t.Error("CI lane did not handle both events")
			}
			for range 6 {
				testwait.Receive(t, "the provider to confirm a handled delivery", acknowledged)
			}
		})
	}
}
