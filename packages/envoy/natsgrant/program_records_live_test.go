//go:build unix

package natsgrant_test

import (
	"strings"
	"testing"

	nats "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestARecordLetsAProgramPublishOnItsTopicsAloneOnAServer(t *testing.T) {
	const read, published = "notifications.team.deploys", "notifications.team.program.billing"
	contextID := strings.Repeat("a", 64)
	name := programNamed(t, clusterIssuer, billingAccount)
	records, err := natsgrant.ParseProgramRecords([]byte(billingFile(`,"publish":["`+published+`"]`)), nil, storeWords)
	require.NoError(t, err)
	unrecorded, err := natsgrant.Program(name, contextID)
	require.NoError(t, err)
	recorded, err := natsgrant.Program(name, contextID)
	require.NoError(t, err)
	recorded.Publish = append(recorded.Publish, records.Program(name).Publish...)

	seed, public := testnats.User(t)
	plainSeed, plainPublic := testnats.User(t)
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: public, Grant: intakeTestGrant(recorded)},
		testnats.GrantedUser{Public: plainPublic, Grant: intakeTestGrant(unrecorded)},
	)
	bustest.ProvisionStream(t, []string{server.AdminURL}, testnatsstream.Settings{})
	admin := testnats.Connect(t, server.AdminURL)
	adminJS, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	inbox := nats.CustomInboxPrefix("_INBOX_envoy.session." + name + "." + contextID + ".catchup")
	conn, errs := intakeSeedConnection(t, server.URL(), seed, inbox)
	plain, plainErrs := intakeSeedConnection(t, server.URL(), plainSeed, inbox)

	for _, topic := range []string{published, read} {
		protectedServerRefused(t, conn, errs, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+name+"."+topic,
			map[string]any{"stream_name": bus.Stream, "config": protectedServerConfig(name, topic)})
	}
	require.NotNil(t, publishAnswer(t, conn, errs, published, "recorded"), "the record's topic")
	stored, err := adminJS.GetLastMsg(bus.Stream, published, nats.Context(testnats.Context(t)))
	require.NoError(t, err)
	require.Equal(t, "recorded", string(stored.Data))
	require.Nil(t, publishAnswer(t, conn, errs, read, "recorded"), "a topic that the record does not name")
	require.Nil(t, publishAnswer(t, conn, errs, published+".x", "recorded"), "a topic below the record's")
	require.Nil(t, publishAnswer(t, plain, plainErrs, published, "unrecorded"), "control: without a record the topic is refused")
}
