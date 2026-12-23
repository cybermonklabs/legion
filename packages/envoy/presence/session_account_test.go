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

// sessionContext is the context of ses_a whose native position key the session's user may write.
var sessionContext = strings.Repeat("c4", 32)

// sessionPublish is the whole publish grant of ses_a's user in the session account: ses_a's own
// presence keys, and of the positions bucket its legacy key and the exact native position key,
// n.<pkey>, of its context, and no $JS.API subject.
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
//   - that Write under a context with no deadline, which nothing else would end since the server
//     answers a refused publish with nothing, has armed its own bound, nats.go's JetStream default
//     timeout, the bound ReadSession takes too, on the clock it runs on (WriteOn) by the time the
//     server's violation arrives, and ends when that clock passes it, as the same *Refused;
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

// A presence write carries no Nats-Msg-Id, since a key-value write takes no publication id. As
// ses_a's user in the session account (sessionAccountsConfig), Write stores record A, then B, then
// A again under one instance's key. The message each write stored, read by a stream message get at
// the revision it answered before the next write replaces it (the bucket keeps one entry for each
// key), names the key. Each write answers a revision above the one before, the key holds A after
// the third write, and no stored message carries a Nats-Msg-Id. A write that set an id of its
// record would have its third write answered as a duplicate inside the stream's duplicate window,
// at A's first revision, which stores nothing and leaves B in force; one that set any id would
// leave it on a stored message.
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
		// A revision at or below the one before stored no message of this write; the checks after
		// the writes refuse it.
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
