//go:build unix

package natsgrant_test

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

// The program beside an agent (internal/beside) names a person on the word of an envelope that says it
// is Dispatch's. So no session may put one where a session's messages are, its own included.
func TestASessionPutsNoEnvelopeWhereASessionsMessagesAre(t *testing.T) {
	own, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	sessionSeed, sessionPublic := testnats.User(t)
	controlSeed, controlPublic := testnats.User(t)
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: sessionPublic, Grant: streamNamesServerGrant(own)},
		testnats.GrantedUser{Public: controlPublic, Grant: streamNamesServerGrant(natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{">"}})},
	)
	session, refusals := streamNamesConnection(t, server.URL(), sessionSeed, "session")
	control, _ := streamNamesConnection(t, server.URL(), controlSeed, "control")
	for _, to := range []string{"ses_a", "ses_b"} {
		for _, subject := range []string{
			contracts.LegacyAgentSubject(to), "notifications.agent.EX." + to, "notifications.dispatch.agent.EX." + to, bus.DeliverSubject(to),
		} {
			arrived, err := control.SubscribeSync(subject)
			require.NoError(t, err)
			require.NoError(t, control.Flush())
			require.NoError(t, session.Publish(subject, []byte("forged")))
			require.NoError(t, session.Flush())
			require.ErrorIs(t, testwait.Receive(t, "the refusal of "+subject, refusals), natsgo.ErrPermissionViolation)
			require.NoError(t, control.Publish(subject, []byte("control")))
			first, err := arrived.NextMsg(10 * time.Second)
			require.NoError(t, err, "nothing arrives on %s, so the refusal proves nothing", subject)
			require.Equal(t, "control", string(first.Data), subject)
		}
	}
}
