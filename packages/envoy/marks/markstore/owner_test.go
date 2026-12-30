//go:build natslive

package markstore_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
	"github.com/sjawhar/envoy/topology"
)

const (
	other             = "legion"
	roleAnswersBucket = "envoy_role_succession"
)

func ownerRights() testnats.Grant {
	allow := []string{
		"$KV." + native.MarksBucket + ".mark." + owner + ".*", "$KV." + native.MarksBucket + ".complete." + owner,
		"$JS.API.CONSUMER.RESET.KV_" + native.MarksBucket + "." + topology.OwnerReaderName(owner),
	}
	for bucket, keys := range map[string][]string{
		native.MarksBucket:  {"mark." + owner + ".*", "complete." + owner},
		native.FanoutBucket: {"mail." + owner + ".*"},
		roleAnswersBucket:   {"roles." + owner + ".*"},
	} {
		reader := "KV_" + bucket + "." + topology.OwnerReaderName(owner)
		allow = append(allow, "$JS.API.CONSUMER.INFO."+reader, "$JS.API.CONSUMER.MSG.NEXT."+reader)
		for _, key := range keys {
			allow = append(allow, "$JS.API.DIRECT.GET.KV_"+bucket+".$KV."+bucket+"."+key)
		}
	}
	return testnats.Grant{Publish: testnats.GrantRules{Allow: allow}, Subscribe: testnats.GrantRules{Allow: []string{nats.InboxPrefix + ">"}}}
}

type ownerRig struct {
	server *testnats.Granted
	js     nats.JetStreamContext
	store  *markstore.Store
	seed   string
}

func startOwners(t *testing.T, maxBytes int64) ownerRig {
	t.Helper()
	user, err := nkeys.CreateUser()
	require.NoError(t, err)
	public, err := user.PublicKey()
	require.NoError(t, err)
	seed, err := user.Seed()
	require.NoError(t, err)
	r := ownerRig{server: testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: ownerRights()}), seed: string(seed)}
	admin := testnats.Connect(t, r.server.AdminURL, nats.ReconnectBufSize(-1), nats.MaxReconnects(-1), nats.ReconnectWait(10*time.Millisecond))
	r.js, err = admin.JetStream()
	require.NoError(t, err)
	r.store = over(t, admin)
	makeStores(t, r.js, "identity-a", 1, maxBytes)
	return r
}

func makeStores(t *testing.T, js nats.JetStreamContext, identity string, replicas int, maxBytes int64) {
	t.Helper()
	row, err := topology.SessionMarks("any", 1)
	require.NoError(t, err)
	readers, err := topology.OwnerReaders(identity, owner)
	require.NoError(t, err)
	for _, reader := range readers {
		settings := *row.Stream
		if reader.Stream != stream {
			settings = nats.StreamConfig{
				Subjects: []string{"$KV." + strings.TrimPrefix(reader.Stream, "KV_") + ".>"}, MaxMsgsPerSubject: 1, AllowDirect: true,
			}
		} else if maxBytes > 0 {
			settings.MaxBytes = maxBytes
		}
		settings.Name, settings.Replicas = reader.Stream, replicas
		if err := js.DeleteStream(reader.Stream); err != nil {
			require.ErrorIs(t, err, nats.ErrStreamNotFound)
		}
		_, err := js.AddStream(&settings)
		require.NoError(t, err)
		_, err = js.AddConsumer(reader.Stream, &reader.Consumer.Config)
		require.NoError(t, err)
	}
}

func (r ownerRig) open(t *testing.T) *markstore.Owner {
	t.Helper()
	return sideOver(t, r.server.URL(), r.seed)
}

func sideOver(t *testing.T, url, seed string) *markstore.Owner {
	t.Helper()
	return sideOf(t, func(context.Context) (*nats.Conn, error) {
		return testnats.ConnectSeed(t, url, seed, nats.ReconnectBufSize(-1))
	})
}

func sideOf(t *testing.T, connect markstore.Connect) *markstore.Owner {
	t.Helper()
	side, err := markstore.NewOwner(connect, owner)
	require.NoError(t, err)
	t.Cleanup(side.Close)
	return side
}

func look(t *testing.T, side *markstore.Owner, kind, session string) markstore.Look {
	t.Helper()
	found, err := side.Look(testwait.Context(t), kind, session)
	require.NoError(t, err)
	return found
}

func set(t *testing.T, side *markstore.Owner, session, id string) uint64 {
	t.Helper()
	revision, err := side.Set(testwait.Context(t), "identity-a", look(t, side, native.MarkKindMark, session), standsAs(id))
	require.NoError(t, err)
	return revision
}

func idIn(t *testing.T, found markstore.Look) string {
	t.Helper()
	mark, err := native.DecodeMark(found.Data)
	require.NoError(t, err)
	return mark.ID
}

func changes(t *testing.T, side *markstore.Owner, kind string, want int) map[string]markstore.Look {
	t.Helper()
	came := map[string]markstore.Look{}
	testwait.Until(t, fmt.Sprintf("%d %s keys from the reader", want, kind), func() (int, bool) {
		brought, err := side.Changes(testwait.Context(t), kind, 200*time.Millisecond)
		require.NoError(t, err)
		for _, found := range brought.Looks {
			came[found.Key.Kind+"."+found.Key.Session] = found
		}
		return len(came), len(came) >= want
	})
	require.Len(t, came, want)
	return came
}

func TestAnOwnerWorksOnItsOwnKeysAlone(t *testing.T) {
	t.Parallel()
	r := startOwners(t, 0)
	ctx := testwait.Context(t)
	reading, err := r.store.Read(ctx, other, "ses_a")
	require.NoError(t, err)
	_, err = r.store.Set(ctx, reading, standsAs(second))
	require.NoError(t, err)

	side := r.open(t)
	store, err := side.Store(ctx)
	require.NoError(t, err)
	require.Equal(t, "identity-a", store)

	complete := look(t, side, native.MarkKindComplete, "")
	require.Equal(t, marks.Found{}, complete.Found)
	_, err = side.SetComplete(ctx, "", complete)
	require.ErrorIs(t, err, markstore.ErrNoStore)
	_, err = side.SetComplete(ctx, store, complete)
	require.NoError(t, err)
	require.True(t, marks.IsCompleteIn(store, look(t, side, native.MarkKindComplete, "").Data))

	empty := look(t, side, native.MarkKindMark, "ses_a")
	require.Equal(t, marks.Found{}, empty.Found, "the mark of another owner")
	_, err = side.Set(ctx, "", empty, standsAs(first))
	require.ErrorIs(t, err, markstore.ErrNoStore)
	_, err = side.Set(ctx, store, look(t, side, native.MarkKindMail, "ses_a"), standsAs(first))
	require.ErrorContains(t, err, "the look was at the mail key")
	revision, err := side.Set(ctx, store, empty, standsAs(first))
	require.NoError(t, err)
	_, err = side.Set(ctx, store, empty, standsAs(second))
	require.ErrorIs(t, err, markstore.ErrChanged, "a write on a look from before the mark")

	came := changes(t, side, native.MarkKindMark, 2)
	stands := look(t, side, native.MarkKindMark, "ses_a")
	require.Equal(t, revision, stands.Revision)
	require.Equal(t, stands, came["mark.ses_a"], "the reader brings what a look finds")

	for bucket, kind := range map[string]string{native.FanoutBucket: native.MarkKindMail, roleAnswersBucket: native.MarkKindRoles} {
		for _, name := range []string{owner, other} {
			_, err := r.js.Publish("$KV."+bucket+"."+kind+"."+name+".ses_a", []byte(name))
			require.NoError(t, err)
		}
		brought := changes(t, side, kind, 1)[kind+".ses_a"]
		require.Equal(t, owner, string(brought.Data))
		require.Equal(t, brought, look(t, side, kind, "ses_a"))
	}

	_, err = side.Set(ctx, "", stands, standsAs(second))
	require.ErrorIs(t, err, markstore.ErrNoStore)
	_, err = side.Set(ctx, "", stands, endsAs(first))
	require.NoError(t, err, "an end needs no name of the store")
	_, err = side.Set(ctx, "", stands, endsAs(first))
	require.ErrorIs(t, err, markstore.ErrChanged)
	require.Equal(t, first, idIn(t, look(t, side, native.MarkKindMark, "ses_a")))
}

func TestAnOwnerSeesANewStoreOnItsReader(t *testing.T) {
	t.Parallel()
	r := startOwners(t, 0)
	ctx := testwait.Context(t)
	side := r.open(t)
	set(t, side, "ses_a", first)
	makeStores(t, r.js, "identity-b", 1, 0)
	store, err := side.Store(ctx)
	require.NoError(t, err)
	require.Equal(t, "identity-b", store)

	makeStores(t, r.js, "", 1, 0)
	_, err = side.Store(ctx)
	require.ErrorIs(t, err, markstore.ErrNoStore, "a reader that carries no identity")
	require.NoError(t, r.js.DeleteConsumer(stream, topology.OwnerReaderName(owner)))
	_, err = side.Store(ctx)
	require.ErrorIs(t, err, markstore.ErrNoStore, "no reader")
}

func TestAConnectionThatCouldComeBackIsRefused(t *testing.T) {
	t.Parallel()
	r := startOwners(t, 0)
	once := nats.ReconnectBufSize(-1)
	for name, options := range map[string][]nats.Option{
		"it keeps what it sends for later": nil,
		"it reconnects":                    {once, func(o *nats.Options) error { o.AllowReconnect = true; return nil }},
	} {
		t.Run(name, func(t *testing.T) {
			var opened *nats.Conn
			side := sideOf(t, func(context.Context) (*nats.Conn, error) {
				opened = testnats.Connect(t, r.server.AdminURL, options...)
				return opened, nil
			})
			_, err := side.Look(testwait.Context(t), native.MarkKindMark, "ses_a")
			var refused *markstore.Refused
			require.ErrorAs(t, err, &refused)
			require.ErrorContains(t, err, "nats.NoReconnect")
			require.True(t, opened.IsClosed())
		})
	}
	_, err := markstore.New(testnats.Connect(t, r.server.AdminURL), "late", nil)
	require.ErrorContains(t, err, "nats.ReconnectBufSize(-1)")
}

func TestAWriteGoesOnlyOverTheConnectionOfItsLook(t *testing.T) {
	t.Parallel()
	for name, loses := range map[string]func(*testing.T, *nats.Conn){
		"the connection is closed": func(_ *testing.T, conn *nats.Conn) { conn.Close() },
		"a keeper of credentials brings it back": func(t *testing.T, conn *nats.Conn) {
			require.NoError(t, conn.ForceReconnect())
			testwait.Eventually(t, "it is back", func() bool { return conn.Stats().Reconnects == 1 && conn.IsConnected() })
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := startOwners(t, 0)
			var opened []*nats.Conn
			side := sideOf(t, func(context.Context) (*nats.Conn, error) {
				conn, err := testnats.ConnectSeed(t, r.server.URL(), r.seed, nats.ReconnectBufSize(-1))
				opened = append(opened, conn)
				return conn, err
			})
			before := map[string]markstore.Look{
				"mark":     look(t, side, native.MarkKindMark, "ses_a"),
				"end":      look(t, side, native.MarkKindMark, "ses_b"),
				"complete": look(t, side, native.MarkKindComplete, ""),
			}
			require.Len(t, opened, 1)
			loses(t, opened[0])
			writes := map[string]func(markstore.Look) (uint64, error){
				"mark": func(at markstore.Look) (uint64, error) {
					return side.Set(testwait.Context(t), "identity-a", at, standsAs(first))
				},
				"end": func(at markstore.Look) (uint64, error) {
					mark := standsAs(second)
					mark.State, mark.Reason = native.MarkStateEnded, native.MarkEndResumed
					return side.Set(testwait.Context(t), "identity-a", at, mark)
				},
				"complete": func(at markstore.Look) (uint64, error) {
					return side.SetComplete(testwait.Context(t), "identity-a", at)
				},
			}
			for _, isReplaced := range []bool{false, true} {
				if isReplaced {
					look(t, side, native.MarkKindMark, "ses_a")
					require.Len(t, opened, 2)
					require.True(t, opened[0].IsClosed())
				}
				for what, write := range writes {
					_, err := write(before[what])
					var outage *markstore.Outage
					require.ErrorAs(t, err, &outage, what)
				}
			}
			for what, at := range before {
				now := look(t, side, at.Key.Kind, at.Key.Session)
				require.Equal(t, marks.Found{}, now.Found, what)
				_, err := writes[what](now)
				require.NoError(t, err, what)
			}
			require.Len(t, opened, 2)
		})
	}
}

func TestAnOldWriteOverALivingConnectionLandsOnceTheEndIsGone(t *testing.T) {
	t.Parallel()
	r := startOwners(t, 0)
	side, other := r.open(t), r.open(t)
	other.SetEndTTL(time.Second)
	before := look(t, side, native.MarkKindMark, "ses_a")
	end := standsAs(first)
	end.State, end.Reason = native.MarkStateEnded, native.MarkEndResumed
	_, err := other.Set(testwait.Context(t), "identity-a", look(t, other, native.MarkKindMark, "ses_a"), end)
	require.NoError(t, err)
	_, err = side.Set(testwait.Context(t), "identity-a", before, standsAs(first))
	require.ErrorIs(t, err, markstore.ErrChanged, "the end refuses it")
	testwait.Eventually(t, "the end is gone by its age", func() bool { return look(t, other, native.MarkKindMark, "ses_a").Data == nil })
	_, err = side.Set(testwait.Context(t), "identity-a", before, standsAs(first))
	require.NoError(t, err, "so the server has to close each connection long before an end goes by its age")
}

func TestALookThatNobodyAnswersIsAnOutage(t *testing.T) {
	t.Parallel()
	r := startOwners(t, 0)
	set(t, r.open(t), "ses_a", first)
	soon := func() context.Context {
		ctx, cancel := context.WithTimeout(testwait.Context(t), 300*time.Millisecond)
		t.Cleanup(cancel)
		return ctx
	}
	silent := func(subject string) *markstore.Owner {
		relay := testnats.StartUnansweredRelayOn(t, r.server.AdminURL, subject)
		relay.Arm(1000)
		return sideOf(t, func(context.Context) (*nats.Conn, error) {
			return testnats.Connect(t, relay.URL(), nats.ReconnectBufSize(-1)), nil
		})
	}
	var outage *markstore.Outage
	key, err := native.MarkKey(owner, "ses_a")
	require.NoError(t, err)
	_, err = silent("$JS.API.DIRECT.GET."+stream+".$KV."+native.MarksBucket+"."+key).Look(soon(), native.MarkKindMark, "ses_a")
	require.ErrorAs(t, err, &outage)

	brought, err := silent("$JS.API.CONSUMER.MSG.NEXT."+stream+"."+topology.OwnerReaderName(owner)).Changes(testwait.Context(t), native.MarkKindMark, 300*time.Millisecond)
	require.Equal(t, markstore.Brought{}, brought)
	var behind *markstore.Behind
	require.ErrorAs(t, err, &behind)
	require.WithinDuration(t, time.Now(), behind.Created, time.Minute)
	require.Equal(t, markstore.Behind{Owner: owner, Stream: stream, Reader: topology.OwnerReaderName(owner), Store: "identity-a", Pending: 1, Created: behind.Created}, *behind)

	side := r.open(t)
	require.NoError(t, r.js.DeleteStream(stream))
	_, err = side.Look(testwait.Context(t), native.MarkKindMark, "ses_a")
	require.ErrorAs(t, err, &outage, "no store")
}

func TestOnlyTheOwnersOwnEndGoesByAge(t *testing.T) {
	t.Parallel()
	r := startOwners(t, 0)
	ctx := testwait.Context(t)
	side := r.open(t)
	side.SetEndTTL(time.Second)
	outside := over(t, testnats.Connect(t, r.server.AdminURL, nats.ReconnectBufSize(-1)))
	reasons := []string{native.MarkEndOperator, native.MarkEndSession, native.MarkEndMoved}
	for _, session := range reasons {
		set(t, side, "ses_"+session, first)
		reading, err := outside.Read(ctx, owner, "ses_"+session)
		require.NoError(t, err)
		_, err = outside.End(ctx, reading, session, time.Now())
		require.NoError(t, err)
	}
	time.Sleep(3 * time.Second)
	for _, session := range reasons {
		at := look(t, side, native.MarkKindMark, "ses_"+session)
		end, err := native.DecodeMark(at.Data)
		require.NoError(t, err, "it stays however long its owner is away")
		require.Equal(t, session, end.Reason)
		_, err = side.Set(ctx, "identity-a", at, end)
		require.NoError(t, err)
		testwait.Eventually(t, "the same end by its owner has gone", func() bool { return look(t, side, native.MarkKindMark, "ses_"+session).Data == nil })
	}
}

func TestAnOperatorsEndOfAMarkThatNobodyCanDecodeNamesNone(t *testing.T) {
	t.Parallel()
	r := startOwners(t, 0)
	ctx := testwait.Context(t)
	side := r.open(t)
	outside := over(t, testnats.Connect(t, r.server.AdminURL, nats.ReconnectBufSize(-1)))
	key, err := native.MarkKey(owner, "ses_a")
	require.NoError(t, err)
	_, err = r.js.Publish("$KV."+native.MarksBucket+"."+key, []byte(`{"state":"later"}`))
	require.NoError(t, err)
	reading, err := outside.Read(ctx, owner, "ses_a")
	require.NoError(t, err)
	_, err = outside.End(ctx, reading, native.MarkEndOperator, time.Now())
	require.NoError(t, err)
	require.Equal(t, native.UndecodableMarkID, idIn(t, look(t, side, native.MarkKindMark, "ses_a")))
}

func TestAWaitThatBringsNothingTellsOfWhatCameMeanwhile(t *testing.T) {
	t.Parallel()
	r := startOwners(t, 0)
	relay := testnats.StartUnansweredRelayOn(t, r.server.AdminURL, "$JS.API.CONSUMER.MSG.NEXT."+stream+"."+topology.OwnerReaderName(owner))
	side := sideOf(t, func(context.Context) (*nats.Conn, error) {
		return testnats.Connect(t, relay.URL(), nats.ReconnectBufSize(-1)), nil
	})
	require.Empty(t, changes(t, r.open(t), native.MarkKindMark, 0))
	relay.Arm(1000)
	var writing sync.WaitGroup
	writing.Go(func() {
		time.Sleep(300 * time.Millisecond)
		set(t, r.open(t), "ses_a", first)
	})
	_, err := side.Changes(testwait.Context(t), native.MarkKindMark, time.Second)
	writing.Wait()
	var behind *markstore.Behind
	require.ErrorAs(t, err, &behind, "nothing was pending when the wait began")
}

func TestAReaderThatTheOwnerMayNotAskIsRefused(t *testing.T) {
	t.Parallel()
	r := startOwners(t, 0)
	seed, public := testnats.User(t)
	user := testnats.GrantedUser{Public: public, Grant: ownerRights()}
	user.Grant.Publish.Allow = slices.DeleteFunc(user.Grant.Publish.Allow, func(subject string) bool {
		return strings.HasPrefix(subject, "$JS.API.CONSUMER.MSG.NEXT.") && !strings.Contains(subject, roleAnswersBucket)
	})
	r.server.Regrant(t, user)
	side := sideOver(t, r.server.URL(), seed)
	set(t, side, "ses_a", first)

	for kind, bucket := range map[string]string{native.MarkKindMark: native.MarksBucket, native.MarkKindMail: native.FanoutBucket} {
		for range 2 {
			refused := testwait.Until(t, "the refusal arrives while Changes waits", func() (refused *markstore.Refused, isRefused bool) {
				brought, err := side.Changes(testwait.Context(t), kind, 300*time.Millisecond)
				require.Empty(t, brought.Looks)
				return refused, errors.As(err, &refused)
			})
			require.ErrorContains(t, refused, "$JS.API.CONSUMER.MSG.NEXT.KV_"+bucket+"."+topology.OwnerReaderName(owner))
		}
	}
	_, err := side.Changes(testwait.Context(t), native.MarkKindRoles, 300*time.Millisecond)
	require.NoError(t, err, "a violation from before, of another reader")
}

func TestAnOwnersProcessesOnThreeServers(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	js, err := testnats.Connect(t, cluster.URL()).JetStream()
	require.NoError(t, err)
	makeStores(t, js, "identity-a", 3, 0)
	sides := make([]*markstore.Owner, 3)
	for i, url := range cluster.URLs() {
		sides[i] = sideOf(t, func(context.Context) (*nats.Conn, error) {
			return testnats.Connect(t, url, nats.ReconnectBufSize(-1)), nil
		})
	}

	t.Run("each pass of a lone process brings every key", func(t *testing.T) {
		const sessions = 300
		for i := range sessions {
			set(t, sides[0], fmt.Sprintf("ses_%d", i), first)
		}
		for _, side := range sides {
			require.NoError(t, side.Restart(testwait.Context(t)))
			changes(t, side, native.MarkKindMark, sessions)
		}
	})

	t.Run("a process that shares the reader misses keys there and finds each by a look", func(t *testing.T) {
		require.NoError(t, sides[0].Restart(testwait.Context(t)))
		took, err := sides[1].Changes(testwait.Context(t), native.MarkKindMark, 5*time.Second)
		require.NoError(t, err)
		require.NotEmpty(t, took.Looks)
		require.False(t, took.IsThrough, "values are left")
		for isThrough := false; !isThrough; {
			rest, err := sides[0].Changes(testwait.Context(t), native.MarkKindMark, 5*time.Second)
			require.NoError(t, err)
			require.NotEmpty(t, rest.Looks, "the wait that brings the last value says so")
			for _, found := range rest.Looks {
				require.NotEqual(t, took.Looks[0].Key, found.Key)
			}
			isThrough = rest.IsThrough
		}
		none, err := sides[0].Changes(testwait.Context(t), native.MarkKindMark, 300*time.Millisecond)
		require.NoError(t, err)
		require.Equal(t, markstore.Brought{IsThrough: true}, none)
		require.Equal(t, took.Looks[0].Found, look(t, sides[0], native.MarkKindMark, took.Looks[0].Key.Session).Found)
	})

	t.Run("a look from before a newer mark cannot end it, also over another server", func(t *testing.T) {
		ctx := testwait.Context(t)
		leader := cluster.Member(streamLeader(t, js))
		writer, follower := sides[leader], sides[(leader+1)%3]
		revision := set(t, writer, "ses_behind", first)
		shows := func(side *markstore.Owner) markstore.Look {
			return testwait.Until(t, "the first write", func() (markstore.Look, bool) {
				found := look(t, side, native.MarkKindMark, "ses_behind")
				return found, found.Revision == revision
			})
		}
		older := shows(follower)
		_, err := writer.Set(ctx, "identity-a", shows(writer), standsAs(second))
		require.NoError(t, err)
		require.Equal(t, marks.ActEnd, marks.Agent{MarkID: first}.JudgeMark("identity-a", older.Found, nil))
		_, err = follower.Set(ctx, "", older, endsAs(first))
		require.ErrorIs(t, err, markstore.ErrChanged)
		reading, err := over(t, testnats.Connect(t, cluster.URL(), nats.ReconnectBufSize(-1))).Read(ctx, owner, "ses_behind")
		require.NoError(t, err)
		standing, mark := reading.Judge(nil)
		require.Equal(t, marks.Stands, standing)
		require.Equal(t, second, mark.ID)
	})

	t.Run("a deleted key is empty, and its next mark is written on the number of the delete", func(t *testing.T) {
		revision := set(t, sides[0], "ses_deleted", first)
		key, err := native.MarkKey(owner, "ses_deleted")
		require.NoError(t, err)
		msg := nats.NewMsg("$KV." + native.MarksBucket + "." + key)
		msg.Header.Set("KV-Operation", "DEL")
		ack, err := js.PublishMsg(msg)
		require.NoError(t, err)
		require.Greater(t, ack.Sequence, revision)
		found := testwait.Until(t, "the delete on this server", func() (markstore.Look, bool) {
			found := look(t, sides[0], native.MarkKindMark, "ses_deleted")
			return found, found.Revision == ack.Sequence
		})
		require.Nil(t, found.Data)
		brought := testwait.Until(t, "the delete from the reader", func() (markstore.Look, bool) {
			came, err := sides[0].Changes(testwait.Context(t), native.MarkKindMark, time.Second)
			require.NoError(t, err)
			for _, one := range came.Looks {
				if one.Key.Session == "ses_deleted" && one.Revision == ack.Sequence {
					return one, true
				}
			}
			return markstore.Look{}, false
		})
		require.Equal(t, found, brought)
		_, err = sides[0].Set(testwait.Context(t), "identity-a", found, standsAs(second))
		require.NoError(t, err)
	})
}

func streamLeader(t *testing.T, js nats.JetStreamContext) string {
	t.Helper()
	info, err := js.StreamInfo(stream)
	require.NoError(t, err)
	return info.Cluster.Leader
}

func TestAnOwnerFindsNothingForADamagedValueAndTheStoreTakesNoWriteOverIt(t *testing.T) {
	t.Parallel()
	r := startOwners(t, 0)
	set(t, r.open(t), "ses_a", first)
	set(t, r.open(t), "ses_b", second)
	blocks, err := filepath.Glob(filepath.Join(r.server.StoreDir(), "jetstream", "$G", "streams", stream, "msgs", "*.blk"))
	require.NoError(t, err)
	require.Len(t, blocks, 1)
	block := blocks[0]
	r.server.Stop(t)
	stored, err := os.ReadFile(block)
	require.NoError(t, err)
	require.Equal(t, 1, bytes.Count(stored, []byte(first)))
	require.NoError(t, os.WriteFile(block, bytes.Replace(stored, []byte(first), []byte(second), 1), 0o600))
	r.server.Start(t)

	side := r.open(t)
	damaged := look(t, side, native.MarkKindMark, "ses_a")
	require.Equal(t, marks.Found{}, damaged.Found)
	require.Equal(t, second, idIn(t, look(t, side, native.MarkKindMark, "ses_b")), "the value behind it")
	_, err = side.Set(testwait.Context(t), "identity-a", damaged, standsAs(second))
	require.ErrorIs(t, err, markstore.ErrChanged)
	again := look(t, side, native.MarkKindMark, "ses_a")
	require.Equal(t, marks.ActStart, marks.Agent{State: marks.AgentSuspended, MarkID: first, MarkStore: "identity-a"}.JudgeMark("identity-a", again.Found, &damaged.Found))
}

// An end by fan-out stays until its owner has written it again. The owner's look and its reader both tell the two apart.
func TestTheStoreTellsAnEndThatStaysFromOneThatExpires(t *testing.T) {
	t.Parallel()
	r := startOwners(t, 0)
	ctx := testwait.Context(t)
	side := r.open(t)
	outside := over(t, testnats.Connect(t, r.server.AdminURL, nats.ReconnectBufSize(-1)))
	set(t, side, "ses_a", first)
	reading, err := outside.Read(ctx, owner, "ses_a")
	require.NoError(t, err)
	_, err = outside.End(ctx, reading, native.MarkEndMoved, time.Now())
	require.NoError(t, err)
	at := look(t, side, native.MarkKindMark, "ses_a")
	require.False(t, at.Expires, "a look at fan-out's end")
	require.False(t, changes(t, side, native.MarkKindMark, 1)[native.MarkKindMark+".ses_a"].Expires, "the reader brings fan-out's end")
	end, err := native.DecodeMark(at.Data)
	require.NoError(t, err)
	_, err = side.Set(ctx, "identity-a", at, end)
	require.NoError(t, err)
	require.True(t, look(t, side, native.MarkKindMark, "ses_a").Expires, "a look at the owner's own end")
	require.True(t, changes(t, side, native.MarkKindMark, 1)[native.MarkKindMark+".ses_a"].Expires, "the reader brings the owner's own end")
}
