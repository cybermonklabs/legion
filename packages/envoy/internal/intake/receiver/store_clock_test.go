package receiver_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/receiver"
	"github.com/stretchr/testify/require"
)

func TestTheReceiverGivesItsStoreAContextBoundByItsClock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		route delivery.Route
		path  string
		bound time.Duration
	}{
		{delivery.GitHub, "/webhook/github", 6500 * time.Millisecond},
		{delivery.Slack, "/webhook/slack", time.Second},
	} {
		t.Run(string(tc.route), func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			fake := clocktest.New(start)
			reached := make(chan context.Context, 1)
			rig := newRouteRig(t, func(c *receiver.Config) {
				c.Clock = fake
				c.Other = &recordingQueue{put: func(ctx context.Context, _ delivery.Message) error {
					reached <- ctx
					<-ctx.Done()
					return ctx.Err()
				}}
			})
			request := signedRequest(t, tc.route, tc.path, []byte(`{}`))
			var answer *httptest.ResponseRecorder
			done := make(chan struct{})
			go func() {
				answer = rig.serve(request)
				close(done)
			}()
			ctx := testwait.Receive(t, "store to receive its bounded context", reached)
			defer func() {
				fake.Advance(8 * time.Second)
				testwait.Receive(t, "receiver to release its queue write", done)
			}()
			_, shown := ctx.Deadline()
			require.True(t, shown, "the SDK must see a deadline even when the test clock owns its end")
			fake.Advance(tc.bound - time.Millisecond)
			require.NoError(t, ctx.Err(), "the store still has work time before the route deadline")
			fake.Advance(time.Millisecond)
			require.ErrorIs(t, ctx.Err(), context.DeadlineExceeded, "the store must stop at the route deadline")
			testwait.Receive(t, "receiver to answer its clock's deadline", done)
			require.Equal(t, http.StatusServiceUnavailable, answer.Code)
		})
	}
}
