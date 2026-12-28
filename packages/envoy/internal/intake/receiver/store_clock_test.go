package receiver_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/receiver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"
)

func TestTheReceiverGivesItsStoreAContextBoundByItsClock(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	reached := make(chan context.Context, 1)
	rig := newRouteRig(t, func(c *receiver.Config) {
		c.Clock = fake
		c.Store = &recordingStore{publish: func(ctx context.Context, _ *nats.Msg) (bool, error) {
			reached <- ctx
			<-ctx.Done()
			return false, ctx.Err()
		}}
	})
	var answer *httptest.ResponseRecorder
	done := make(chan struct{})
	go func() {
		answer = rig.serve(signedRequest(t, delivery.GitHub, "/webhook/github", []byte(`{}`)))
		close(done)
	}()
	ctx := testwait.Receive(t, "store to receive its bounded context", reached)
	defer func() { fake.Advance(7 * time.Second); testwait.Receive(t, "receiver to release its store", done) }()
	_, shown := ctx.Deadline()
	require.True(t, shown, "JetStream must see a deadline even when the test clock owns its end")
	fake.Advance(7 * time.Second)
	testwait.Receive(t, "receiver to answer its clock's deadline", done)
	require.ErrorIs(t, ctx.Err(), context.DeadlineExceeded)
	require.Equal(t, http.StatusServiceUnavailable, answer.Code)
}
