package kvwatch_test

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
)

// leaderReadsOn is a bucket's jetstream context whose connection, the one the key list
// (bus.KeyValue.StoredKeys) and the leader's reads (bus.KeyValue.NewestHeldFromLeader) send on, is
// conn, while its stream reads and watches go through the connection of the context it embeds.
type leaderReadsOn struct {
	jetstream.JetStream
	conn *natsgo.Conn
}

func (s leaderReadsOn) Conn() *natsgo.Conn { return s.conn }

// A watcher whose holder writes no key of its bucket (kvwatch.WithoutWrites) writes no barrier,
// and the reads from the stream's leader its read makes once its scan has ended count toward
// ReadErr as a wait past a barrier does: a read whose key list does not answer for longer than
// the stale bound is reported as still waiting, with no failed read counted. The key list, a
// STREAM.INFO of the bucket's stream, goes out on a connection of its own (leaderReadsOn) through
// a relay that holds it (testnats.UnansweredRelay.HoldNext), while the watch and the stream reads
// go through the bucket's own connection. The client of that connection bounds the list by what
// is left until the test's waits give up (bus.WithBucketReadTimeout, untilGiveUp), so the list
// fails nothing while the relay holds it and the test moves the watcher's clock past the bound.
// Once the relay lets the list through, the read completes and ReadErr reports nothing. Every wait
// ends on its fact, bounded by the test binary's deadline alone.
func TestAWatcherThatMayNotWriteReportsReadsThatDoNotAnswerPastTheStaleBound(t *testing.T) {
	_, kv := bucket(t, testnats.URL(t))
	relay, client := noWriteLeaderListRelay(t, kv)
	release := make(chan struct{})
	var once sync.Once
	let := func() { once.Do(func() { close(release) }) }
	t.Cleanup(let)
	relay.HoldNext(release)

	clock := newClock()
	into := newSeen()
	timers := &pending{}
	w := kvwatch.New("test cache", bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), leaderReadsOn{JetStream: kv.Streams(), conn: client.Connection()}), into,
		kvwatch.WithoutWrites(), kvwatch.WithNow(clock.Now), kvwatch.WithAfterFunc(timers.afterFunc()),
		kvwatch.WithStreamProbeInterval(0), kvwatch.WithScanIdleTimeout(7*time.Hour))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the read's key list to reach the relay, which holds it", func() bool { return relay.Sent() > 0 })

	clock.advance(pastTheBound)
	if err := w.ReadErr(); !errors.Is(err, kvwatch.ErrUnverified) || !strings.Contains(err.Error(), "the read is still waiting") {
		t.Fatalf("ReadErr while the read's key list is held past the stale bound = %v, want %v saying the read is still waiting", err, kvwatch.ErrUnverified)
	}

	let()
	eventually(t, "the read to complete once its key list is answered", func() bool { return len(into.completions()) == 1 })
	if err := w.ReadErr(); err != nil {
		t.Fatalf("ReadErr once the read completed = %v, want nil", err)
	}
}

// A failed leader list is a completed failure, not a successful empty list: it sweeps nothing,
// counts once and arms the first failed read's reread. Only the fake clock moves ReadErr's age.
func TestAWatcherThatMayNotWriteCountsFailedLeaderListsWithoutSweeping(t *testing.T) {
	const heldByTheCopy = "held-by-the-copy"
	_, kv := bucket(t, testnats.URL(t))
	relay, client := noWriteLeaderListRelay(t, kv)
	release := make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	relay.HoldNext(release)
	clock := newClock()
	into := newSeen()
	into.hold(heldByTheCopy)
	timers := &pending{}
	w := kvwatch.New("test cache", bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), leaderReadsOn{
		JetStream: kv.Streams(), conn: client.Connection(),
	}), into, kvwatch.WithoutWrites(), kvwatch.WithNow(clock.Now),
		kvwatch.WithAfterFunc(timers.afterFunc()), kvwatch.WithStreamProbeInterval(0),
		kvwatch.WithScanIdleTimeout(7*time.Hour))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the leader list request to reach the relay before its connection fails", func() bool { return relay.Sent() == 1 })
	client.Connection().Close()
	eventually(t, "the failed leader list to arm its reread or incorrectly complete", func() bool {
		return len(timers.armed(5*time.Second)) > 0 || w.Following()
	})
	if done := len(into.completions()); done != 0 || w.Following() || !into.has(heldByTheCopy) {
		t.Fatalf("after the leader list failed: %d completions, Following %v, copy %v; want none, false and %s kept",
			done, w.Following(), into.keyList(), heldByTheCopy)
	}
	if waits := timers.armed(5 * time.Second); len(waits) != 1 || waits[0].stopped.Load() {
		t.Fatalf("the failed leader list armed %d five-second rereads, want exactly one still pending", len(waits))
	}
	if err := w.ReadErr(); err != nil {
		t.Fatalf("ReadErr within the failed leader list's stale bound = %v, want nil", err)
	}
	clock.advance(pastTheBound)
	countedOnce(t, w.ReadErr(), natsgo.ErrConnectionClosed, "list the keys of KV bucket")
}

// End the read while its real leader list is held. heldEnd's second nil can reach consume only
// after verification and its completion/failure callback returned, so the negative checks have a
// positive witness even for a stopped or replaced generation that drops ordinary records.
func TestANoWriteReadEndedDuringVerificationCannotComplete(t *testing.T) {
	for _, ending := range []string{"disconnect", "Stop", "replacing Rewatch"} {
		for _, fails := range []bool{false, true} {
			answer := "the list answers"
			if fails {
				answer = "the list fails"
			}
			t.Run(ending+"/"+answer, func(t *testing.T) {
				const heldByTheCopy = "held-by-the-copy"
				uri := testnats.URL(t)
				conn, kv := bucket(t, uri)
				closed := testnats.Connect(t, uri)
				closed.Close()
				clock := newClock()
				into := newSeen()
				into.hold(heldByTheCopy)
				timers := &pending{}
				w := kvwatch.New("test cache", bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), closedConn{
					JetStream: kv.Streams(), closed: closed,
				}), into, kvwatch.WithoutWrites(), kvwatch.WithNow(clock.Now),
					kvwatch.WithAfterFunc(timers.afterFunc()), kvwatch.WithStreamProbeInterval(0),
					kvwatch.WithScanIdleTimeout(7*time.Hour))
				t.Cleanup(w.Stop)
				w.Start()
				eventually(t, "the earlier failed leader list to arm its reread", func() bool { return len(timers.armed(5*time.Second)) == 1 })
				clock.advance(time.Minute)

				relay, client := noWriteLeaderListRelay(t, kv)
				release := make(chan struct{})
				var once sync.Once
				let := func() { once.Do(func() { close(release) }) }
				t.Cleanup(let)
				relay.HoldNext(release)
				end := newHeldEnd(t)
				end.let()
				handle := bus.NewKeyValue(kv.Legacy(), scripted(kv, end.step()), leaderReadsOn{
					JetStream: kv.Streams(), conn: client.Connection(),
				})
				if err := kvwatch.WatchOn(w, handle); err != nil {
					t.Fatalf("install the no-write read whose verification will end: %v", err)
				}
				eventually(t, "the next read's leader list to reach the relay", func() bool { return relay.Sent() == 1 })
				reads := into.reads()
				obsolete := reads[len(reads)-1]
				switch ending {
				case "disconnect":
					w.Disconnected()
				case "Stop":
					w.Stop()
				case "replacing Rewatch":
					if err := w.Rewatch(testContext(t), conn); err != nil {
						t.Fatalf("replace the read while its leader list is held: %v", err)
					}
					eventually(t, "the replacing Rewatch's own read to complete with the old list held", w.Following)
				}
				if fails {
					client.Connection().Close()
				} else {
					let()
				}
				wait(t, end.handled, "the obsolete consume loop to take its next nil after verification returned")
				for _, completed := range into.completions() {
					if completed.StreamRead == obsolete.StreamRead {
						t.Fatalf("the ended no-write read %d completed after its held leader list returned", obsolete.StreamRead)
					}
				}
				if n := len(timers.armed(5 * time.Second)); n != 1 || len(timers.armed(10*time.Second)) != 0 {
					t.Fatalf("the ended read armed recovery: %d five-second and %d ten-second rereads, want only the earlier failure's one",
						n, len(timers.armed(10*time.Second)))
				}
				clock.advance(time.Minute + time.Second)
				if ending == "replacing Rewatch" {
					if done := len(into.completions()); done != 1 || !w.Following() {
						t.Fatalf("after replacement and the obsolete callback: %d completions, Following %v; want only the replacement and true", done, w.Following())
					}
					if err := w.ReadErr(); err != nil {
						t.Fatalf("the obsolete verification changed ReadErr after the replacement completed: %v", err)
					}
				} else {
					err := w.ReadErr()
					countedOnce(t, err, natsgo.ErrConnectionClosed, "list the keys of KV bucket")
					if !strings.Contains(err.Error(), "for 2m1s over 1 reads") {
						t.Fatalf("the ended verification moved the earlier run's start: %v, want its original 2m1s age", err)
					}
					if done := len(into.completions()); done != 0 || !into.has(heldByTheCopy) || w.Following() {
						t.Fatalf("after the ended verification: %d completions, copy %v, Following %v; want none, %s kept and false",
							done, into.keyList(), w.Following(), heldByTheCopy)
					}
				}
			})
		}
	}
}

// noWriteLeaderListRelay keeps stream checks and watches on kv's connection. Only the key list
// uses the returned client's real connection, whose request bound is the test's give-up moment.
func noWriteLeaderListRelay(t *testing.T, kv bus.KeyValue) (*testnats.UnansweredRelay, *bus.Client) {
	t.Helper()
	relay := testnats.StartUnansweredRelayOn(t, kv.Streams().Conn().ConnectedUrl(), "$JS.API.STREAM.INFO.KV_"+kv.Bucket())
	client, err := bus.Connect([]string{relay.URL()}, bus.WithBucketReadTimeout(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("connect the leader list reader through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	return relay, client
}
