//go:build natslive

package presence_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

var sessionContext = strings.Repeat("c4", 32)

func sessionPublish(t *testing.T) []string {
	t.Helper()
	position, err := native.NativePositionKeySubject("ses_a", sessionContext)
	require.NoError(t, err)
	return []string{
		"$KV." + native.PresenceBucket + ".ses_a.*",
		"$KV." + native.PositionsBucket + ".ses_a." + native.LegacyPositionToken,
		position,
	}
}

func sessionAccountsConfig(adminKey, sessionKey string, publish []string) string {
	services := []string{"$KV." + native.PresenceBucket + ".>", "$KV." + native.PositionsBucket + ".>"}
	quoted := make([]string, len(publish))
	for i, subject := range publish {
		quoted[i] = fmt.Sprintf("%q", subject)
	}
	return fmt.Sprintf(`jetstream {}
accounts {
  STORE: {
    jetstream: enabled
    users: [ { nkey: %q } ]
    exports: [ { service: %q }, { service: %q } ]
  }
  SESSION: {
    users: [ { nkey: %q, permissions: { publish: { allow: [%s] }, subscribe: { allow: [%q] } } } ]
    imports: [
      { service: { account: "STORE", subject: %q } },
      { service: { account: "STORE", subject: %q } }
    ]
  }
}
no_auth_user: %q
`, adminKey, services[0], services[1], sessionKey, strings.Join(quoted, ", "), natsgo.InboxPrefix+">", services[0], services[1], adminKey)
}

type sessionAccounts struct {
	store   *natsgo.Conn
	js      jetstream.JetStream
	session *natsgo.Conn
	errs    <-chan error
}

func startSessionAccounts(t *testing.T) *sessionAccounts {
	t.Helper()
	_, adminKey := testnats.User(t)
	sessionSeed, sessionKey := testnats.User(t)
	_, url := testnats.StartConfig(t, sessionAccountsConfig(adminKey, sessionKey, sessionPublish(t)), nil, true)
	store := testnats.Connect(t, url)
	t.Cleanup(store.Close)
	for _, bucket := range []string{native.PresenceBucket, native.PositionsBucket} {
		testnats.CreateKeyValueOn(t, store, &natsgo.KeyValueConfig{Bucket: bucket})
	}
	js, err := jetstream.New(store, testnats.RequestTimeout(t))
	require.NoError(t, err)
	session, errs := connectSeed(t, url, sessionSeed)
	return &sessionAccounts{store: store, js: js, session: session, errs: errs}
}

func (s *sessionAccounts) last(t *testing.T, bucket, key string) *jetstream.RawStreamMsg {
	t.Helper()
	ctx := testnats.Context(t)
	stream, err := s.js.Stream(ctx, "KV_"+bucket)
	require.NoError(t, err)
	message, err := stream.GetLastMsgForSubject(ctx, "$KV."+bucket+"."+key)
	require.NoError(t, err, "the bucket %s holds no message under %s", bucket, key)
	return message
}

func TestPresenceWriteFromTheSessionAccount(t *testing.T) {
	s := startSessionAccounts(t)
	ctx := testnats.Context(t)

	t.Run("the session's write stores the vector's value under its key", func(t *testing.T) {
		vectors := sessionVectors(t, "ses_a")
		require.NotEmpty(t, vectors)
		for _, v := range vectors {
			t.Run(v.Name, func(t *testing.T) {
				record := v.record(t)
				var revision uint64
				err := granted(t, s.errs, "the session's write of "+v.Key, func(ctx context.Context) error {
					var err error
					revision, err = presence.Write(ctx, s.session, "ses_a", record)
					return err
				})
				require.NoError(t, err)
				message := s.last(t, native.PresenceBucket, v.Key)
				require.Equal(t, revision, message.Sequence, "the revision the write answered")
				require.Equal(t, v.Value, string(message.Data), "the bytes stored under %s", v.Key)
				stored, err := native.DecodePresence(message.Data)
				require.NoError(t, err)
				var want map[string]any
				require.NoError(t, json.Unmarshal(v.Record, &want))
				require.Equal(t, want, recordOf(stored))
			})
		}
	})

	t.Run("the session's write to another session's key is refused", func(t *testing.T) {
		others := sessionVectors(t, "ses_b")
		require.NotEmpty(t, others, "the shared vectors hold a presence of ses_b")
		v := others[0]
		record := v.record(t)
		held, err := presence.Write(ctx, s.store, "ses_b", record)
		require.NoError(t, err, "the admin's write of ses_b's presence")
		err = refusedRequest(t, s.errs, `Publish to "$KV.`+native.PresenceBucket+"."+v.Key+`"`, func(ctx context.Context) error {
			_, err := presence.Write(ctx, s.session, "ses_b", record)
			return err
		})
		var refused *presence.Refused
		require.ErrorAs(t, err, &refused)
		require.ErrorIs(t, err, natsgo.ErrPermissionViolation, "the refusal is the server's permissions violation")
		message := s.last(t, native.PresenceBucket, v.Key)
		require.Equal(t, held, message.Sequence, "the refused write changed ses_b's key")
		require.Equal(t, v.Value, string(message.Data))
	})

	t.Run("the refused write under a context with no deadline ends at its own bound", func(t *testing.T) {
		v := sessionVectors(t, "ses_b")[0]
		record := v.record(t)
		js, err := jetstream.New(s.session)
		require.NoError(t, err)
		bound := js.Options().DefaultTimeout
		start := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
		fake := clocktest.New(start)
		returned := make(chan error, 1)
		go func() {
			_, err := presence.WriteOn(context.Background(), fake, s.session, "ses_b", record)
			returned <- err
		}()
		violation := testwait.Receive(t, "the server's permissions violation of the refused write", s.errs)
		require.Contains(t, violation.Error(), `Publish to "$KV.`+native.PresenceBucket+"."+v.Key+`"`)
		require.Equal(t, []time.Time{start.Add(bound)}, fake.Armed(), "the bound the write armed on its clock before it sent the put")
		fake.Advance(bound)
		err = testwait.Receive(t, "the refused write to return once its clock passed its bound", returned)
		var refused *presence.Refused
		require.ErrorAs(t, err, &refused)
		require.ErrorIs(t, err, natsgo.ErrPermissionViolation, "the refusal is the server's permissions violation")
		require.ErrorIs(t, err, context.DeadlineExceeded, "the write ended at a bound of its own")
	})

	t.Run("a bucket handle cannot open in the session account", func(t *testing.T) {
		js, err := jetstream.New(s.session, testnats.RequestTimeout(t))
		require.NoError(t, err)
		err = refusedRequest(t, s.errs, `Publish to "$JS.API.STREAM.INFO.KV_`+native.PresenceBucket+`"`, func(ctx context.Context) error {
			_, err := js.KeyValue(ctx, native.PresenceBucket)
			return err
		})
		require.Error(t, err)
	})
}

func TestPresenceWriteCarriesNoPublicationID(t *testing.T) {
	s := startSessionAccounts(t)
	ctx := testnats.Context(t)
	stream, err := s.js.Stream(ctx, "KV_"+native.PresenceBucket)
	require.NoError(t, err)
	vectors := sessionVectors(t, "ses_a")
	require.NotEmpty(t, vectors)
	v := vectors[0]
	a := v.record(t)
	b := a
	b.Title = a.Title + " (renamed)"
	var revisions []uint64
	var carried []string
	for _, record := range []native.Presence{a, b, a} {
		var revision uint64
		err := granted(t, s.errs, "the session's write of "+v.Key, func(ctx context.Context) error {
			var err error
			revision, err = presence.Write(ctx, s.session, "ses_a", record)
			return err
		})
		require.NoError(t, err)
		if len(revisions) == 0 || revision > revisions[len(revisions)-1] {
			message, err := stream.GetMsg(ctx, revision)
			require.NoError(t, err, "the message at revision %d", revision)
			require.Equal(t, "$KV."+native.PresenceBucket+"."+v.Key, message.Subject)
			carried = append(carried, message.Header.Values(natsgo.MsgIdHdr)...)
		}
		revisions = append(revisions, revision)
	}
	for i := 1; i < len(revisions); i++ {
		require.Greater(t, revisions[i], revisions[i-1], "write %d's revision", i+1)
	}
	last := s.last(t, native.PresenceBucket, v.Key)
	require.Equal(t, revisions[2], last.Sequence, "the key's last message")
	encoded, err := native.EncodePresence(a)
	require.NoError(t, err)
	require.Equal(t, string(encoded), string(last.Data), "the key holds A after A, B and A")
	require.Empty(t, carried, "the writes carry a publication id")
}
