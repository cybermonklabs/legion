//go:build natslive

package natsgrant_test

import (
	"context"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

// The requester runs under Dispatch's grant, and the service under that or under the grant of the
// listener beside Dispatch. Without the grant's row for the answers, the server refuses each answer and
// the request ends with none.
func TestTheServiceAnswersThroughTheRenderedDispatchGrant(t *testing.T) {
	const machine = "example-dispatch"
	replies := natsgrant.DispatchEndpointsReplyPrefix(machine)
	unanswering := natsgrant.Dispatch(machine, storeWords)
	unanswering.Publish = slices.DeleteFunc(slices.Clone(unanswering.Publish), func(entry string) bool { return entry == replies+".>" })
	require.Len(t, unanswering.Publish, len(natsgrant.Dispatch(machine, storeWords).Publish)-1)
	for _, row := range []struct {
		name     string
		service  natsgrant.Permissions
		answered bool
	}{
		{"under Dispatch's grant", natsgrant.Dispatch(machine, storeWords), true},
		{"under the grant of the listener beside Dispatch", natsgrant.DispatchListener(machine, storeWords), true},
		{"without the row for the answers", unanswering, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			serviceSeed, servicePublic := testnats.User(t)
			requesterSeed, requesterPublic := testnats.User(t)
			server := testnats.StartGranted(t,
				testnats.GrantedUser{Public: servicePublic, Grant: streamNamesServerGrant(row.service)},
				testnats.GrantedUser{Public: requesterPublic, Grant: streamNamesServerGrant(natsgrant.Dispatch(machine, storeWords))})
			service, serviceErrs := grantedConnection(t, server.URL(), serviceSeed)
			requester, _ := grantedConnection(t, server.URL(), requesterSeed, natsgo.CustomInboxPrefix(replies))
			for _, endpoint := range native.DispatchEndpoints() {
				_, err := service.QueueSubscribe(endpointSubject(t, endpoint, machine), bus.DispatchEndpointsQueue, func(msg *natsgo.Msg) {
					_ = msg.Respond([]byte(endpoint))
				})
				require.NoError(t, err)
			}
			require.NoError(t, service.FlushWithContext(testnats.Context(t)))
			for _, endpoint := range native.DispatchEndpoints() {
				subject := endpointSubject(t, endpoint, machine)
				if row.answered {
					answer, err := requester.RequestWithContext(testnats.Context(t), subject, nil)
					require.NoError(t, err, "request %s", subject)
					require.Equal(t, endpoint, string(answer.Data))
					continue
				}
				err := refusedRequest(t, serviceErrs, `Publish to "`+replies+".", func(ctx context.Context) error {
					_, err := requester.RequestWithContext(ctx, subject, nil)
					return err
				})
				require.ErrorIs(t, err, context.Canceled)
			}
		})
	}
}
