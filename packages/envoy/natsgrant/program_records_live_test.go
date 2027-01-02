//go:build unix

package natsgrant_test

import (
	"encoding/json"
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

func TestARecordLetsAProgramPublishAndReadItsTopicsAloneOnAServer(t *testing.T) {
	const topic, other, published = "notifications.team.deploys", "notifications.team.other", "notifications.team.program.billing"
	contextID := strings.Repeat("a", 64)
	name := programNamed(t, clusterIssuer, billingAccount)
	records, err := natsgrant.ParseProgramRecords([]byte(billingFile(`,"publish":["`+published+`"],"consumers":["`+topic+`"]`)), nil, storeWords)
	require.NoError(t, err)
	unrecorded, err := natsgrant.Program(name, contextID)
	require.NoError(t, err)
	recorded, err := natsgrant.Program(name, contextID)
	require.NoError(t, err)
	recorded.Publish = append(recorded.Publish, records.Program(name).PublishEntries(name)...)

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
	for _, subject := range []string{other, topic} {
		_, err := adminJS.Publish(subject, []byte(subject), nats.Context(testnats.Context(t)))
		require.NoError(t, err)
	}
	inbox := nats.CustomInboxPrefix("_INBOX_envoy.session." + name + "." + contextID + ".catchup")
	conn, errs := intakeSeedConnection(t, server.URL(), seed, inbox)
	plain, plainErrs := intakeSeedConnection(t, server.URL(), plainSeed, inbox)

	consumer := natsgrant.ProgramConsumerName(name, topic)
	on := bus.Stream + "." + consumer
	create := "$JS.API.CONSUMER.CREATE." + on
	body := func(config nats.ConsumerConfig) map[string]any {
		return map[string]any{"stream_name": bus.Stream, "config": config}
	}
	config := protectedServerConfig(consumer, topic)
	changed, unfiltered, several := config, config, config
	changed.FilterSubject, unfiltered.FilterSubject, several.FilterSubject = other, "", ""
	several.FilterSubjects = []string{topic, other}
	for form, config := range map[string]nats.ConsumerConfig{"another filter": changed, "no filter": unfiltered, "several filters": several} {
		answer := protectedServerRequest(t, conn, create+"."+topic, body(config))
		var reply map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(answer.Data, &reply), form)
		require.NotEmpty(t, reply["error"], "%s: the server took a create whose body reads more than its subject names: %s", form, answer.Data)
		_, err := adminJS.ConsumerInfo(bus.Stream, consumer, nats.Context(testnats.Context(t)))
		require.ErrorIs(t, err, nats.ErrConsumerNotFound, form)
	}
	protectedServerRefused(t, conn, errs, create, body(unfiltered))
	protectedServerRefused(t, conn, errs, create+"."+other, body(changed))
	protectedServerRefused(t, conn, errs, "$JS.API.CONSUMER.DURABLE.CREATE."+on, body(config))
	protectedServerRefused(t, conn, errs, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+name+"."+topic, body(protectedServerConfig(name, topic)))
	protectedServerRefused(t, plain, plainErrs, create+"."+topic, body(config))

	protectedServerCreate(t, conn, config, true)
	protectedServerAPI(t, conn, "$JS.API.CONSUMER.INFO."+on, nil)
	message := protectedServerPull(t, conn, consumer)
	require.Equal(t, topic, string(message.Data), "the consumer hands out its own topic and not the one stored before it")
	protectedServerAck(t, conn, message)
	protectedServerRefused(t, conn, errs, "$JS.API.CONSUMER.DELETE."+on, nil)
	protectedServerRefused(t, plain, plainErrs, "$JS.API.CONSUMER.MSG.NEXT."+on, map[string]any{"batch": 1})

	require.NotNil(t, publishAnswer(t, conn, errs, published, "recorded"), "the record's topic")
	stored, err := adminJS.GetLastMsg(bus.Stream, published, nats.Context(testnats.Context(t)))
	require.NoError(t, err)
	require.Equal(t, "recorded", string(stored.Data))
	require.Nil(t, publishAnswer(t, conn, errs, topic, "recorded"), "a topic that the program only reads")
	require.Nil(t, publishAnswer(t, conn, errs, published+".x", "recorded"), "a topic below the record's")
	require.Nil(t, publishAnswer(t, plain, plainErrs, published, "unrecorded"), "control: without a record the topic is refused")
}
