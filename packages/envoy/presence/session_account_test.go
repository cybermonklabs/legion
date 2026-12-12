//go:build natslive

package presence_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

// sessionPublish is the whole publish grant of ses_a's user in the session account: ses_a's own
// keys of the presence bucket and of the positions bucket, and no $JS.API subject.
var sessionPublish = []string{
	"$KV." + native.PresenceBucket + ".ses_a.*",
	"$KV." + native.PositionsBucket + ".ses_a.*",
}

// sessionAccountsConfig is the configuration of one server of two accounts, laid out as a
// deployment that gives native sessions an account of their own lays them out. STORE has
// JetStream, holds the admin, the no_auth_user a client with no credential connects as, and
// exports the key subjects of the presence bucket and of the positions bucket as services.
// SESSION has no JetStream, imports exactly those two services, and holds one user, session's,
// who may publish to publish and subscribe to nats.go's reply inboxes alone.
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

// sessionAccounts is a server sessionAccountsConfig lays out with sessionPublish as the session's
// grant: store, the admin's connection in STORE, which made the presence bucket and the positions
// bucket, as the provisioning table does, and reads them through js; and session, ses_a's
// connection in SESSION, whose asynchronous errors are errs.
type sessionAccounts struct {
	store   *natsgo.Conn
	js      jetstream.JetStream
	session *natsgo.Conn
	errs    <-chan error
}

// startSessionAccounts starts the server of sessionAccounts and makes its connections.
func startSessionAccounts(t *testing.T) *sessionAccounts {
	t.Helper()
	_, adminKey := testnats.User(t)
	sessionSeed, sessionKey := testnats.User(t)
	_, url := testnats.StartConfig(t, sessionAccountsConfig(adminKey, sessionKey, sessionPublish), nil, true)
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

// last is the last message under key in bucket, read from the bucket's stream by the admin.
func (s *sessionAccounts) last(t *testing.T, bucket, key string) *jetstream.RawStreamMsg {
	t.Helper()
	ctx := testnats.Context(t)
	stream, err := s.js.Stream(ctx, "KV_"+bucket)
	require.NoError(t, err)
	message, err := stream.GetLastMsgForSubject(ctx, "$KV."+bucket+"."+key)
	require.NoError(t, err, "the bucket %s holds no message under %s", bucket, key)
	return message
}

// A native session writes its presence on its own connection, from an account with no JetStream
// that imports the presence bucket's key subjects as a service, on one server of two accounts
// (sessionAccountsConfig), whose session user may publish ses_a's keys alone:
//   - Write of each of ses_a's presence vectors as that user stores the vector's exact bytes under
//     its key at the revision the write answered, which the admin reads back and native's codec
//     decodes to the vector's record; no permissions violation comes of it (granted);
//   - the same user's Write of ses_b's presence draws the server's permissions violation of the
//     key's subject, which Write answers as *Refused naming that violation, and ses_b's key keeps
//     the entry the admin wrote;
//   - the same user's open of the bucket's handle, jetstream.KeyValue, which first sends
//     $JS.API.STREAM.INFO.KV_envoy_presence, is refused, so a write through a handle could not run
//     there.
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
