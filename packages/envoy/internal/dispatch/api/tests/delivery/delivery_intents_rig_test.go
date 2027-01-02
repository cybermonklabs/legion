//go:build testhooks

package delivery_test

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type intentRig struct {
	*readAsBeforeRig
	served   *api.ServerForTest
	listened *listenerLog
}

func newIntentRig(t *testing.T, project string, listener *readAsBeforeListener, fake *clocktest.Fake, options testserver.TestServerOptions) *intentRig {
	t.Helper()
	listened := newListenerLog(listener.Envoy)
	options.EnvoyURL = listener.URL
	if fake == nil {
		options.EnvoyTimeout = apitest.PastAnyRun
	} else {
		listener.calls.On(fake)
		options.Clock = fake
	}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	issue := apitest.CreateInteractionIssue(t, handler, project, "Deliveries read as before", "before")
	return &intentRig{
		readAsBeforeRig: &readAsBeforeRig{handler: handler, database: database, served: served, listener: listener, clock: fake, issue: issue.Key},
		served:          served,
		listened:        listened,
	}
}

// listenerLog reads what Envoy was asked and sent, and can hold all of it.
type listenerLog struct {
	*envoytest.Envoy

	mu   sync.Mutex
	gate chan struct{}
}

func newListenerLog(listener *envoytest.Envoy) *listenerLog {
	l := &listenerLog{Envoy: listener}
	listener.Before(func(ctx context.Context, _ envoytest.Call) error {
		l.mu.Lock()
		gate := l.gate
		l.mu.Unlock()
		if gate == nil {
			return nil
		}
		select {
		case <-gate:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	return l
}

func (l *listenerLog) Mark() int { return len(l.Each("")) }

func (l *listenerLog) Since(mark int) []envoytest.Call { return l.Each("")[mark:] }

func (l *listenerLog) sendsOf(message string) []envoytest.Call {
	return slices.DeleteFunc(l.Each(""), func(call envoytest.Call) bool { return !call.Sends() || call.Send.Text != message })
}

func (l *listenerLog) awaitSendOf(t *testing.T, message string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("a send of %q to reach Envoy", message), func() (int, bool) {
		sends := len(l.sendsOf(message))
		return sends, sends > 0
	})
}

func (l *listenerLog) Hold(t *testing.T) func() {
	t.Helper()
	gate := make(chan struct{})
	l.mu.Lock()
	if l.gate != nil {
		l.mu.Unlock()
		t.Fatal("Envoy is held already")
	}
	l.gate = gate
	l.mu.Unlock()
	release := sync.OnceFunc(func() {
		l.mu.Lock()
		l.gate = nil
		l.mu.Unlock()
		close(gate)
	})
	testcleanup.Add(t, release)
	return release
}

func intentShapes(t *testing.T, database *store.Store, posts ...string) []string {
	t.Helper()
	var shapes []string
	for _, intent := range testserver.IntentsOf(t, database, posts...) {
		shape := fmt.Sprintf("%s %s attempt %d %s", intent.PostKind, intent.Target, intent.Attempt, intent.State)
		if intent.LastError != nil {
			shape += ": " + *intent.LastError
		}
		shapes = append(shapes, shape)
	}
	return shapes
}

func awaitIntentOfMessage(t *testing.T, database *store.Store, body string) (string, []model.DeliveryIntent) {
	t.Helper()
	intents := testwait.Until(t, fmt.Sprintf("the message %q to commit its delivery intent", body), func() ([]model.DeliveryIntent, bool) {
		intents, err := testserver.ReadDeliveryIntents(context.Background(), database.Pool,
			`post_id in (select id from messages where body = $1)`, body)
		if err != nil {
			t.Fatalf("read the delivery intents of the message %q: %v (delivery_intents is the table of dispatch://INFRA-7343's W2, and the writers commit their intents in it from its W3)", body, err)
		}
		return intents, len(intents) > 0
	})
	return intents[0].PostID, intents
}
