//go:build natslive

package markstore_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
	"github.com/sjawhar/envoy/topology"
)

const other = "legion"

func ownerRights(owner string) testnats.Grant {
	reader := stream + "." + topology.OwnerReaderName(owner)
	keys := "$KV." + native.MarksBucket + "."
	return testnats.Grant{
		Publish: testnats.GrantRules{Allow: []string{
			"$JS.API.CONSUMER.INFO." + reader, "$JS.API.CONSUMER.RESET." + reader, "$JS.API.CONSUMER.MSG.NEXT." + reader,
			keys + "mark." + owner + ".*", keys + "complete." + owner,
			"$JS.API.DIRECT.GET." + stream + "." + keys + "mark." + owner + ".*", "$JS.API.DIRECT.GET." + stream + "." + keys + "complete." + owner,
		}},
		Subscribe: testnats.GrantRules{Allow: []string{nats.InboxPrefix + ">"}},
	}
}

type ownerRig struct {
	server *testnats.Granted
	js     nats.JetStreamContext
	store  *markstore.Store
	seed   string
}

func startOwners(t *testing.T) ownerRig {
	t.Helper()
	user, err := nkeys.CreateUser()
	require.NoError(t, err)
	public, err := user.PublicKey()
	require.NoError(t, err)
	seed, err := user.Seed()
	require.NoError(t, err)
	r := ownerRig{server: testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: ownerRights(owner)}), seed: string(seed)}
	admin := testnats.Connect(t, r.server.AdminURL, nats.ReconnectBufSize(-1), nats.MaxReconnects(-1), nats.ReconnectWait(10*time.Millisecond))
	r.js, err = admin.JetStream()
	require.NoError(t, err)
	r.store = over(t, admin)
	r.make(t, "identity-a", 0)
	return r
}

func (r ownerRig) make(t *testing.T, identity string, maxBytes int64) {
	t.Helper()
	row, err := topology.SessionMarks(identity, owner, other)
	require.NoError(t, err)
	row.Stream.Replicas = 1
	if maxBytes > 0 {
		row.Stream.MaxBytes = maxBytes
	}
	if err := r.js.DeleteStream(stream); err != nil {
		require.ErrorIs(t, err, nats.ErrStreamNotFound)
	}
	_, err = r.js.AddStream(row.Stream)
	require.NoError(t, err)
	for _, reader := range row.Consumers {
		_, err = r.js.AddConsumer(stream, &reader.Config)
		require.NoError(t, err)
	}
}

func (r ownerRig) open(t *testing.T) *markstore.Owner {
	t.Helper()
	conn, err := testnats.ConnectSeed(t, r.server.URL(), r.seed, nats.ReconnectBufSize(-1), nats.MaxReconnects(-1), nats.ReconnectWait(10*time.Millisecond))
	require.NoError(t, err)
	side, err := markstore.NewOwner(conn, owner)
	require.NoError(t, err)
	return side
}

func readAll(t *testing.T, side *markstore.Owner) markstore.OwnMarks {
	t.Helper()
	own, err := side.ReadAll(testwait.Context(t))
	require.NoError(t, err)
	return own
}

func set(t *testing.T, side *markstore.Owner, session, id string) {
	t.Helper()
	_, err := side.Set(testwait.Context(t), readAll(t, side), session, standsAs(id))
	require.NoError(t, err)
}

func standingIn(t *testing.T, own markstore.OwnMarks, session string) marks.Standing {
	t.Helper()
	reading, isKnown := own.Of(session)
	require.True(t, isKnown)
	standing, _ := reading.Judge(owners)
	return standing
}

func requireComplete(t *testing.T, own markstore.OwnMarks, want bool) {
	t.Helper()
	isComplete, isKnown := own.IsComplete()
	require.True(t, isKnown)
	require.Equal(t, want, isComplete)
}

func TestAnOwnerWorksOnItsOwnKeysAlone(t *testing.T) {
	r := startOwners(t)
	ctx := testwait.Context(t)
	reading, err := r.store.Read(ctx, other, "ses_a")
	require.NoError(t, err)
	_, err = r.store.Set(ctx, reading, standsAs(second))
	require.NoError(t, err)

	side := r.open(t)
	own := readAll(t, side)
	require.Empty(t, own.Sessions(), "the mark of another owner")
	require.Equal(t, "identity-a", own.Store)
	requireComplete(t, own, false)
	_, err = side.SetComplete(ctx, own)
	require.NoError(t, err)
	_, err = side.Set(ctx, own, "ses_a", standsAs(first))
	require.NoError(t, err)
	_, err = side.Set(ctx, own, "ses_a", standsAs(second))
	require.ErrorIs(t, err, markstore.ErrChanged, "a first write over a mark that has come since")

	own = testwait.Until(t, "the owner's own writes", func() (markstore.OwnMarks, bool) {
		own, err := side.Next(time.Second)
		require.NoError(t, err)
		isComplete, _ := own.IsComplete()
		return own, isComplete && len(own.Marks) == 1
	})
	require.Equal(t, marks.Stands, standingIn(t, own, "ses_a"))
	before, _ := own.Of("ses_a")
	_, err = side.End(ctx, before, native.MarkEndResumed, time.Now())
	require.NoError(t, err)
	_, err = side.End(ctx, before, native.MarkEndResumed, time.Now())
	require.ErrorIs(t, err, markstore.ErrChanged)
	require.Equal(t, marks.Ended, standingIn(t, readAll(t, side), "ses_a"))
}

func TestAnOwnerSeesANewStoreOnItsReader(t *testing.T) {
	r := startOwners(t)
	ctx := testwait.Context(t)
	side := r.open(t)
	set(t, side, "ses_a", first)
	_, err := side.SetComplete(ctx, readAll(t, side))
	require.NoError(t, err)
	requireComplete(t, readAll(t, side), true)

	r.make(t, "identity-b", 0)
	own := readAll(t, side)
	require.Equal(t, "identity-b", own.Store)
	requireComplete(t, own, false)
	require.Equal(t, marks.Unknown, standingIn(t, own, "ses_a"))

	r.make(t, "", 0)
	own = readAll(t, side)
	_, err = side.Set(ctx, own, "ses_a", standsAs(second))
	require.ErrorIs(t, err, markstore.ErrNoStore)
	_, err = side.SetComplete(ctx, own)
	require.ErrorIs(t, err, markstore.ErrNoStore)
}

func TestAReadingThatAnotherProcessSharesHoldsWhatCameAndProvesNothingMissing(t *testing.T) {
	r := startOwners(t)
	ctx := testwait.Context(t)
	side, former := r.open(t), r.open(t)
	set(t, side, "ses_a", first)
	set(t, side, "ses_b", second)
	readAll(t, side)
	readAll(t, former)
	side.BeforeFetch(func(number int) {
		if number > 0 {
			return
		}
		took, err := former.Next(5 * time.Second)
		require.NoError(t, err)
		for _, session := range []string{"ses_new_1", "ses_new_2"} {
			_, err = former.Set(ctx, took, session, standsAs(first))
			require.NoError(t, err)
		}
	})
	own, err := side.ReadAll(ctx)
	require.NoError(t, err)
	require.True(t, own.IsShared, "two new keys do not stand for the two that the former process took")
	require.Zero(t, own.Unread)
	require.Equal(t, []string{"ses_new_1", "ses_new_2"}, own.Sessions(), "an earlier value of ses_a can be older than its key is now")
	for _, session := range []string{"ses_a", "ses_c"} {
		_, isKnown := own.Of(session)
		require.False(t, isKnown)
		_, err = side.Set(ctx, own, session, standsAs(first))
		require.ErrorIs(t, err, markstore.ErrUnread, "nobody knows whether the session has a mark")
	}
	_, err = side.SetComplete(ctx, own)
	require.ErrorIs(t, err, markstore.ErrUnread)

	side.BeforeFetch(func(int) {})
	own = readAll(t, side)
	require.Equal(t, []string{"ses_a", "ses_b", "ses_new_1", "ses_new_2"}, own.Sessions())
	require.False(t, own.IsShared)
}

// The server counts what waits in the memory of the reader's leader, and gives the number of the last
// delivery from the replicated store, which can be behind.
func TestAReadingIsWholeOnlyByWhatTheReadersLeaderCounts(t *testing.T) {
	t.Parallel()
	delivery := func(number, behind uint64) *jetstream.MsgMetadata {
		return &jetstream.MsgMetadata{Sequence: jetstream.SequencePair{Consumer: number}, NumPending: behind}
	}
	at := time.Date(2026, 12, 28, 1, 0, 0, 0, time.UTC)
	info := func(pending, stored uint64, last *time.Time) *jetstream.ConsumerInfo {
		return &jetstream.ConsumerInfo{NumPending: pending, Delivered: jetstream.SequenceInfo{Consumer: stored, Last: last}}
	}
	for name, c := range map[string]struct {
		came     []*jetstream.MsgMetadata
		info     *jetstream.ConsumerInfo
		isShared bool
	}{
		"no key": {nil, info(0, 0, nil), false},
		"each key, and the replicated store is behind":                      {[]*jetstream.MsgMetadata{delivery(1, 1), delivery(2, 0)}, info(0, 1, &at), false},
		"another process took each key, and the replicated store is behind": {nil, info(0, 0, &at), true},
		"another process took the last key":                                 {[]*jetstream.MsgMetadata{delivery(1, 1)}, info(0, 1, &at), true},
		"another process took the first key":                                {[]*jetstream.MsgMetadata{delivery(2, 0)}, info(0, 2, &at), true},
		"a key that the server cannot read":                                 {[]*jetstream.MsgMetadata{delivery(1, 1)}, info(1, 1, &at), false},
		"another process took a key before one that the server cannot read": {[]*jetstream.MsgMetadata{delivery(1, 2)}, info(1, 2, &at), true},
	} {
		require.Equal(t, c.isShared, markstore.IsShared(c.came, c.info), name)
	}
}

func TestAReadingWhoseLastValuesAnotherProcessTookIsShared(t *testing.T) {
	r := startOwners(t)
	side, former := r.open(t), r.open(t)
	set(t, side, "ses_a", first)
	_, err := side.SetComplete(testwait.Context(t), readAll(t, side))
	require.NoError(t, err)
	readAll(t, former)
	side.BeforeFetch(func(number int) {
		if number == 0 {
			_, err := former.Next(5 * time.Second)
			require.NoError(t, err)
		}
	})
	own, err := side.ReadAll(testwait.Context(t))
	require.NoError(t, err)
	require.True(t, own.IsShared, "nothing came and nothing waits, but the store is not empty")
	_, isKnown := own.Of("ses_a")
	require.False(t, isKnown)
	_, isKnown = own.IsComplete()
	require.False(t, isKnown, "a complete key that did not come does not tell of a loss")
}

func TestAnOwnerWritesACompleteKeyAgainThatItCannotDecode(t *testing.T) {
	r := startOwners(t)
	key, err := native.CompleteKey(owner)
	require.NoError(t, err)
	_, err = r.js.Publish("$KV."+native.MarksBucket+"."+key, []byte(`{"later":1}`))
	require.NoError(t, err)
	side := r.open(t)
	own := readAll(t, side)
	requireComplete(t, own, false)
	_, err = side.SetComplete(testwait.Context(t), own)
	require.NoError(t, err)
	requireComplete(t, readAll(t, side), true)
}

func TestAnOwnerWritesAMarkAgainThatItCannotDecode(t *testing.T) {
	r := startOwners(t)
	key, err := native.MarkKey(owner, "ses_a")
	require.NoError(t, err)
	_, err = r.js.Publish("$KV."+native.MarksBucket+"."+key, []byte(`{"state":"later"}`))
	require.NoError(t, err)
	side := r.open(t)

	own := readAll(t, side)
	require.Zero(t, own.Unread)
	require.Equal(t, marks.Unknown, standingIn(t, own, "ses_a"))
	_, err = side.Set(testwait.Context(t), own, "ses_a", standsAs(first))
	require.NoError(t, err)
	require.Equal(t, marks.Stands, standingIn(t, readAll(t, side), "ses_a"))
}

func TestAReadingThatAnotherProcessSetsBackIsShared(t *testing.T) {
	r := startOwners(t)
	ctx := testwait.Context(t)
	const sessions = 300
	for i := range sessions {
		_, err := r.js.Publish(fmt.Sprintf("$KV.%s.%s.%s.ses_%d", native.MarksBucket, native.MarkKindMark, owner, i), nil)
		require.NoError(t, err)
	}
	another, err := jetstream.New(testnats.Connect(t, r.server.AdminURL))
	require.NoError(t, err)
	side := r.open(t)
	side.BeforeFetch(func(number int) {
		if number == 1 {
			_, err := another.ResetConsumerToSequence(ctx, stream, topology.OwnerReaderName(owner), 1)
			require.NoError(t, err)
		}
	})
	own, err := side.ReadAll(ctx)
	require.NoError(t, err)
	require.True(t, own.IsShared)

	side.BeforeFetch(func(int) {})
	own = readAll(t, side)
	require.False(t, own.IsShared)
	require.Len(t, own.Marks, sessions)
}

func TestAReaderThatGoesOnWhileAReadingWaitsLeavesNothingUnread(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	r := startOwners(t)
	side := r.open(t)
	set(t, side, "ses_a", first)
	another, err := jetstream.New(testnats.Connect(t, r.server.AdminURL))
	require.NoError(t, err)
	reader := topology.OwnerReaderName(owner)
	side.SetStoppedWait(time.Minute)
	side.BeforeFetch(func(number int) {
		switch number {
		case 0:
			_, err := another.PauseConsumer(ctx, stream, reader, time.Now().Add(time.Hour))
			require.NoError(t, err)
		case 1:
			go func() {
				for ctx.Err() == nil {
					consumer, err := another.Consumer(ctx, stream, reader)
					if err == nil && consumer.CachedInfo().NumWaiting > 0 {
						_, _ = another.ResumeConsumer(ctx, stream, reader)
						return
					}
				}
			}()
		}
	})
	own, err := side.ReadAll(ctx)
	require.NoError(t, err)
	require.Zero(t, own.Unread)
	require.Equal(t, []string{"ses_a"}, own.Sessions())
}

func TestAKeyThatTheServerCannotReadIsUnknown(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0000 file")
	}
	r := startOwners(t)
	r.make(t, "identity-a", 100_000)
	side := r.open(t)
	set(t, side, "ses_a", first)
	_, err := side.SetComplete(testwait.Context(t), readAll(t, side))
	require.NoError(t, err)
	for range 4 {
		_, err := r.js.Publish("$KV."+native.MarksBucket+".filler", []byte(strings.Repeat("x", 10_000)))
		require.NoError(t, err)
	}
	set(t, side, "ses_b", second)
	block := filepath.Join(r.server.StoreDir(), "jetstream", "$G", "streams", stream, "msgs", "1.blk")
	r.server.Stop(t)
	require.NoError(t, os.Chmod(block, 0))
	t.Cleanup(func() { _ = os.Chmod(block, 0o640) })
	r.server.Start(t)

	side = r.open(t)
	admin := testnats.Connect(t, r.server.AdminURL, nats.ReconnectBufSize(-1))
	for _, from := range []markstore.Position{{}, {Store: "identity-a", Number: 1}} {
		news, err := over(t, admin).Since(testwait.Context(t), from)
		require.NoError(t, err)
		require.True(t, news.IsWhole)
		require.Len(t, news.Entries, 1)
		require.Equal(t, "ses_b", news.Entries[0].Session)
		require.Equal(t, []markstore.Entry{{Owner: owner, Session: "ses_a"}}, news.Unreadable)
	}

	own := readAll(t, side)
	require.Equal(t, 3, own.Unread, "the reader stops at ses_a, so what lies behind it does not come either")
	require.Empty(t, own.Sessions())
	_, isCompleteKnown := own.IsComplete()
	require.False(t, isCompleteKnown, "the store holds a complete key that did not come")
	_, isKnown := own.Of("ses_b")
	require.False(t, isKnown)
	_, err = side.Set(testwait.Context(t), own, "ses_b", standsAs(second))
	require.ErrorIs(t, err, markstore.ErrUnread)
	_, err = side.SetComplete(testwait.Context(t), own)
	require.ErrorIs(t, err, markstore.ErrUnread)

	hidden, err := side.Read(testwait.Context(t), "ses_b")
	require.NoError(t, err)
	_, err = side.End(testwait.Context(t), hidden, native.MarkEndResumed, time.Now())
	require.NoError(t, err, "a read of ses_b alone gives its mark, for an end")
	spoiled, err := side.Read(testwait.Context(t), "ses_a")
	require.NoError(t, err)
	_, err = side.End(testwait.Context(t), spoiled, native.MarkEndResumed, time.Now())
	require.ErrorIs(t, err, markstore.ErrNoMark)
}
