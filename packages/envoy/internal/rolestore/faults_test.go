package rolestore_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

var errNobodyKnows = errors.New("nobody can say whether the project is public")

func public(ctx context.Context, stores roleservice.Stores, project string) error {
	if stores.Projects.Public(ctx, project) == rolelease.Unknown {
		return errNobodyKnows
	}
	return nil
}

func isHeld(ctx context.Context, stores roleservice.Stores, key string) error {
	record, err := stores.Leases.Read(ctx, key)
	if err == nil && !bytes.Equal(record.Value, storetest.Record("held")) {
		err = fmt.Errorf("the lease is read as %+v", record)
	}
	return err
}

// The server says "not found" for a record in a block that it cannot open. A role whose lease is read that
// way has a holder, and the same holds for each other record. The byte limit gives small blocks, so that
// four fillers close the one with the records.
func TestARecordThatCannotBeReadIsNotAbsent(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root opens every file")
	}
	const broken = 2
	r := start(t)
	streams := []string{leasesStream, groupsStream, copyStream, presenceStream, projectsStream}
	for _, stream := range streams {
		small := rolestoretest.Configs()[stream]
		small.MaxBytes = 100_000
		rolestoretest.Delete(t, r.conn, stream)
		rolestoretest.Make(t, r.cluster, r.conn, small)
	}
	r.put(t, bus.RoleLeasesBucket, "ACME.reviewer", storetest.Record("held"))
	r.put(t, bus.RoleLeasesBucket, "ACME.architect", storetest.Record("held"))
	r.serve(t, roleservice.Groups{Small: roleservice.Group{Side: roleservice.SideService}, Rest: roleservice.Group{Side: roleservice.SideService}})
	r.seen(t, "ses_1", "p1")
	r.put(t, bus.PrivateProjectsBucket, "ACME", []byte("private"))

	var blocks []string
	for _, stream := range streams {
		bucket := stream[len("KV_"):]
		for range 4 {
			r.put(t, bucket, "filler", make([]byte, 10_000))
		}
		if stream == projectsStream {
			r.put(t, bucket, bus.PrivateProjectsSyncedKey, rolestoretest.Synced())
		}
		blocks = append(blocks, filepath.Join(r.cluster.Servers[broken].StoreDir(), "jetstream", "$G", "streams", stream, "msgs", "1.blk"))
	}
	r.spoil(t, leasesStream, "ACME.architect", "an error")
	written := map[string]uint64{}
	for _, stream := range streams {
		written[stream] = r.last(t, stream)
	}
	stored := func() {
		for stream, last := range written {
			r.cluster.AwaitStreamStored(t, "$G", stream, 3, last)
		}
	}
	chmod := func(mode os.FileMode) {
		for _, block := range blocks {
			if err := os.Chmod(block, mode); err != nil {
				t.Fatal(err)
			}
		}
	}
	stored()
	r.cluster.Servers[broken].Stop(t)
	chmod(0)
	r.cluster.Servers[broken].Start(t)
	r.cluster.AwaitReady(t)
	stored()
	for _, stream := range streams {
		r.cluster.MoveStreamLeader(t, stream, broken)
	}

	stores := r.open(t, r.client(t, r.cluster.URL()))
	reads := map[string]func(ctx context.Context) error{
		"the lease":                 func(ctx context.Context) error { return isHeld(ctx, stores, "ACME.reviewer") },
		"the lease under an answer": func(ctx context.Context) error { return isHeld(ctx, stores, "ACME.architect") },
		"the groups":                func(ctx context.Context) error { _, err := stores.Groups.Read(ctx); return err },
		"the presence": func(ctx context.Context) error {
			answer, err := stores.Presence.Read(ctx, "ses_1", "p1")
			if err == nil && answer.Seen.IsZero() {
				t.Errorf("the presence is read as %+v", answer)
			}
			if outage := new(presence.Outage); errors.As(err, &outage) {
				return errNobodyKnows
			}
			return err
		},
		"the project": func(ctx context.Context) error { return public(ctx, stores, "ACME") },
	}
	for name, read := range reads {
		if err := read(testwait.Context(t)); !errors.Is(err, bus.ErrUnreadableSubject) && !errors.Is(err, errNobodyKnows) {
			t.Errorf("%s in a block that does not open: %v", name, err)
		}
	}
	if private, err := stores.Projects.Private(testwait.Context(t)); !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Errorf("the private projects, with one in a block that does not open, are read as %v (%v), want %v", private, err, bus.ErrUnreadableSubject)
	}
	if record, err := stores.Leases.Read(testwait.Context(t), "nobody"); err != nil || record.Found {
		t.Errorf("a key that nobody wrote is read as %+v (%v), want none", record, err)
	}
	if record, err := stores.Leases.Read(testwait.Context(t), "ACME.reviewer"); !errors.Is(err, rolelease.ErrUnreadable) {
		t.Errorf("a record in a block that does not open is read as %+v (%v), want %v", record, err, rolelease.ErrUnreadable)
	}
	world := storetest.NewWorldOn(time.Now)
	mine := world.Stores()
	mine.Leases = stores.Leases
	last := r.last(t, leasesStream)
	architect := native.RoleClaimRequest{Role: "architect", Project: "ACME", ClientInstanceID: "p1", Mode: native.RoleClaimModeSoft}
	if got := world.EngineOn(mine).Claim(testwait.Context(t), agent("ses_2"), architect); got.Result != native.RoleClaimResultUnavailable {
		t.Errorf("a claim of the role under an answer hears %+v, want unavailable", got)
	}
	if after := r.last(t, leasesStream); after != last {
		t.Errorf("the claim wrote: the stream went from %d to %d", last, after)
	}
	chmod(0o640)
	for name, read := range reads {
		if err := read(testwait.Context(t)); err != nil {
			t.Errorf("%s once its block opens again: %v", name, err)
		}
	}
	if private, err := stores.Projects.Private(testwait.Context(t)); err != nil || !slices.Equal(private, []string{"ACME", "filler"}) {
		t.Errorf("the private projects once their block opens again are read as %v (%v)", private, err)
	}
}

func askedByAnybody(t *testing.T, url string) *nats.Conn {
	t.Helper()
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	return conn
}

// The member had a write error, and answers the first asking of each question until its server is restarted.
// Where it answers each one, a read ends after the second for which the leader is asked, and not after five. So it
// does where each answer comes late, as from a server that knows no leader of JetStream itself. A read has time for
// one question and two more there, and the two reads of a presence share the time for asking again. The leases have
// a watch, which asks at times of its own, so the questions are counted at the links and not at the leases.
func TestTheStoresWorkBesideAMemberThatKnowsNoLeader(t *testing.T) {
	r := start(t)
	url := r.cluster.Servers[0].URL()
	var members []*testnats.LeaderlessMember
	for _, stream := range []string{leasesStream, presenceStream, linksStream} {
		member := testnats.StartLeaderlessMember(t, url, stream)
		members, url = append(members, member), member.URL()
	}
	r.seen(t, "ses_1", "p1")
	stores := r.open(t, askedByAnybody(t, url))
	if landed, err := stores.Leases.Write(testwait.Context(t), "ACME.reviewer", storetest.Record("held"), 0); err != nil || !landed {
		t.Fatalf("write a lease: %t, %v", landed, err)
	}
	reads := map[string]func(ctx context.Context) error{
		"the lease": func(ctx context.Context) error { return isHeld(ctx, stores, "ACME.reviewer") },
		"the keys": func(ctx context.Context) error {
			keys, err := stores.Leases.Keys(ctx, ">")
			if err == nil && !slices.Equal(keys, []string{"ACME.reviewer"}) {
				err = fmt.Errorf("they are read as %q", keys)
			}
			return err
		},
		"the copy": func(ctx context.Context) error {
			return testwait.Until(t, "the first copy of the leases, which the stores make beside their opening", func() (error, bool) {
				leases, err := stores.Held.All(ctx)
				if err == nil && !maps.EqualFunc(leases, map[string][]byte{"ACME.reviewer": storetest.Record("held")}, bytes.Equal) {
					return fmt.Errorf("it is read as %q", leases), true
				}
				return err, err == nil || errors.Is(err, bus.ErrNotFromLeader)
			})
		},
		"the presence": func(ctx context.Context) error {
			seen, err := stores.Presence.Read(ctx, "ses_1", "p1")
			if err == nil && seen.Seen.IsZero() {
				err = fmt.Errorf("it is read as %+v", seen)
			}
			return err
		},
	}
	for name, read := range reads {
		if err := read(testwait.Context(t)); err != nil {
			t.Errorf("read %s: %v", name, err)
		}
	}
	for _, member := range members {
		member.Answers(testnats.AnswersAlone, testnats.AnswersAlone)
	}
	reads["the copy"] = func(ctx context.Context) error { _, err := stores.Held.All(ctx); return err }
	for name, read := range reads {
		started := time.Now()
		if err := read(testwait.Context(t)); err == nil || errors.Is(err, context.DeadlineExceeded) || time.Since(started) > 4*time.Second {
			t.Errorf("read %s where a member without a leader answers each question: %v after %s", name, err, time.Since(started))
		}
	}

	for _, member := range members {
		member.Answers(testnats.AnswersLate, testnats.AnswersLate)
	}
	for name, read := range map[string]func(ctx context.Context) error{
		"a link":       func(ctx context.Context) error { _, err := stores.Links.Read(ctx, "ses_1"); return err },
		"the links":    func(ctx context.Context) error { _, err := stores.Links.Keys(ctx, ">"); return err },
		"the copy":     reads["the copy"],
		"the presence": reads["the presence"],
	} {
		err := read(testwait.Context(t))
		if code, _ := bus.ClusterStateAnswer(err); code != int(nats.JSErrCodeJetStreamNotAvailable) {
			t.Errorf("read %s where each answer says after %s that JetStream has no leader: %v", name, testnats.LateAnswer, err)
		}
	}
	if asked := members[1].Asked(); asked > 4 {
		t.Errorf("the presence was read with %d questions, want at most 3 for its first read and 1 for the next", asked)
	}
	if asked := members[2].Asked(); asked > 6 {
		t.Errorf("a link and the links were read with %d questions, want at most 3 for each", asked)
	}
}

// A server says that JetStream has no leader only half a second after it was asked. A try that ends before the
// second of asking again is over hides that, and the read goes on until its whole time is up.
func TestAReadWithoutALeaderOfJetStreamEndsWithThatCause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		unavailable := &nats.APIError{Code: http.StatusServiceUnavailable, ErrorCode: nats.JSErrCodeJetStreamNotAvailable}
		started, asked := time.Now(), 0
		_, err := rolestore.AtLeader(t.Context(), func(ctx context.Context) (string, error) {
			return bus.AskLeader(ctx, func(ctx context.Context) (string, error) {
				asked++
				select {
				case <-time.After(testnats.LateAnswer):
					return "", unavailable
				case <-ctx.Done():
					return "", ctx.Err()
				}
			})
		})
		if took, want := time.Since(started), testnats.LateAnswer+bus.LeaderAskLimit; !errors.Is(err, unavailable) || took != want || asked != 3 {
			t.Errorf("the read ends after %s and %d questions with %v, want %v after %s and 3", took, asked, err, unavailable, want)
		}
	})
}

// A member that has no Raft node yet names itself as the leader and holds nothing. A server can also give
// one question the answer to another.
func TestTheStoresDoNotOpenOnAnAnswerThatIsNotTheStreamsOwn(t *testing.T) {
	r := start(t)
	member := testnats.StartStartingMember(t, r.cluster.Servers[0].URL(), bus.Stream)
	member.Answers(func(bool) bool { return true })
	relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$JS.API.STREAM.INFO."+bus.Stream)
	relay.Misdirect(0, math.MaxInt, "$JS.API.STREAM.INFO."+topology.RoleMailStream(0).Name())
	for url, want := range map[string]error{member.URL(): bus.ErrNotFromLeader, relay.URL(): bus.ErrOtherAnswer} {
		stores, end, err := rolestore.Open(testwait.Context(t), askedByAnybody(t, url), r.calls, rolestore.NewSeen(time.Now), nil, slog.New(slog.DiscardHandler))
		if err == nil {
			end()
		}
		if !errors.Is(err, want) {
			t.Errorf("the stores open as %+v (%v), want %v", stores, err, want)
		}
	}
}

type result struct {
	what string
	took time.Duration
	err  error
}

// Without a leader each call ends within its limit, and it works again once there is one. The leader stops
// last: with another follower still there it could hand its lead to the server that is left, which would
// lead on until it notices that it is alone.
func TestAStreamWithoutALeader(t *testing.T) {
	r := start(t)
	rolestoretest.Private(t, r.conn)
	var opened []roleservice.Stores
	for _, server := range r.cluster.Servers {
		opened = append(opened, r.open(t, r.client(t, server.URL())))
	}
	info := testnats.AwaitStreamCopies(t, r.js, leasesStream, 3)
	stopped := []int{r.cluster.Member(info.Cluster.Replicas[0].Name), r.cluster.Member(info.Cluster.Leader)}
	kept := r.cluster.Member(info.Cluster.Replicas[1].Name)
	left, stores := r.cluster.MemberJetStream(t, kept), opened[kept]
	for _, member := range stopped {
		r.cluster.Servers[member].Stop(t)
	}
	testwait.Until(t, "the server that is left to have no leader", func() (string, bool) {
		info, err := left.StreamInfo(leasesStream, nats.MaxWait(200*time.Millisecond))
		if err != nil {
			return err.Error(), true
		}
		return info.Cluster.Leader, info.Cluster.Leader == ""
	})

	calls := map[string]func(ctx context.Context) error{
		"read a lease":  func(ctx context.Context) error { _, err := stores.Leases.Read(ctx, "ACME.reviewer"); return err },
		"list the keys": func(ctx context.Context) error { _, err := stores.Leases.Keys(ctx, ">"); return err },
		"write a lease": func(ctx context.Context) error {
			_, err := stores.Leases.Write(ctx, "ACME.architect", storetest.Record("held"), 0)
			return err
		},
		"read the copy": func(ctx context.Context) error { _, err := stores.Held.All(ctx); return err },
		"store a notice": func(ctx context.Context) error {
			return stores.Notices.Store(ctx, storetest.NoticeSubject, "notice.role.1", nil)
		},
	}
	others := map[string]func(ctx context.Context) error{
		"read the groups":    func(ctx context.Context) error { _, err := stores.Groups.Read(ctx); return err },
		"read a presence":    func(ctx context.Context) error { _, err := stores.Presence.Read(ctx, "ses_1", "p1"); return err },
		"list the presences": func(ctx context.Context) error { _, err := stores.Presence.Known(ctx); return err },
		"judge a project":    func(ctx context.Context) error { return public(ctx, stores, "ACME") },
	}
	all, ended := maps.Clone(calls), make(chan result, len(calls)+len(others))
	maps.Copy(all, others)
	for name, call := range all {
		go func() {
			started := time.Now()
			err := call(testwait.Context(t))
			ended <- result{name, time.Since(started), err}
		}()
	}
	for range all {
		got := testwait.Receive(t, "a call without a leader to end", ended)
		if _, fails := calls[got.what]; fails && got.err == nil {
			t.Errorf("%s: it worked without a leader", got.what)
		}
		if got.took > 6*time.Second {
			t.Errorf("%s: without a leader it took %s", got.what, got.took)
		}
	}
	for _, member := range stopped {
		r.cluster.Servers[member].Start(t)
	}
	r.cluster.AwaitReady(t)
	for name, call := range all {
		testwait.Until(t, name+": to work once there is a leader", func() (error, bool) {
			err := call(testwait.Context(t))
			return err, err == nil
		})
	}
	testwait.Until(t, "the copy to be whole again", func() (error, bool) {
		all, err := stores.Held.All(testwait.Context(t))
		if _, there := all["ACME.architect"]; err == nil && !there {
			t.Fatalf("the copy says that it is whole, and has %q", all)
		}
		return err, err == nil
	})
}

// Deletes can make a stream stand still for seconds, and an answer can be lost. A read asks again, and a
// write is sent once and waits.
func TestAStreamThatStandsStill(t *testing.T) {
	const still = 3 * time.Second
	r := start(t)
	info, err := r.js.StreamInfo(leasesStream)
	if err != nil {
		t.Fatal(err)
	}
	away := r.cluster.Servers[(r.cluster.Member(info.Cluster.Leader)+1)%3]
	stores := r.open(t, r.client(t, away.URL()))
	r.put(t, bus.RoleLeasesBucket, "ACME.reviewer", storetest.Record("held"))

	ended := make(chan result, 2)
	started := time.Now()
	thaw := r.cluster.FreezeRoutes(t)
	t.Cleanup(thaw)
	go func() {
		err := isHeld(testwait.Context(t), stores, "ACME.reviewer")
		ended <- result{"the read", time.Since(started), err}
	}()
	go func() {
		landed, err := stores.Leases.Write(testwait.Context(t), "ACME.architect", storetest.Record("held"), 0)
		if err == nil && !landed {
			err = errors.New("another write came first")
		}
		ended <- result{"the write", time.Since(started), err}
	}()
	testwait.Span(t, still, "no server hears another one for so long")
	thaw()
	for range 2 {
		if got := testwait.Receive(t, "a call that met the standstill to end", ended); got.err != nil || got.took < still {
			t.Errorf("%s ended after %s: %v", got.what, got.took, got.err)
		}
	}
	if after, err := r.js.StreamInfo(leasesStream); err != nil || after.State.LastSeq != 2 {
		t.Errorf("the stream has taken %+v (%v), want one lease of each write", after, err)
	}

	lost := func(subject string, requests int) (*testnats.UnansweredRelay, roleservice.Bucket) {
		relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), subject)
		leases := r.open(t, r.client(t, relay.URL())).Leases
		relay.Arm(requests)
		return relay, leases
	}
	relay, leases := lost("$JS.API.STREAM.MSG.GET."+leasesStream, 1)
	if record, err := leases.Read(testwait.Context(t), "ACME.reviewer"); err != nil || !record.Found || relay.Sent() != 2 {
		t.Errorf("a read whose first request was lost is %+v (%v) after %d requests", record, err, relay.Sent())
	}
	relay, leases = lost("$JS.API.STREAM.MSG.GET."+leasesStream, 1000)
	started = time.Now()
	if _, err := leases.Read(testwait.Context(t), "ACME.reviewer"); err == nil || time.Since(started) > 10*time.Second {
		t.Errorf("a read that nobody answers ended after %s and %d requests: %v", time.Since(started), relay.Sent(), err)
	}
	relay, leases = lost("$KV."+bus.RoleLeasesBucket+".ACME.tester", 1)
	if landed, err := leases.Write(testwait.Context(t), "ACME.tester", storetest.Record("held"), 0); err == nil || landed || relay.Sent() != 1 {
		t.Errorf("a write that was lost is %t (%v) after it was sent %d times", landed, err, relay.Sent())
	}
}

// A request compares the clock with its deadline too, and gives its error a moment before the context has
// one. A read that waited for the context's error took that one for an answer, and ended with time left.
func TestAReadWhoseTimeIsUpIsAskedAgain(t *testing.T) {
	const try, tries = 1750 * time.Millisecond, 3
	for name, timeIsUp := range map[string]error{
		"with the context's error":  fmt.Errorf("the window elapsed: %w", context.DeadlineExceeded),
		"with an error of its own":  errors.New("the window elapsed"),
		"with the client's timeout": nats.ErrTimeout,
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				before := 0
				read := func(unheard int, wait time.Duration) (asked int, took time.Duration, err error) {
					started := time.Now()
					_, err = rolestore.AtLeader(t.Context(), func(ctx context.Context) (string, error) {
						if asked++; asked > unheard {
							return "read", nil
						}
						time.Sleep(wait)
						if ctx.Err() == nil {
							before++
						}
						return "", timeIsUp
					})
					return asked, time.Since(started), err
				}
				const early = try - time.Nanosecond
				if asked, took, err := read(1, early); !errors.Is(err, timeIsUp) || asked != 1 || took != early {
					t.Errorf("an error that comes in time: %v after %d tries and %s, want it at once", err, asked, took)
				}
				before = 0
				for range 100 {
					if asked, took, err := read(tries-1, try); err != nil || asked != tries || took != (tries-1)*try {
						t.Fatalf("a read that the last try answers: %v after %d tries and %s", err, asked, took)
					}
					if asked, took, err := read(tries, try); !errors.Is(err, timeIsUp) || asked != tries || took != tries*try {
						t.Fatalf("a read that nobody answers: %v after %d tries and %s, want the error after %d", err, asked, took, tries)
					}
				}
				if before == 0 {
					t.Error("no try ended before its context had an error")
				}
			})
		})
	}
}

// Each case changes the key after it was read, so the write's own answer is a refusal.
func TestACrossedAcknowledgementIsNoAnswer(t *testing.T) {
	const key = "ACME.reviewer"
	r := start(t)
	for bucket, of := range map[string]func(roleservice.Stores) roleservice.Bucket{
		bus.RoleLeasesBucket:     func(s roleservice.Stores) roleservice.Bucket { return s.Leases },
		bus.RoleSuccessionBucket: func(s roleservice.Stores) roleservice.Bucket { return s.Links },
		bus.RoleOutcomesBucket:   func(s roleservice.Stores) roleservice.Bucket { return s.Outcomes },
	} {
		t.Run(bucket, func(t *testing.T) {
			relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$KV."+bucket+"."+key)
			store := of(r.open(t, testnats.Connect(t, relay.URL(), nats.ReconnectBufSize(-1))))
			r.put(t, bucket, "filler", storetest.Record("filler"))
			r.put(t, bucket, key, storetest.Record("read"))
			read, err := store.Read(testwait.Context(t), key)
			if err != nil {
				t.Fatal(err)
			}
			r.put(t, bucket, key, storetest.Record("newer"))
			if landed, err := store.Write(testwait.Context(t), key, storetest.Record("ours"), read.Revision); landed || err != nil {
				t.Fatalf("the write with its own answer: %t, %v, want refused", landed, err)
			}
			for name, acknowledged := range map[string]string{
				"own":   fmt.Sprintf(`{"stream":"KV_%s","seq":%d}`, bucket, read.Revision),
				"other": `{"stream":"OTHER","seq":900000}`,
			} {
				crossed := "crossed." + name + "." + bucket
				testnats.RespondOn(t, r.conn, crossed, acknowledged)
				relay.Misdirect(0, 1, crossed)
				landed, err := store.Write(testwait.Context(t), key, storetest.Record("ours"), read.Revision)
				if landed || !errors.Is(err, bus.ErrOtherAnswer) || relay.Sent() != 1 {
					t.Errorf("the write that hears %s is %t, %v after %d sends, want %v after 1: nobody knows whether it landed", acknowledged, landed, err, relay.Sent(), bus.ErrOtherAnswer)
				}
			}
		})
	}
}

// A claim hears the acknowledgement of another write, so it cannot say who holds the role. The same claim again says what
// the store has.
func TestAClaimThatHearsACrossedAcknowledgementIsUnavailable(t *testing.T) {
	r := start(t)
	r.serve(t, roleservice.Groups{Small: roleservice.Group{Side: roleservice.SideService}, Rest: roleservice.Group{Side: roleservice.SideService}})
	relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$KV."+bus.RoleLeasesBucket+"."+role)
	stores := r.open(t, testnats.Connect(t, relay.URL(), nats.ReconnectBufSize(-1)))
	engine := engineOn(stores, nil)
	taken := func(t *testing.T, session string) {
		t.Helper()
		got := engine.Claim(testwait.Context(t), agent(session), claim)
		record, err := stores.Leases.Read(testwait.Context(t), role)
		if err != nil {
			t.Fatal(err)
		}
		lease, err := rolelease.DecodeLease(rolelease.Role{Project: claim.Project, Name: claim.Role}, record.Value)
		if err != nil || got.Result != native.RoleClaimResultHeld || lease.Holder == nil || lease.Holder.Session != session || lease.Epoch != got.HolderEpoch {
			t.Fatalf("the claim of %s hears %+v, and the store has %s (%v)", session, got, record.Value, err)
		}
		release := native.RoleReleaseRequest{Mode: native.RoleReleaseModeRelease, HeldRole: native.HeldRole{Role: claim.Role, Project: claim.Project, HolderEpoch: got.HolderEpoch}}
		if got := engine.Release(testwait.Context(t), agent(session), release); got.Result != native.RoleEndResultDone {
			t.Fatalf("the release by %s hears %+v", session, got)
		}
	}
	for name, acknowledged := range map[string]func(read uint64) string{
		"other": func(uint64) string { return `{"stream":"OTHER","seq":900000}` },
		"read":  func(read uint64) string { return fmt.Sprintf(`{"stream":%q,"seq":%d}`, leasesStream, read) },
	} {
		t.Run(name, func(t *testing.T) {
			taken(t, "ses_1")
			testnats.RespondOn(t, r.conn, "crossed.claim."+name, acknowledged(r.last(t, leasesStream)))
			relay.Misdirect(0, 1, "crossed.claim."+name)
			if got := engine.Claim(testwait.Context(t), agent("ses_2"), claim); got.Result != native.RoleClaimResultUnavailable || relay.Sent() != 1 {
				t.Errorf("the claim hears %+v after %d writes, want unavailable after 1", got, relay.Sent())
			}
			taken(t, "ses_2")
		})
	}
}

func TestANoticeIsNotStoredByACrossedAcknowledgement(t *testing.T) {
	r := start(t)
	relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), storetest.NoticeSubject)
	stores := r.open(t, testnats.Connect(t, relay.URL(), nats.ReconnectBufSize(-1)))
	for name, acknowledged := range map[string]string{"other": `{"stream":"OTHER","seq":9}`, "empty": `{"stream":"` + bus.Stream + `"}`} {
		testnats.RespondOn(t, r.conn, "crossed.notice."+name, acknowledged)
		relay.Misdirect(0, 1, "crossed.notice."+name)
		if err := stores.Notices.Store(testwait.Context(t), storetest.NoticeSubject, "notice.role.1", nil); !errors.Is(err, bus.ErrOtherAnswer) || relay.Sent() != 1 {
			t.Errorf("a notice that hears %s: %v after %d sends, want %v after 1", acknowledged, err, relay.Sent(), bus.ErrOtherAnswer)
		}
	}
}

func TestACrossedAnswerOpensNoStore(t *testing.T) {
	r := start(t)
	for name, row := range map[string]struct {
		stream, other string
		pass          int
	}{
		"the bucket":                          {leasesStream, linksStream, 0},
		"the handle of its watch":             {leasesStream, linksStream, 1},
		"the bucket's settings":               {leasesStream, linksStream, 2},
		"a mail stream's settings":            {topology.RoleMailStream(2).Name(), bus.Stream, 0},
		"the settings of another mail stream": {topology.RoleMailStream(2).Name(), topology.RoleMailStream(1).Name(), 0},
	} {
		for others, fails := range map[int]error{1: nil, 2: bus.ErrOtherAnswer} {
			t.Run(fmt.Sprintf("%s, %d", name, others), func(t *testing.T) {
				relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$JS.API.STREAM.INFO."+row.stream)
				relay.Misdirect(row.pass, others, "$JS.API.STREAM.INFO."+row.other)
				client := testnats.Connect(t, relay.URL(), nats.ReconnectBufSize(-1))
				_, end, err := rolestore.Open(testwait.Context(t), client, r.calls, rolestore.NewSeen(time.Now), nil, slog.New(slog.DiscardHandler))
				if err == nil {
					end()
				}
				if !errors.Is(err, fails) {
					t.Errorf("after %d answers of %s Open says %v, want %v", others, row.other, err, fails)
				}
			})
		}
	}
}

func TestACrossedBucketIsRefusedAlsoBesideItsOwnWatch(t *testing.T) {
	const key, info = "ACME.reviewer", "$JS.API.STREAM.INFO."
	r := start(t)
	r.put(t, bus.RoleLeasesBucket, key, storetest.Record("held"))
	bucket := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), info+leasesStream)
	bucket.Misdirect(0, 1, info+linksStream)
	watch := testnats.StartUnansweredRelayOn(t, bucket.URL(), info+linksStream)
	watch.Misdirect(0, 1, info+leasesStream)
	stores := r.open(t, testnats.Connect(t, watch.URL(), nats.ReconnectBufSize(-1)))
	if err := isHeld(testwait.Context(t), stores, key); err != nil {
		t.Errorf("after a crossed answer for the bucket and one for its watch: %v", err)
	}
}

// One wrong answer ends the read of the copy, and leaves no error behind.
func TestTheCopyOfTheLeasesIsReadAgain(t *testing.T) {
	r := start(t)
	r.put(t, bus.RoleLeasesBucket, "ACME.reviewer", storetest.Record("held"))
	relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$JS.API.STREAM.INFO."+leasesStream)
	var logs logtest.Buffer
	stores := r.openWith(t, testnats.Connect(t, relay.URL(), nats.ReconnectBufSize(-1)), nil, slog.New(slog.NewTextHandler(&logs, nil)))
	whole := func() {
		t.Helper()
		started := time.Now()
		if err := testwait.Until(t, "the copy to be whole", func() (error, bool) {
			all, err := stores.Held.All(testwait.Context(t))
			if err == nil && all["ACME.reviewer"] == nil {
				t.Fatalf("the copy says that it is whole, and has %q", all)
			}
			return err, err == nil || time.Since(started) > time.Minute
		}); err != nil {
			t.Fatalf("after a minute: %v", err)
		}
	}
	whole()
	relay.Misdirect(0, 1, "$JS.API.STREAM.INFO.nothing")
	logtest.AwaitLogged(t, &logs, "the watch to hear that its bucket is gone", "bucket was deleted under its watcher")
	whole()
}
