//go:build natslive

package natsgrant_test

import (
	"context"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestTheListenerBesideDispatchAnswersItThroughItsGrant(t *testing.T) {
	t.Parallel()
	const machine = "example-dispatch"
	replies := natsgrant.DispatchEndpointsReplyPrefix(machine)
	dispatch := natsgrant.FamilyDeny(natsgrant.Dispatch(machine, storeWords), natsgrant.FamilyGrantDispatch)
	listener := natsgrant.FamilyDeny(natsgrant.DispatchListener(machine, storeWords), natsgrant.FamilyGrantDispatchListener)
	unanswering := listener
	unanswering.Publish = slices.DeleteFunc(slices.Clone(listener.Publish), func(entry string) bool { return entry == replies+".>" })
	require.Len(t, unanswering.Publish, len(listener.Publish)-1)
	for _, row := range []struct {
		name     string
		service  natsgrant.Permissions
		answered bool
	}{
		{"under the grant", listener, true},
		{"without the row for the answers", unanswering, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			serviceSeed, servicePublic := testnats.User(t)
			requesterSeed, requesterPublic := testnats.User(t)
			server := testnats.StartGranted(t,
				testnats.GrantedUser{Public: servicePublic, Grant: streamNamesServerGrant(row.service)},
				testnats.GrantedUser{Public: requesterPublic, Grant: streamNamesServerGrant(dispatch)})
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
				var body string
				failure, refusal := answerOrRefusal(t, serviceErrs, func(ctx context.Context) error {
					answer, err := requester.RequestWithContext(ctx, endpointSubject(t, endpoint, machine), nil)
					if err == nil {
						body = string(answer.Data)
					}
					return err
				})
				if row.answered {
					require.NoError(t, refusal, endpoint)
					require.NoError(t, failure, endpoint)
					require.Equal(t, endpoint, body)
					continue
				}
				require.ErrorIs(t, refusal, natsgo.ErrPermissionViolation, endpoint)
				require.ErrorContains(t, refusal, `Publish to "`+replies+".")
			}
		})
	}
}
