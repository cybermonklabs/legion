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
	"github.com/stretchr/testify/require"
)

func TestTheReceiverGivesItsStoreAContextBoundByItsClock(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	reached := make(chan context.Context, 1)
	rig := newRouteRig(t, func(c *receiver.Config) {
		c.Clock = fake
		c.Other = &recordingQueue{put: func(ctx context.Context, _ delivery.Message) error {
			reached <- ctx
			<-ctx.Done()
			return ctx.Err()
		}}
	})
	var answer *httptest.ResponseRecorder
	done := make(chan struct{})
	go func() {
		answer = rig.serve(signedRequest(t, delivery.GitHub, "/webhook/github", []byte(`{}`)))
		close(done)
	}()
	ctx := testwait.Receive(t, "store to receive its bounded context", reached)
	defer func() {
		fake.Advance(8 * time.Second)
		testwait.Receive(t, "receiver to release its queue write", done)
	}()
	_, shown := ctx.Deadline()
	require.True(t, shown, "the SDK must see a deadline even when the test clock owns its end")
	fake.Advance(8 * time.Second)
	testwait.Receive(t, "receiver to answer its clock's deadline", done)
	require.ErrorIs(t, ctx.Err(), context.DeadlineExceeded)
	require.Equal(t, http.StatusServiceUnavailable, answer.Code)
}
