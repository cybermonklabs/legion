package natsgrant_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/presence"
)

func TestCatchupAloneWritesPresenceAndListenersAndDispatchReadIt(t *testing.T) {
	t.Parallel()
	const (
		machine = "example-host-a"
		records = "$KV." + native.PresenceBucket + "."
	)
	users := []struct {
		name, prefix  string
		grant         natsgrant.Permissions
		reads, writes bool
	}{
		{"Listener", "_INBOX", natsgrant.Listener(machine, storeWords), true, false},
		{"WebhookListener", "_INBOX", natsgrant.WebhookListener(machine, storeWords), true, false},
		{"DispatchListener", "_INBOX", natsgrant.DispatchListener(machine, storeWords), true, false},
		{"Dispatch", "_INBOX", natsgrant.Dispatch(machine, storeWords), true, false},
		{"Host", "_INBOX", natsgrant.Host(machine), false, false},
		{"CatchupStore", natsgrant.CatchupStoreInbox, natsgrant.FamilyDeny(natsgrant.CatchupStore(), natsgrant.FamilyGrantCatchupStore), true, true},
	}
	seeds := make([]string, len(users))
	granted := make([]testnats.GrantedUser, len(users))
	for i, user := range users {
		seed, public := testnats.User(t)
		seeds[i] = seed
		granted[i] = testnats.GrantedUser{Public: public, Grant: streamNamesServerGrant(user.grant)}
	}
	server := testnats.StartGranted(t, granted...)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	testnats.CreateKeyValueOn(t, admin, &natsgo.KeyValueConfig{Bucket: native.PresenceBucket})
	const read = "ses_read"
	_, err := presence.Write(testnats.Context(t), admin, read, native.Presence{SessionID: read, ClientInstanceID: "process-1"})
	require.NoError(t, err)

	for i, user := range users {
		t.Run(user.name, func(t *testing.T) {
			conn, errs := streamNamesConnection(t, server.URL(), seeds[i], user.name, natsgo.CustomInboxPrefix(user.prefix))
			js, err := jetstream.New(conn)
			require.NoError(t, err)
			ask := func(subject string) (answer, refusal error) {
				return answerOrRefusal(t, errs, func(ctx context.Context) error {
					_, err := conn.RequestWithContext(ctx, subject, nil)
					return err
				})
			}

			_, refusal := ask("$JS.API.STREAM.CREATE.KV_" + native.PresenceBucket)
			requirePublishRefused(t, refusal, "$JS.API.STREAM.CREATE.KV_"+native.PresenceBucket)

			own, err := native.PresenceKeySubject("ses_"+user.name, "process-1")
			require.NoError(t, err)
			for _, row := range []struct {
				subject string
				writes  bool
			}{{own, user.writes}, {records + "_read_service", user.writes}, {records + "_listeners", false}} {
				answer, refusal := ask(row.subject)
				if !row.writes {
					requirePublishRefused(t, refusal, row.subject)
					continue
				}
				require.NoError(t, refusal, "the server refused %s", row.subject)
				require.NoError(t, answer, "%s", row.subject)
			}

			var held presence.SessionPresence
			answer, refusal := answerOrRefusal(t, errs, func(ctx context.Context) error {
				var err error
				held, err = presence.ReadSession(ctx, js, read)
				return err
			})
			if !user.reads {
				require.ErrorIs(t, refusal, natsgo.ErrPermissionViolation, "the server did not refuse the read")
				return
			}
			require.NoError(t, refusal, "the server refused the read")
			require.NoError(t, answer, "the read")
			require.Len(t, held.Entries, 1)
		})
	}
}

func answerOrRefusal(t *testing.T, errs <-chan error, call func(ctx context.Context) error) (answer, refusal error) {
	t.Helper()
	ctx, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	answered := make(chan error, 1)
	go func() { answered <- call(ctx) }()
	select {
	case err := <-answered:
		return err, nil
	case err := <-errs:
		return nil, err
	}
}

func requirePublishRefused(t *testing.T, refusal error, subject string) {
	t.Helper()
	require.ErrorIs(t, refusal, natsgo.ErrPermissionViolation, "the server did not refuse the publish to %s", subject)
	require.ErrorContains(t, refusal, `Publish to "`+subject+`"`)
}

func TestAListenerAndDispatchReadPresenceAndHoldNoOtherCallOnIt(t *testing.T) {
	t.Parallel()
	const machine = "example-dispatch"
	stream := "KV_" + native.PresenceBucket
	reads := []string{"$JS.API.STREAM.INFO." + stream, "$JS.API.STREAM.MSG.GET." + stream, "$JS.API.DIRECT.GET." + stream}
	for name, grant := range map[string]natsgrant.Permissions{
		"Listener":         natsgrant.Listener(machine, storeWords),
		"WebhookListener":  natsgrant.WebhookListener(machine, storeWords),
		"DispatchListener": natsgrant.DispatchListener(machine, storeWords),
		"Dispatch":         natsgrant.Dispatch(machine, storeWords),
	} {
		var named []string
		for _, entry := range slices.Concat(grant.Publish, grant.PublishDeny, grant.Subscribe, grant.SubscribeDeny) {
			if strings.Contains(entry, native.PresenceBucket) {
				named = append(named, entry)
			}
		}
		require.Equal(t, reads, named, "%s's entries that name the presence bucket", name)
		for _, read := range reads {
			require.True(t, publishes(grant, read), "%s does not publish %s", name, read)
		}
		for _, call := range []string{
			"$KV." + native.PresenceBucket + ".>",
			"$JS.API.CONSUMER.CREATE." + stream + ".>",
			"$JS.API.STREAM.UPDATE." + stream,
			"$JS.API.DIRECT.GET." + stream + ".>",
		} {
			require.False(t, allowsSomeOf(grant, call), "%s publishes a subject of %s", name, call)
		}
	}
}
