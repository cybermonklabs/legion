//go:build unix

package natsgrant_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func TestDispatchGrantPublishesOnlyThePrivateRecordFamily(t *testing.T) {
	t.Parallel()
	grant := natsgrant.Dispatch("private-record-dispatch", storeWords)
	withoutPrivateRecords := natsgrant.Dispatch("private-record-dispatch", storeWords)
	privateRecords := contracts.PrivateSubject("*", contracts.DispatchRecordTopicPrefix+">")
	withoutPrivateRecords.Publish = slices.DeleteFunc(slices.Clone(withoutPrivateRecords.Publish), func(subject string) bool {
		return subject == privateRecords
	})
	seed, public := testnats.User(t)
	deniedSeed, deniedPublic := testnats.User(t)
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: public, Grant: streamNamesServerGrant(grant)},
		testnats.GrantedUser{Public: deniedPublic, Grant: streamNamesServerGrant(withoutPrivateRecords)},
	)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.AddStream(&natsgo.StreamConfig{
		Name: bus.Stream, Subjects: bus.StreamCarriedSubjects(), Storage: natsgo.MemoryStorage,
	})
	require.NoError(t, err)
	bustest.CarryPrivateRecords(t, js)

	conn, refusals := streamNamesConnection(t, server.URL(), seed, "dispatch")
	denied, deniedRefusals := streamNamesConnection(t, server.URL(), deniedSeed, "dispatch without private records")
	allowed := []string{
		"private.PRIV.notifications.dispatch.record.PRIV.PRIV-1.plan.recorded",
		"private.PRIV.notifications.dispatch.record.PRIV.PRIV-1.step.recorded",
		"private.OTHER.notifications.dispatch.record.OTHER.OTHER-2.plan.recorded",
		"private.OTHER.notifications.dispatch.record.OTHER.OTHER-2.step.recorded",
	}
	for _, subject := range allowed {
		requireDispatchPublishDenied(t, denied, deniedRefusals, subject)
	}
	for _, subject := range []string{
		"private.PRIV.notifications.dispatch.issue.PRIV.PRIV-1.comment.created",
		"private.PRIV.notifications.legion.PRIV.state",
		"private.PRIV.notifications.role.PRIV.controller",
		"private.PRIV.notifications.agent.PRIV.session",
		"private.PRIV.notifications.github.acme.widgets.pull_request",
		"private.PRIV.notifications.dispatch.records.PRIV.PRIV-1.plan.recorded",
		"notifications.envoy.resume.session",
	} {
		requireDispatchPublishDenied(t, conn, refusals, subject)
	}
	info, err := js.StreamInfo(bus.Stream)
	require.NoError(t, err)
	require.Zero(t, info.State.Msgs, "refused publications must not reach the stream")

	for _, writer := range []struct {
		conn     *natsgo.Conn
		refusals <-chan error
	}{
		{conn, refusals},
		{denied, deniedRefusals},
	} {
		subject := "notifications.dispatch.record.PUBLIC.PUBLIC-1.step.recorded"
		ack := dispatchCIRequest(t, writer.conn, writer.refusals, subject, []byte(subject))
		var published natsgo.PubAck
		require.NoError(t, json.Unmarshal(ack.Data, &published))
		require.Equal(t, bus.Stream, published.Stream, "the public record control was not stored: %s", ack.Data)
		require.NotZero(t, published.Sequence)
	}
	for _, subject := range allowed {
		ack := dispatchCIRequest(t, conn, refusals, subject, []byte(subject))
		var published natsgo.PubAck
		require.NoError(t, json.Unmarshal(ack.Data, &published))
		require.Equal(t, bus.Stream, published.Stream, "the private record was not stored: %s", ack.Data)
		require.NotZero(t, published.Sequence)
		stored, err := js.GetMsg(bus.Stream, published.Sequence)
		require.NoError(t, err)
		require.Equal(t, subject, stored.Subject)
		require.Equal(t, []byte(subject), stored.Data)
	}
	info, err = js.StreamInfo(bus.Stream)
	require.NoError(t, err)
	require.Equal(t, uint64(len(allowed)+2), info.State.Msgs)
}

func requireDispatchPublishDenied(t *testing.T, conn *natsgo.Conn, refusals <-chan error, subject string) {
	t.Helper()
	require.NoError(t, conn.Publish(subject, []byte(subject)))
	require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
	err := testwait.Receive(t, "the server's refusal of "+subject, refusals)
	require.True(t, errors.Is(err, natsgo.ErrPermissionViolation), "publish %s: %v", subject, err)
	require.True(t, strings.Contains(err.Error(), `Publish to "`+subject+`"`), "publish %s was refused for another subject: %v", subject, err)
}
