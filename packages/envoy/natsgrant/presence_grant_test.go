package natsgrant_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/presence"
)

func TestEveryListenerPutsAndStopsPresenceAndHostAndDispatchCannotPut(t *testing.T) {
	t.Parallel()
	const (
		machine = "example-host-a"
		keys    = "$JS.API.STREAM.INFO.KV_" + native.PresenceBucket
		records = "$JS.API.DIRECT.GET.KV_" + native.PresenceBucket
	)
	users := []struct {
		name, prefix  string
		grant         natsgrant.Permissions
		reads, writes bool
		unlisted      string
	}{
		{"Listener", "_INBOX", natsgrant.Listener(machine, storeWords), true, true, ""},
		{"ListenerHost", "_INBOX", natsgrant.ListenerHost(machine, storeWords), true, true, ""},
		{"WebhookListener", "_INBOX", natsgrant.WebhookListener(machine, storeWords), true, true, ""},
		{"WebhookListenerHost", "_INBOX", natsgrant.WebhookListenerHost(machine, storeWords), true, true, ""},
		{"Edge", natsgrant.EdgeInboxPrefix(machine), edge(t, machine, "PRIV"), true, true, records},
		{"Host", "_INBOX", natsgrant.Host(machine), false, false, keys},
		{"Dispatch", "_INBOX", natsgrant.Dispatch(machine, storeWords), true, false, ""},
		{"DispatchListener", "_INBOX", natsgrant.DispatchListener(machine, storeWords), true, false, records},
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
	const running = "ses_running"
	_, err := presence.Write(testnats.Context(t), admin, running, native.Presence{SessionID: running, ClientInstanceID: "process-1"})
	require.NoError(t, err)

	for i, user := range users {
		t.Run(user.name, func(t *testing.T) {
			conn, errs := streamNamesConnection(t, server.URL(), seeds[i], user.name, natsgo.CustomInboxPrefix(user.prefix))
			js, err := jetstream.New(conn)
			require.NoError(t, err)
			record := native.Presence{SessionID: "ses_" + user.name, ClientInstanceID: "process-1"}
			key, err := native.PresenceKeySubject(record.SessionID, record.ClientInstanceID)
			require.NoError(t, err)

			_, refusal := answerOrRefusal(t, errs, func(ctx context.Context) error {
				_, err := conn.RequestWithContext(ctx, "$JS.API.STREAM.CREATE.KV_"+native.PresenceBucket, nil)
				return err
			})
			requirePublishRefused(t, refusal, "$JS.API.STREAM.CREATE.KV_"+native.PresenceBucket)

			for _, own := range []struct {
				key    string
				writes bool
			}{{native.ListenersKey, user.writes}, {native.ReadServiceKey, false}} {
				err, refusal := answerOrRefusal(t, errs, func(ctx context.Context) error {
					var last presence.ServiceRecord
					if user.writes {
						var err error
						if last, err = presence.ReadServiceRecord(ctx, js, own.key); err != nil {
							return err
						}
					}
					_, err := presence.WriteServiceRecord(ctx, conn, own.key, last)
					return err
				})
				if !own.writes {
					requirePublishRefused(t, refusal, "$KV."+native.PresenceBucket+"."+own.key)
					continue
				}
				require.NoError(t, refusal, "the server refused the record under %s", own.key)
				require.NoError(t, err, "the record under %s", own.key)
			}

			err, refusal = answerOrRefusal(t, errs, func(ctx context.Context) error {
				listed, err := presence.ListSessions(ctx, js, time.Now())
				if err != nil {
					return err
				}
				if !slices.ContainsFunc(listed, func(held presence.SessionPresence) bool { return held.SessionID == running }) {
					return fmt.Errorf("the list lacks %s: %+v", running, listed)
				}
				return nil
			})
			if user.unlisted != "" {
				requirePublishRefused(t, refusal, user.unlisted)
			} else {
				require.NoError(t, refusal, "the server refused the list")
				require.NoError(t, err, "the list")
			}

			err, refusal = answerOrRefusal(t, errs, func(ctx context.Context) error {
				_, err := presence.Write(ctx, conn, record.SessionID, record)
				return err
			})
			if !user.writes {
				requirePublishRefused(t, refusal, key)
				err, refusal = answerOrRefusal(t, errs, func(ctx context.Context) error {
					_, err := presence.ReadSession(ctx, js, record.SessionID)
					return err
				})
				if !user.reads {
					require.ErrorIs(t, refusal, natsgo.ErrPermissionViolation, "the server did not refuse the read")
					return
				}
				require.NoError(t, refusal, "the server refused the read")
				require.NoError(t, err, "the read")
				return
			}
			require.NoError(t, refusal, "the server refused the put")
			require.NoError(t, err, "the put")

			var held presence.SessionPresence
			var outcome presence.StopOutcome
			err, refusal = answerOrRefusal(t, errs, func(ctx context.Context) error {
				var err error
				if held, err = presence.ReadSession(ctx, js, record.SessionID); err != nil {
					return err
				}
				if len(held.Entries) != 1 {
					return fmt.Errorf("the session holds %d records, want the one just put", len(held.Entries))
				}
				outcome, err = presence.StopIf(ctx, js, record.SessionID, presence.StopConditions{
					ClientInstanceID: record.ClientInstanceID, Revision: held.Entries[0].Revision, EndedAt: held.Entries[0].StoredAt,
				})
				if err != nil {
					return err
				}
				held, err = presence.ReadSession(ctx, js, record.SessionID)
				return err
			})
			require.NoError(t, refusal, "the server refused the stop")
			require.NoError(t, err, "the stop")
			require.Equal(t, presence.StopOutcome{Result: presence.Stopped}, outcome)
			require.False(t, held.Present, "the stopped record is still there: %+v", held.Entries)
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

func TestDispatchReadsPresenceAndHoldsNoOtherCallOnIt(t *testing.T) {
	t.Parallel()
	grant := natsgrant.Dispatch("example-dispatch", storeWords)
	stream := "KV_" + native.PresenceBucket
	reads := []string{"$JS.API.STREAM.INFO." + stream, "$JS.API.STREAM.MSG.GET." + stream, "$JS.API.DIRECT.GET." + stream}
	var named []string
	for _, entry := range slices.Concat(grant.Publish, grant.PublishDeny, grant.Subscribe, grant.SubscribeDeny) {
		if strings.Contains(entry, native.PresenceBucket) {
			named = append(named, entry)
		}
	}
	require.Equal(t, reads, named, "Dispatch's entries that name the presence bucket")
	for _, read := range reads {
		require.True(t, publishes(grant, read), "Dispatch does not publish %s", read)
	}
	for _, call := range []string{
		"$KV." + native.PresenceBucket + ".>",
		"$JS.API.CONSUMER.CREATE." + stream + ".>",
		"$JS.API.STREAM.UPDATE." + stream,
		"$JS.API.DIRECT.GET." + stream + ".>",
	} {
		require.False(t, allowsSomeOf(grant, call), "Dispatch publishes a subject of %s", call)
	}
}
