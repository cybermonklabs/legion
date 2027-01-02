//go:build natslive

package natsgrant_test

import (
	"context"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/publish"
	"github.com/sjawhar/envoy/testnatscallout"
)

func TestTheDaemonPublishesItsLanesUnderTheAuthServicesGrant(t *testing.T) {
	t.Parallel()
	const everyProject, oneProject = "system:serviceaccount:example:daemon", "system:serviceaccount:example:daemon-acme"
	now := time.Now().Truncate(time.Second)
	hub := testnatscallout.Start(t, "daemon/-/*="+everyProject+" daemon/-/-="+oneProject,
		func(_ context.Context, account string) (string, bool, time.Time, time.Time, error) {
			return account, false, now, now.Add(time.Hour), nil
		}, testnatscallout.DaemonProjects(oneProject, "ACME"))
	admin := hub.Admin(t)
	store, err := jetstream.New(admin)
	require.NoError(t, err)
	_, err = store.CreateStream(testnats.Context(t), jetstream.StreamConfig{Name: bus.Stream, Subjects: bus.StreamCarriedSubjects()})
	require.NoError(t, err)

	for _, login := range []struct {
		name, account, inbox string
		refused              []string
	}{
		{"every-project", everyProject, "_INBOX", nil},
		{"one-project", oneProject, natsgrant.InboxPrefix(oneProject), []string{
			contracts.LegionStateSubject("peer"), contracts.LegionWorkerSubject("peer"), "$JS.API.STREAM.INFO." + bus.Stream,
		}},
	} {
		t.Run(login.name, func(t *testing.T) {
			errs := make(chan error, 64)
			conn, err := natsgo.Connect(hub.URL(), natsgo.UserInfo(natscred.ServiceUser, login.account), natsgo.Name(t.Name()),
				natsgo.CustomInboxPrefix(login.inbox), natsgo.Timeout(10*time.Second),
				natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) { errs <- err }))
			require.NoError(t, err, "the auth service's log:\n%s", hub.ServiceLog())
			t.Cleanup(conn.Close)
			js, err := jetstream.New(conn)
			require.NoError(t, err)

			for _, subject := range append([]string{
				"notifications.legion.wake", contracts.LegionWakeSubject("acme"), "notifications.legion.acme.input.v1.ses_a.instruction",
				"$KV." + native.PresenceBucket + ".ses_a.process-1",
				"$JS.API.STREAM.INFO.KV_" + native.PresenceBucket, "$JS.API.STREAM.MSG.GET.KV_" + native.PresenceBucket,
			}, login.refused...) {
				_, refusal := answerOrRefusal(t, errs, func(ctx context.Context) error {
					_, err := conn.RequestWithContext(ctx, subject, nil)
					return err
				})
				requirePublishRefused(t, refusal, subject)
			}

			publisher, err := publish.New(conn, publish.Options{})
			require.NoError(t, err)
			state := contracts.LegionStateSubject("acme")
			id, err := publish.NewPublicationID("state:ACME:1", state, publish.NewNonce())
			require.NoError(t, err)
			stored, err := publisher.Stored(testnats.Context(t), state, id, listenerwire.Envelope{
				EventID: "evt-state-1", Source: "envoy", SourceEventID: "state:ACME:1", Topic: state, DedupeKey: "state:ACME:1",
				IssuedAt: now.UnixMilli(), PayloadSummary: "the daemon's state", TraceID: "trace-state-1",
			})
			require.NoError(t, err)
			require.Equal(t, publish.ResultStored, stored.Result)

			err, refusal := answerOrRefusal(t, errs, func(ctx context.Context) error {
				_, err := js.Publish(ctx, contracts.LegionWorkerSubject("acme"), []byte("a worker's event"))
				return err
			})
			require.NoError(t, refusal, "the server refused the worker lane")
			require.NoError(t, err)
		})
	}
}
