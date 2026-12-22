//go:build natslive

package positions_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/positions"
)

// otherContexts are the contexts of ses_a, besides those of the shared vectors, whose positions
// the tests below write as the session's user.
var otherContexts = []string{strings.Repeat("0f", 32), strings.Repeat("1e", 32), strings.Repeat("2d", 32)}

// sessionPublish is the whole publish grant of ses_a's user in the session account: ses_a's own
// presence keys, its legacy position key, and the exact native position key, n.<pkey>, of each of
// its contexts (the shared vectors' and otherContexts), and no $JS.API subject. A native position
// key names no session in a token of its own, so only the exact keys keep the grant to ses_a's.
func sessionPublish(t *testing.T) []string {
	t.Helper()
	grant := []string{
		"$KV." + native.PresenceBucket + ".ses_a.*",
		"$KV." + native.PositionsBucket + ".ses_a." + native.LegacyPositionToken,
	}
	for _, v := range positionVectors(t).Native {
		if v.SID == "ses_a" {
			grant = append(grant, "$KV."+native.PositionsBucket+"."+v.Key)
		}
	}
	for _, contextID := range otherContexts {
		subject, err := native.NativePositionKeySubject("ses_a", contextID)
		require.NoError(t, err)
		grant = append(grant, subject)
	}
	return grant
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
	errs := make(chan error, 16)
	session, err := testnats.AwaitConnectSeed(t, url, sessionSeed, natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
		select {
		case errs <- err:
		default:
		}
	}))
	require.NoError(t, err)
	t.Cleanup(session.Close)
	return &sessionAccounts{store: store, js: js, session: session, errs: errs}
}

// last is the last message under key in the positions bucket, read from its stream by the admin.
func (s *sessionAccounts) last(t *testing.T, key string) *jetstream.RawStreamMsg {
	t.Helper()
	ctx := testnats.Context(t)
	stream, err := s.js.Stream(ctx, "KV_"+native.PositionsBucket)
	require.NoError(t, err)
	message, err := stream.GetLastMsgForSubject(ctx, "$KV."+native.PositionsBucket+"."+key)
	require.NoError(t, err, "the positions bucket holds no message under %s", key)
	return message
}

// revision is the revision key holds in the positions bucket, the sequence of its last message, or
// 0 when its subject holds nothing, read from its stream by the admin.
func (s *sessionAccounts) revision(t *testing.T, key string) uint64 {
	t.Helper()
	ctx := testnats.Context(t)
	stream, err := s.js.Stream(ctx, "KV_"+native.PositionsBucket)
	require.NoError(t, err)
	message, err := stream.GetLastMsgForSubject(ctx, "$KV."+native.PositionsBucket+"."+key)
	if errors.Is(err, jetstream.ErrMsgNotFound) {
		return 0
	}
	require.NoError(t, err, "the last message under %s", key)
	return message.Sequence
}

// granted runs request, what, on a goroutine of its own with a context under testnats.Context's,
// and returns its error. A permissions violation among errs, the asynchronous errors of the
// connection request uses, fails the test at once naming it, since a refused request draws no
// answer and would otherwise end only as its context does. request runs off the test goroutine,
// so it calls no method of t.
func granted(t *testing.T, errs <-chan error, what string, request func(ctx context.Context) error) error {
	t.Helper()
	ctx, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	answered := make(chan error, 1)
	go func() { answered <- request(ctx) }()
	for {
		select {
		case err := <-answered:
			return err
		case err := <-errs:
			if errors.Is(err, natsgo.ErrPermissionViolation) {
				cancel()
				<-answered
				t.Fatalf("%s drew %v", what, err)
			}
		}
	}
}

// refusedRequest runs request on a goroutine of its own with a context under testnats.Context's,
// waits for the server's permissions violation naming what, a fragment of its text such as
// `Publish to "x"`, among errs, and returns request's error. A write confirms its publish
// (kvpublish through bus.RequestConfirmedMsgOnConn), so it answers the server's refusal itself, as
// that violation, and can return before the violation reaches errs: such an answer is kept and the
// wait goes on for the violation. A refused publish with no confirmation gets no reply, so the
// violation, not a timeout of the request's own, is the event that ends it: the context is
// cancelled once the violation is in. A request the server accepted is sent no violation and
// returns on its own, and one the server refused on another subject draws a violation naming that
// subject: each fails the test at once, naming what it returned or drew. request runs off the test
// goroutine, so it calls no method of t.
func refusedRequest(t *testing.T, errs <-chan error, what string, request func(ctx context.Context) error) error {
	t.Helper()
	ctx, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	returned := make(chan error, 1)
	go func() { returned <- request(ctx) }()
	var answer error
	answered := false
	testwait.Until(t, "the server's permissions violation naming "+what, func() (error, bool) {
		select {
		case err := <-returned:
			if !errors.Is(err, natsgo.ErrPermissionViolation) {
				t.Fatalf("the request returned %v before any permissions violation naming %s", err, what)
			}
			answer, answered = err, true
		case err := <-errs:
			violation := errors.Is(err, natsgo.ErrPermissionViolation)
			if violation && !strings.Contains(err.Error(), what) {
				t.Fatalf("the request drew %v, a permissions violation that does not name %s", err, what)
			}
			return err, violation
		default:
		}
		return nil, false
	})
	if answered {
		return answer
	}
	cancel()
	return testwait.Receive(t, "the refused request to return once its context was cancelled", returned)
}

// A native session writes its positions on its own connection, from an account with no JetStream
// that imports the positions bucket's key subjects as a service, on one server of two accounts
// (sessionAccountsConfig), whose session user may publish ses_a's exact keys alone
// (sessionPublish):
//   - UpdateLegacy and UpdateNative of each of ses_a's position vectors as that user, each at the
//     revision its key holds, store the vector's exact bytes under its key at the revision the
//     write answered, which the admin reads back and native's codec decodes to the vector's
//     record; no permissions violation comes of them (granted);
//   - the same user's UpdateLegacy of ses_b's position, and its UpdateNative of ses_b's native
//     position, n.<pkey> of ses_b's context, each at the revision ses_b's key holds, draw the
//     server's permissions violation of the key's subject, which each answers as *Refused naming
//     that violation, and ses_b's keys keep the entries the admin wrote;
//   - the same user's open of the bucket's handle, jetstream.KeyValue, which first sends
//     $JS.API.STREAM.INFO.KV_envoy_session_positions, is refused, so a write through a handle
//     could not run there;
//   - UpdateLegacy at a revision the key has moved past is the conflict, for which
//     errors.Is(err, jetstream.ErrKeyRevisionMismatch) holds, a *Refused and never an *Outage,
//     and the key keeps the write that moved it;
//   - UpdateNative at revision 0 of a key whose subject holds nothing, and then at the revision it
//     answered, stores each position under the key at the revision the write answered;
//   - UpdateNative at a revision the key has moved past is the same conflict, and the key keeps the
//     write that moved it;
//   - DeleteLegacy at the key's current revision leaves a delete marker last under the key.
func TestPositionWriteFromTheSessionAccount(t *testing.T) {
	vectors := positionVectors(t)
	s := startSessionAccounts(t)
	ctx := testnats.Context(t)
	// legacyOf is the legacy vector of session sid and the position it decodes to.
	legacyOf := func(t *testing.T, sid string) (positionVector, native.LegacyPosition) {
		t.Helper()
		for _, v := range vectors.Legacy {
			if v.SID == sid {
				position, err := native.DecodeLegacyPosition([]byte(v.Value))
				require.NoError(t, err)
				return v, position
			}
		}
		t.Fatalf("the shared vectors hold no legacy position of %s", sid)
		return positionVector{}, native.LegacyPosition{}
	}
	// nativeOf is two of ses_a's native positions of distinct values, each moved to the mailbox of
	// ses_a's context contextID, and that context's key.
	nativeOf := func(t *testing.T, contextID string) (first, second native.NativePosition, key string) {
		t.Helper()
		mailbox, err := native.SessionMailboxSubject("ses_a", contextID)
		require.NoError(t, err)
		var taken []native.NativePosition
		for _, v := range vectors.Native {
			position, err := native.DecodeNativePosition([]byte(v.Value))
			require.NoError(t, err)
			position.MailboxSubject = mailbox
			if v.SID == "ses_a" && (len(taken) == 0 || position != taken[0]) {
				taken = append(taken, position)
			}
		}
		require.GreaterOrEqual(t, len(taken), 2, "the shared vectors hold two native positions of ses_a")
		key, err = native.NativePositionKey("ses_a", contextID)
		require.NoError(t, err)
		return taken[0], taken[1], key
	}
	// stored is key's value, which must be its last message, stored at revision.
	stored := func(t *testing.T, key string, revision uint64) string {
		t.Helper()
		message := s.last(t, key)
		require.Equal(t, revision, message.Sequence, "the last message under %s", key)
		require.Empty(t, message.Header.Get("KV-Operation"), "the last message under %s is a marker", key)
		return string(message.Data)
	}
	// write is a write as the session user, which must be taken, and the revision it answered.
	write := func(t *testing.T, what string, request func(ctx context.Context) (uint64, error)) uint64 {
		t.Helper()
		var revision uint64
		err := granted(t, s.errs, what, func(ctx context.Context) error {
			var err error
			revision, err = request(ctx)
			return err
		})
		require.NoError(t, err, what)
		return revision
	}
	// encoded is position as the bucket stores it.
	encoded := func(t *testing.T, position native.NativePosition) string {
		t.Helper()
		raw, err := native.EncodeNativePosition(position)
		require.NoError(t, err)
		return string(raw)
	}
	// conflict requires err to be the conflict of a write at a revision the key moved past: a
	// *Refused for which errors.Is(err, jetstream.ErrKeyRevisionMismatch) holds, never an *Outage.
	conflict := func(t *testing.T, err error) {
		t.Helper()
		require.ErrorIs(t, err, jetstream.ErrKeyRevisionMismatch, "an update at a revision the key moved past")
		var outage *positions.Outage
		require.NotErrorAs(t, err, &outage, "the conflict is an outage")
		var refused *positions.Refused
		require.ErrorAs(t, err, &refused)
	}

	t.Run("the session's writes store each vector's value under its key", func(t *testing.T) {
		v, position := legacyOf(t, "ses_a")
		held := s.revision(t, v.Key)
		revision := write(t, "the session's write of "+v.Key, func(ctx context.Context) (uint64, error) {
			return positions.UpdateLegacy(ctx, s.session, "ses_a", position, held)
		})
		value := stored(t, v.Key, revision)
		require.Equal(t, v.Value, value)
		read, err := native.DecodeLegacyPosition([]byte(value))
		require.NoError(t, err)
		require.Equal(t, v.record(t), legacyRecordOf(read))

		written := 0
		for _, v := range vectors.Native {
			if v.SID != "ses_a" {
				continue
			}
			t.Run(v.Name, func(t *testing.T) {
				position, err := native.DecodeNativePosition([]byte(v.Value))
				require.NoError(t, err)
				held := s.revision(t, v.Key)
				revision := write(t, "the session's write of "+v.Key, func(ctx context.Context) (uint64, error) {
					return positions.UpdateNative(ctx, s.session, position, held)
				})
				value := stored(t, v.Key, revision)
				require.Equal(t, v.Value, value)
				read, err := native.DecodeNativePosition([]byte(value))
				require.NoError(t, err)
				require.Equal(t, v.record(t), nativeRecordOf(read))
			})
			written++
		}
		require.NotZero(t, written, "the shared vectors hold a native position of ses_a")
	})

	t.Run("the session's write to another session's key is refused", func(t *testing.T) {
		v, position := legacyOf(t, "ses_b")
		held, err := positions.UpdateLegacy(ctx, s.store, "ses_b", position, s.revision(t, v.Key))
		require.NoError(t, err, "the admin's write of ses_b's legacy position")
		err = refusedRequest(t, s.errs, `Publish to "$KV.`+native.PositionsBucket+"."+v.Key+`"`, func(ctx context.Context) error {
			_, err := positions.UpdateLegacy(ctx, s.session, "ses_b", position, held)
			return err
		})
		var refused *positions.Refused
		require.ErrorAs(t, err, &refused)
		require.ErrorIs(t, err, natsgo.ErrPermissionViolation, "the refusal is the server's permissions violation")
		require.Equal(t, v.Value, stored(t, v.Key, held), "the refused write changed ses_b's key")

		// ses_b's native position key, n.<pkey> of ses_b and its context, which no token of the
		// subject ties to ses_b, is outside ses_a's exact keys.
		var other *positionVector
		for i := range vectors.Native {
			if vectors.Native[i].SID == "ses_b" {
				other = &vectors.Native[i]
				break
			}
		}
		require.NotNil(t, other, "the shared vectors hold a native position of ses_b")
		otherPosition, err := native.DecodeNativePosition([]byte(other.Value))
		require.NoError(t, err)
		otherHeld, err := positions.UpdateNative(ctx, s.store, otherPosition, s.revision(t, other.Key))
		require.NoError(t, err, "the admin's write of ses_b's native position")
		err = refusedRequest(t, s.errs, `Publish to "$KV.`+native.PositionsBucket+"."+other.Key+`"`, func(ctx context.Context) error {
			_, err := positions.UpdateNative(ctx, s.session, otherPosition, otherHeld)
			return err
		})
		require.ErrorAs(t, err, &refused)
		require.ErrorIs(t, err, natsgo.ErrPermissionViolation, "the refusal is the server's permissions violation")
		require.Equal(t, other.Value, stored(t, other.Key, otherHeld), "the refused write changed ses_b's native key")
	})

	t.Run("a bucket handle cannot open in the session account", func(t *testing.T) {
		js, err := jetstream.New(s.session, testnats.RequestTimeout(t))
		require.NoError(t, err)
		err = refusedRequest(t, s.errs, `Publish to "$JS.API.STREAM.INFO.KV_`+native.PositionsBucket+`"`, func(ctx context.Context) error {
			_, err := js.KeyValue(ctx, native.PositionsBucket)
			return err
		})
		require.Error(t, err)
	})

	t.Run("an update at a stale revision is a conflict, not an outage", func(t *testing.T) {
		v, first := legacyOf(t, "ses_a")
		_, second := legacyOf(t, "ses_b")
		held := s.revision(t, v.Key)
		written := write(t, "the session's write of "+v.Key, func(ctx context.Context) (uint64, error) {
			return positions.UpdateLegacy(ctx, s.session, "ses_a", first, held)
		})
		moved := write(t, "the session's update of "+v.Key, func(ctx context.Context) (uint64, error) {
			return positions.UpdateLegacy(ctx, s.session, "ses_a", second, written)
		})
		movedValue := stored(t, v.Key, moved)

		err := granted(t, s.errs, "the session's update of "+v.Key+" at a stale revision", func(ctx context.Context) error {
			_, err := positions.UpdateLegacy(ctx, s.session, "ses_a", first, written)
			return err
		})
		conflict(t, err)
		require.Equal(t, movedValue, stored(t, v.Key, moved), "the conflicting update changed the key")
	})

	t.Run("a native write at revision 0 and then at the revision it answered", func(t *testing.T) {
		first, second, key := nativeOf(t, strings.Repeat("0f", 32))
		require.Zero(t, s.revision(t, key), "the key's subject holds nothing before the first write")
		created := write(t, "the session's first write of "+key, func(ctx context.Context) (uint64, error) {
			return positions.UpdateNative(ctx, s.session, first, 0)
		})
		require.Equal(t, encoded(t, first), stored(t, key, created))
		moved := write(t, "the session's update of "+key, func(ctx context.Context) (uint64, error) {
			return positions.UpdateNative(ctx, s.session, second, created)
		})
		require.Equal(t, encoded(t, second), stored(t, key, moved))
	})

	t.Run("a native update at a stale revision is a conflict, not an outage", func(t *testing.T) {
		first, second, key := nativeOf(t, strings.Repeat("1e", 32))
		require.Zero(t, s.revision(t, key), "the key's subject holds nothing before the first write")
		written := write(t, "the session's write of "+key, func(ctx context.Context) (uint64, error) {
			return positions.UpdateNative(ctx, s.session, first, 0)
		})
		moved := write(t, "the session's update of "+key, func(ctx context.Context) (uint64, error) {
			return positions.UpdateNative(ctx, s.session, second, written)
		})

		err := granted(t, s.errs, "the session's update of "+key+" at a stale revision", func(ctx context.Context) error {
			_, err := positions.UpdateNative(ctx, s.session, first, written)
			return err
		})
		conflict(t, err)
		require.Equal(t, encoded(t, second), stored(t, key, moved), "the conflicting update changed the key")
	})

	t.Run("a delete at the current revision deletes", func(t *testing.T) {
		v, _ := legacyOf(t, "ses_a")
		current := s.last(t, v.Key).Sequence
		err := granted(t, s.errs, "the session's delete of "+v.Key, func(ctx context.Context) error {
			return positions.DeleteLegacy(ctx, s.session, "ses_a", current)
		})
		require.NoError(t, err)
		require.Equal(t, "DEL", s.last(t, v.Key).Header.Get("KV-Operation"), "the delete left the key's value last")
	})
}

// A position write carries no Nats-Msg-Id, since a key-value write takes no publication id. On the
// server of sessionAccountsConfig, UpdateNative as ses_a's user in the session account, and
// UpdateLegacy as the admin, the legacy path's writer, each store position A, then B, then A again
// under one key, each at the revision the write before answered. The message each write stored,
// read by a stream message get at the revision it answered before the next write replaces it (the
// bucket keeps one entry for each key), names the key. Each write answers a revision above the one
// before, the key holds A after the third write, and no stored message carries a Nats-Msg-Id. A
// write that set an id of its record would have its third write answered as a duplicate inside the
// stream's duplicate window, at A's first revision, which stores nothing and leaves B in force; one
// that set any id would leave it on a stored message.
func TestPositionWriteCarriesNoPublicationID(t *testing.T) {
	vectors := positionVectors(t)
	s := startSessionAccounts(t)
	ctx := testnats.Context(t)
	stream, err := s.js.Stream(ctx, "KV_"+native.PositionsBucket)
	require.NoError(t, err)
	// writes are the revisions the writes under one key answered and the Nats-Msg-Id values of the
	// messages they stored.
	type writes struct {
		revisions []uint64
		carried   []string
	}
	// stored adds a write that answered revision under key. A revision at or below the one before
	// stored no message of this write, and holdsA refuses it.
	stored := func(t *testing.T, w *writes, key string, revision uint64) {
		t.Helper()
		if len(w.revisions) == 0 || revision > w.revisions[len(w.revisions)-1] {
			message, err := stream.GetMsg(ctx, revision)
			require.NoError(t, err, "the message at revision %d", revision)
			require.Equal(t, "$KV."+native.PositionsBucket+"."+key, message.Subject)
			w.carried = append(w.carried, message.Header.Values(natsgo.MsgIdHdr)...)
		}
		w.revisions = append(w.revisions, revision)
	}
	// holdsA requires each of the three writes to answer a revision above the one before, key to
	// hold a at the third write's, and no write to carry a publication id.
	holdsA := func(t *testing.T, w *writes, key, a string) {
		t.Helper()
		require.Len(t, w.revisions, 3)
		for i := 1; i < len(w.revisions); i++ {
			require.Greater(t, w.revisions[i], w.revisions[i-1], "write %d's revision", i+1)
		}
		last := s.last(t, key)
		require.Equal(t, w.revisions[2], last.Sequence, "the key's last message")
		require.Equal(t, a, string(last.Data), "the key holds A after A, B and A")
		require.Empty(t, w.carried, "the writes carry a publication id")
	}

	t.Run("a native position written by the session", func(t *testing.T) {
		mailbox, err := native.SessionMailboxSubject("ses_a", otherContexts[2])
		require.NoError(t, err)
		var records []native.NativePosition
		for _, v := range vectors.Native {
			if v.SID != "ses_a" {
				continue
			}
			position, err := native.DecodeNativePosition([]byte(v.Value))
			require.NoError(t, err)
			position.MailboxSubject = mailbox
			if len(records) == 0 || position != records[0] {
				records = append(records, position)
			}
		}
		require.GreaterOrEqual(t, len(records), 2, "the shared vectors hold two native positions of ses_a")
		a, b := records[0], records[1]
		key, err := a.Key()
		require.NoError(t, err)
		var w writes
		var held uint64
		for _, position := range []native.NativePosition{a, b, a} {
			var revision uint64
			err := granted(t, s.errs, "the session's write of "+key, func(ctx context.Context) error {
				var err error
				revision, err = positions.UpdateNative(ctx, s.session, position, held)
				return err
			})
			require.NoError(t, err)
			stored(t, &w, key, revision)
			held = revision
		}
		encoded, err := native.EncodeNativePosition(a)
		require.NoError(t, err)
		holdsA(t, &w, key, string(encoded))
	})

	t.Run("a legacy position written by the legacy path's writer", func(t *testing.T) {
		require.GreaterOrEqual(t, len(vectors.Legacy), 2, "the shared vectors hold two legacy positions")
		a, err := native.DecodeLegacyPosition([]byte(vectors.Legacy[0].Value))
		require.NoError(t, err)
		b, err := native.DecodeLegacyPosition([]byte(vectors.Legacy[1].Value))
		require.NoError(t, err)
		require.NotEqual(t, a, b)
		const sid = "ses_kv"
		key, err := native.LegacyPositionKey(sid)
		require.NoError(t, err)
		var w writes
		var held uint64
		for _, position := range []native.LegacyPosition{a, b, a} {
			revision, err := positions.UpdateLegacy(ctx, s.store, sid, position, held)
			require.NoError(t, err)
			stored(t, &w, key, revision)
			held = revision
		}
		encoded, err := native.EncodeLegacyPosition(a)
		require.NoError(t, err)
		holdsA(t, &w, key, string(encoded))
	})
}
