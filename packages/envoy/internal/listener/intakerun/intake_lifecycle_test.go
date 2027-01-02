package intakerun

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/queue"
	"github.com/sjawhar/envoy/internal/intake/queue/queuetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/webhook"
)

func TestListenerUsesConfiguredPubSubCIHandlerLimit(t *testing.T) {
	const inHand = 128
	confirming := make(chan struct{}, 1)
	allowConfirmation := make(chan struct{})
	fixture := queuetest.NewPubSub(t, func(ctx context.Context, operation, resource string) error {
		if operation == "Acknowledge" && strings.HasSuffix(resource, "/ci-pull") {
			select {
			case confirming <- struct{}{}:
			default:
			}
			select {
			case <-allowConfirmation:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	})
	for _, setting := range fixture.Env() {
		key, value, _ := strings.Cut(setting, "=")
		t.Setenv(key, value)
	}
	_, ciAddress := fixture.Addresses(t, "ci")
	_, otherAddress := fixture.Addresses(t, "other")
	failedAddress, _ := fixture.Addresses(t, "failed")
	t.Setenv(intakeReadCI, "PUBSUB://"+strings.TrimPrefix(ciAddress, "pubsub://"))
	t.Setenv(intakeReadOther, otherAddress)
	t.Setenv(intakeFailed, failedAddress)
	t.Setenv(intakeInHandCI, strconv.Itoa(inHand))
	t.Setenv(intakeFailureLimit, "90m")
	settings, err := ReadSettings(os.LookupEnv)
	if err != nil {
		t.Fatal(err)
	}
	work, _ := fixture.Queue(t, "ci")
	stamp := time.Now()
	for i := range inHand + 1 {
		putIntakeReplay(t, work, intakeGitHub("check_run", "capacity-"+strconv.Itoa(i), `{}`, stamp))
	}

	entered := make(chan string, inHand+1)
	finish := make(chan struct{}, 1)
	routes := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		entered <- req.Header.Get("X-GitHub-Delivery")
		select {
		case <-finish:
			w.WriteHeader(http.StatusOK)
		case <-req.Context().Done():
		}
	})
	stop, stopped, err := Start(testwait.Context(t), settings, routes, &webhook.WebhookConfig{}, metrics.New(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stop()
		testwait.ReceiveInCleanup(t, "the capacity reader to shut down", stopped)
	})
	for range inHand {
		testwait.Receive(t, "a CI delivery to enter a held handler", entered)
	}
	finish <- struct{}{}
	testwait.Receive(t, "the first provider confirmation to start", confirming)
	if id, ok := testwait.Within(entered, 200*time.Millisecond); ok {
		t.Fatalf("delivery %s entered while %d deliveries were still in hand", id, inHand)
	}
	close(allowConfirmation)
	testwait.Receive(t, "the next CI delivery after the first confirmation", entered)
}

func intakeGitHub(event, id, body string, at time.Time) delivery.Stored {
	return delivery.Stored{Route: delivery.GitHub, Header: http.Header{
		"X-Github-Event": {event}, "X-Github-Delivery": {id},
	}, Body: []byte(body), Received: at}
}

func putIntakeReplay(t *testing.T, q queue.Queue, stored delivery.Stored) {
	t.Helper()
	if err := q.Put(testwait.Context(t), stored.Message()); err != nil {
		t.Fatalf("queue %s: %v", stored.ID(), err)
	}
}
