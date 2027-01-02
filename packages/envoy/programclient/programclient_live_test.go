//go:build natslive

package programclient_test

import (
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/program"
	"github.com/sjawhar/envoy/programclient"
	"github.com/sjawhar/envoy/publish"
)

const (
	issuer  = "https://kubernetes.example.com"
	account = "system:serviceaccount:billing:reports"
	topic   = native.ProgramTopicPrefix + "billing.reports"
	other   = native.ProgramTopicPrefix + "billing.invoices"
)

type token string

func (t token) Read() (string, error) { return string(t), nil }

func signedIn(t *testing.T) token {
	t.Helper()
	claims, err := json.Marshal(map[string]any{"iss": issuer, "sub": account, "exp": time.Now().Add(time.Hour).Unix()})
	require.NoError(t, err)
	encode := base64.RawURLEncoding.EncodeToString
	return token(encode([]byte(`{"alg":"none"}`)) + "." + encode(claims) + ".unsigned")
}

func connects(t *testing.T, rights natsgrant.ProgramRights) (*programclient.Client, jetstream.JetStream) {
	t.Helper()
	name, err := program.Name(issuer, account)
	require.NoError(t, err)
	contextID, err := program.Rights(name).ContextID(name)
	require.NoError(t, err)
	grant, err := natsgrant.Program(name, contextID)
	require.NoError(t, err)
	tokens := signedIn(t)
	server := testnats.StartGranted(t, testnats.GrantedUser{User: natscred.ProgramUser, Password: string(tokens), Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: append(grant.Publish, rights.PublishEntries(name)...), Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}})
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	testnats.CreateStreamOn(t, admin, nats.StreamConfig{
		Name: bus.Stream, Subjects: []string{"notifications.team.>"}, Storage: nats.MemoryStorage,
		MaxAge: contracts.DeliveryDuplicateWindow, Duplicates: contracts.DeliveryDuplicateWindow,
	})
	js, err := jetstream.New(admin, testnats.RequestTimeout(t))
	require.NoError(t, err)

	client, err := programclient.Connect([]string{server.URL()}, tokens)
	require.NoError(t, err)
	t.Cleanup(client.Close)
	require.Equal(t, name, client.Name())
	return client, js
}

func stored(t *testing.T, js jetstream.JetStream) uint64 {
	t.Helper()
	stream, err := js.Stream(testnats.Context(t), bus.Stream)
	require.NoError(t, err)
	return stream.CachedInfo().State.Msgs
}

func envelope(topic, text string) listenerwire.Envelope {
	return listenerwire.Envelope{
		EventID: "event-" + text, Source: "program", SourceEventID: "source-" + text, Topic: topic, DedupeKey: "the same for each",
		IssuedAt: time.Now().UnixMilli(), PayloadSummary: text, TraceID: "trace-" + text,
	}
}

func message(t *testing.T, topic, text string) publish.ProgramMessage {
	t.Helper()
	made, err := publish.NewProgramMessage(envelope(topic, text))
	require.NoError(t, err)
	return made
}

func requireRefused(t *testing.T, err error, reason publish.Reason) {
	t.Helper()
	var refused *publish.Refused
	require.ErrorAs(t, err, &refused)
	require.Equal(t, reason, refused.Reason, "%v", err)
}

func TestTwoMessagesUnderOneDedupeKeyAreStoredAndARepeatIsNot(t *testing.T) {
	t.Parallel()
	client, js := connects(t, natsgrant.ProgramRights{Publish: []string{topic}})
	first, second := message(t, topic, "first"), message(t, topic, "second")
	for _, row := range []struct {
		sent publish.ProgramMessage
		want publish.Stored
	}{
		{first, publish.Stored{Result: publish.ResultStored, Sequence: 1}},
		{first, publish.Stored{Result: publish.ResultDuplicate, Sequence: 1}},
		{second, publish.Stored{Result: publish.ResultStored, Sequence: 2}},
	} {
		got, err := client.Publish(t.Context(), row.sent)
		require.NoError(t, err)
		require.Equal(t, row.want, got)
	}
	require.EqualValues(t, 2, stored(t, js))
}

func TestAMessageThatNoReaderTakesIsRefusedBeforeItIsSent(t *testing.T) {
	t.Parallel()
	client, js := connects(t, natsgrant.ProgramRights{Publish: []string{native.ProgramTopicPrefix + ">"}})
	for name, row := range map[string]struct {
		change func(*listenerwire.Envelope)
		reason publish.Reason
	}{
		"a role":                   {func(e *listenerwire.Envelope) { e.Role = "reviewer" }, publish.ReasonEnvelope},
		"the source of an agent":   {func(e *listenerwire.Envelope) { e.Source = "agent" }, publish.ReasonEnvelope},
		"no trace":                 {func(e *listenerwire.Envelope) { e.TraceID = "" }, publish.ReasonEnvelope},
		"a topic of an agent":      {func(e *listenerwire.Envelope) { e.Topic = "notifications.agent.ses_a" }, publish.ReasonSubject},
		"a topic with a wildcard":  {func(e *listenerwire.Envelope) { e.Topic = native.ProgramTopicPrefix + "billing.>" }, publish.ReasonSubject},
		"a topic with no own part": {func(e *listenerwire.Envelope) { e.Topic = native.ProgramTopicPrefix }, publish.ReasonSubject},
	} {
		env := envelope(topic, "a report")
		row.change(&env)
		made, err := publish.NewProgramMessage(env)
		var refused *publish.Refused
		require.ErrorAs(t, err, &refused, name)
		require.Equal(t, row.reason, refused.Reason, "%s: %v", name, err)
		_, err = client.Publish(t.Context(), made)
		requireRefused(t, err, publish.ReasonPublicationID)
	}
	require.Zero(t, stored(t, js))
	_, err := client.Publish(t.Context(), message(t, topic, "a report"))
	require.NoError(t, err, "the same message with nothing changed")
	require.EqualValues(t, 1, stored(t, js))
}

func TestAProgramReadsATopicWithAConsumerOfItsOwn(t *testing.T) {
	t.Parallel()
	client, js := connects(t, natsgrant.ProgramRights{Publish: []string{topic, other}, Consumers: []string{topic}})
	for _, sent := range []publish.ProgramMessage{message(t, topic, "first"), message(t, other, "elsewhere"), message(t, topic, "second")} {
		_, err := client.Publish(t.Context(), sent)
		require.NoError(t, err)
	}
	for _, want := range []string{"first", "second"} {
		consumer, err := client.Consumer(t.Context(), topic)
		require.NoError(t, err)
		got, err := consumer.Next(jetstream.FetchContext(testnats.Context(t)))
		require.NoError(t, err)
		read, err := listenerwire.DecodeEnvelope(got.Data())
		require.NoError(t, err)
		require.Equal(t, want, read.PayloadSummary)
		require.NoError(t, got.DoubleAck(testnats.Context(t)))
	}
	made, err := js.Consumer(testnats.Context(t), bus.Stream, natsgrant.ProgramConsumerName(client.Name(), topic))
	require.NoError(t, err)
	require.Equal(t, contracts.DeliveryDuplicateWindow, made.CachedInfo().Config.InactiveThreshold, "a consumer that nobody reads with has to end by itself")
}

func TestAProgramHearsThatItsRecordLacksATopic(t *testing.T) {
	t.Parallel()
	client, js := connects(t, natsgrant.ProgramRights{Publish: []string{topic}, Consumers: []string{topic}})
	_, err := client.Publish(t.Context(), message(t, other, "a report"))
	requireRefused(t, err, publish.ReasonOutsideGrant)
	_, err = client.Consumer(t.Context(), other)
	requireRefused(t, err, publish.ReasonOutsideGrant)
	require.Zero(t, stored(t, js))
}

func TestNoProgramConnectsWithoutAnAccountOrAServer(t *testing.T) {
	t.Parallel()
	_, err := programclient.Connect(nil, signedIn(t))
	require.ErrorContains(t, err, "no address of a message server")
	_, err = programclient.Connect([]string{"nats://127.0.0.1:1"}, token("no token"))
	require.Error(t, err)
}
