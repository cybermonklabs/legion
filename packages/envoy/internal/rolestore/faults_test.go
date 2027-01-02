package rolestore_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/testkit/logtest"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roleservice"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roleservice/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/rolestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/rolestore/rolestoretest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/presence"
	"github.com/cybermonklabs/legion/packages/envoy/rolelease"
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
			r.put(t, bucket, bus.PrivateProjectsSyncedKey, []byte(time.Now().UTC().Format(time.RFC3339Nano)))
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
	if named, err := stores.Projects.Named(testwait.Context(t)); err == nil && !slices.Contains(named, "ACME") {
		t.Errorf("the private projects are read as %v, without the one in a block that does not open", named)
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
}

func askedByAnybody(t *testing.T, url string) *nats.Conn {
	t.Helper()
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	return conn
}

// The member had a write error, and answers the first asking of each question until its server is restarted.
// Where it answers each one, a read ends after the second for which the leader is asked, and not after five.
func TestTheStoresWorkBesideAMemberThatKnowsNoLeader(t *testing.T) {
	r := start(t)
	url := r.cluster.Servers[0].URL()
	var members []*testnats.LeaderlessMember
	for _, stream := range []string{leasesStream, presenceStream} {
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
}

// A member that has no Raft node yet names itself as the leader and holds nothing. A server can also give
// one question the answer to another.
func TestTheStoresDoNotOpenOnAnAnswerThatIsNotTheStreamsOwn(t *testing.T) {
	r := start(t)
	member := testnats.StartStartingMember(t, r.cluster.Servers[0].URL(), bus.Stream)
	member.Answers(func(bool) bool { return true })
	relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$JS.API.STREAM.INFO."+bus.Stream)
	relay.Misdirect(0, math.MaxInt, "$JS.API.STREAM.INFO."+native.RoleMailboxStream)
	for url, want := range map[string]error{member.URL(): bus.ErrNotFromLeader, relay.URL(): bus.ErrOtherAnswer} {
		stores, end, err := rolestore.Open(testwait.Context(t), askedByAnybody(t, url), &rolestore.Seen{}, nil, slog.New(slog.DiscardHandler))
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
	const try, tries = 1250 * time.Millisecond, 4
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
