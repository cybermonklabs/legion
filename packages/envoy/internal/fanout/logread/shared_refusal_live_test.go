//go:build natslive

package logread

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/unanswered"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const sharedReadLimit = 2 * time.Second

// TestLiveAnotherSendsRefusalDoesNotEndAPermittedRead gives a reader's connection, which other
// senders share, the server's refusal of an earlier read of the log by another sender, and lets the
// client parse it only after the reader's own read of the log went out. The grant permits that read,
// and the network loses it, so it goes unanswered. The refusal is not the read's own, so it ends
// nothing: the read asks again on a connection of its own and gets message 1. It catches a reader
// that takes any refusal of its subject that came in while its read waited, and so ends the whole
// reading on a missing right that the reader holds.
func TestLiveAnotherSendsRefusalDoesNotEndAPermittedRead(t *testing.T) {
	const subject = "$JS.API.STREAM.MSG.GET.LOG"
	seed, user := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, user, ">")
	setup, err := nats.Connect(grant.URL, testnats.SeedOption(t, seed))
	if err != nil {
		t.Fatal(err)
	}
	rig := rigOn(t, setup)
	rig.publish(t, 1)
	proxy := testnats.StartProxy(t, grant.URL)
	conn, err := nats.Connect(proxy.URL(), testnats.SeedOption(t, seed))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn, jetstream.WithDefaultTimeout(sharedReadLimit))
	if err != nil {
		t.Fatal(err)
	}
	r := openReader(t, liveRig{js: js, conn: conn, stream: rig.stream}, 1, WithDial(bus.DialWith(grant.URL, testnats.SeedOption(t, seed))))

	grant.Grant(t, "_INBOX.>")
	proxy.FreezeServerReplies()
	t.Cleanup(proxy.Restore)
	if err := conn.Publish(subject, []byte(`{"seq":2}`)); err != nil {
		t.Fatalf("publish the other sender's read: %v", err)
	}
	testwait.Until(t, "the server to refuse the other sender's read", func() (string, bool) {
		log := grant.Log()
		return log, strings.Contains(log, "Publish Violation") && strings.Contains(log, subject)
	})
	grant.Grant(t, ">")
	if conn.Stats().Reconnects != 0 {
		t.Fatal("the grant came with a new connection, so the earlier refusal is not on the connection of the read and the test proves nothing")
	}

	held := proxy.Withhold(subject, `{"seq":1}`)
	type answer struct {
		seq uint64
		err error
	}
	answered := make(chan answer, 1)
	go func() {
		m, err := r.Get(testwait.Context(t), 1)
		answered <- answer{seq: m.Seq, err: err}
	}()
	testwait.Receive(t, "the proxy to hold the reader's read", held.Held())
	proxy.Restore()
	testwait.Until(t, "the client to parse the server's refusal of the other sender's read", func() (error, bool) {
		last := conn.LastError()
		if last == nil {
			return nil, false
		}
		refused, ok := bus.RefusedPublishSubject(last)
		return last, ok && refused == subject
	})
	held.Drop()
	got := testwait.Receive(t, "the reader's read", answered)
	if errors.Is(got.err, nats.ErrPermissionViolation) {
		t.Fatalf("the permitted read ended with %v: the other sender's refusal, which is not its own", got.err)
	}
	if got.err != nil || got.seq != 1 {
		t.Fatalf("the permitted read answered message %d, %v, want message 1 from its second send", got.seq, got.err)
	}
}

const (
	slowSubject  = "slow"
	siblingInbox = "_INBOX.sibling"
	otherLogRead = "$JS.API.STREAM.MSG.GET.LOG2"
)

func sharedRig(t testing.TB, conn *nats.Conn, rig liveRig) liveRig {
	t.Helper()
	js, err := jetstream.New(conn, jetstream.WithDefaultTimeout(sharedReadLimit))
	if err != nil {
		t.Fatal(err)
	}
	return liveRig{js: js, conn: conn, stream: rig.stream}
}

func slowConnection(t testing.TB, url, seed string) *nats.Conn {
	t.Helper()
	conn, err := nats.Connect(url, testnats.SeedOption(t, seed))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	slow, err := conn.SubscribeSync(slowSubject)
	if err != nil {
		t.Fatal(err)
	}
	if err := slow.SetPendingLimits(1, -1); err != nil {
		t.Fatal(err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	return conn
}

func awaitRefusal(t testing.TB, conn *nats.Conn, subject string) {
	t.Helper()
	testwait.Until(t, "the client to parse the server's refusal of "+subject, func() (error, bool) {
		last := conn.LastError()
		if last == nil {
			return nil, false
		}
		refused, ok := bus.RefusedPublishSubject(last)
		return last, ok && refused == subject
	})
}

func takeTheRefusalsPlace(t testing.TB, sender, conn *nats.Conn) {
	t.Helper()
	for range 2 {
		if err := sender.Publish(slowSubject, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := sender.Flush(); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "a slow consumer's error to take the refusal's place as the connection's last error", func() (error, bool) {
		last := conn.LastError()
		return last, errors.Is(last, nats.ErrSlowConsumer)
	})
}

func stillOpen[T any](t testing.TB, what string, answered <-chan T) {
	t.Helper()
	select {
	case got := <-answered:
		t.Fatalf("%s ended with %+v before the test changed the connection's last error, so the test proves nothing", what, got)
	default:
	}
}

// TestLiveARefusedReadEndsWhereAnotherErrorTookTheRefusalsPlace has the server refuse a reader's read of
// the log, and lets a slow consumer's error take the refusal's place as the connection's last error
// before the read's wait ends. The read still ends with its refusal, from its repeat on a connection of
// its own. It catches a reader that takes a refusal from the connection's last error, which by then holds
// another error, and so asks again for as long as the right is missing.
func TestLiveARefusedReadEndsWhereAnotherErrorTookTheRefusalsPlace(t *testing.T) {
	t.Parallel()
	seed, user := testnats.User(t)
	url := testnats.StartNkeyDenied(t, user, apiGet+"LOG")
	rig := rigOn(t, testnats.Connect(t, url))
	rig.publish(t, 1)
	conn := slowConnection(t, url, seed)
	r := openReader(t, sharedRig(t, conn, rig), 1, WithDial(bus.DialWith(url, testnats.SeedOption(t, seed))))
	answered := make(chan error, 1)
	go func() {
		_, err := r.Get(testwait.Context(t), 1)
		answered <- err
	}()
	awaitRefusal(t, conn, apiGet+"LOG")
	takeTheRefusalsPlace(t, rig.conn, conn)
	stillOpen(t, "the refused read", answered)
	if err := testwait.Receive(t, "the refused read", answered); !errors.Is(err, bus.ErrPublishDenied) {
		t.Fatalf("the refused read ended with %v, want the refusal of its repeat on a connection of its own", err)
	}
}

// TestLiveARefusedPullEndsTheReadingWhereAnotherErrorTookTheRefusalsPlace has the server refuse a reader's
// pull, and lets a slow consumer's error take the refusal's place as the connection's last error before
// the pull's missing heartbeat ends it. The reading ends at that first pull, with the refusal of the probe
// that the reader sends on a connection of its own. It catches a reader that takes its pull's refusal from
// the connection's last error, which by then holds another error, and so starts again.
func TestLiveARefusedPullEndsTheReadingWhereAnotherErrorTookTheRefusalsPlace(t *testing.T) {
	t.Parallel()
	seed, user := testnats.User(t)
	url := testnats.StartNkeyDenied(t, user, apiPull+">")
	rig := rigOn(t, testnats.Connect(t, url))
	rig.publish(t, 1)
	conn := slowConnection(t, url, seed)
	var restarts atomic.Int32
	r := openReader(t, sharedRig(t, conn, rig), 1, WithDial(bus.DialWith(url, testnats.SeedOption(t, seed))), WithNotes(func(n unanswered.Note) {
		if n.Kind == unanswered.Restarted {
			restarts.Add(1)
		}
	}))
	pull := apiPull + "LOG." + r.consumer
	answered := make(chan error, 1)
	go func() {
		_, err := r.Next(testwait.Context(t))
		answered <- err
	}()
	awaitRefusal(t, conn, pull)
	takeTheRefusalsPlace(t, rig.conn, conn)
	stillOpen(t, "the refused pull", answered)
	if err := testwait.Receive(t, "the end of the reading", answered); !errors.Is(err, bus.ErrPublishDenied) || restarts.Load() != 0 {
		t.Fatalf("the reading ended with %v after %d new starts, want the refusal of the probe of its first pull", err, restarts.Load())
	}
}

// TestLiveARefusedSubscriptionOfAFetchEndsTheReadingAtItsProbe grants a reader's user the subscriptions
// of request replies alone (_INBOX.*.*), which admit each request of Open and refuse the reply subscription
// of a JetStream fetch (an inbox of two tokens). The reading ends at its first pull, with the refusal of the
// probe that the reader sends on a connection of its own, and starts no new consumer. It catches a probe
// whose reply subject the grant faces otherwise than a fetch's, which the grant admits, so the reader makes
// new consumers until its caller ends.
func TestLiveARefusedSubscriptionOfAFetchEndsTheReadingAtItsProbe(t *testing.T) {
	t.Parallel()
	seed, user := testnats.User(t)
	_, url := testnats.StartNkeyUsers(t, testnats.NkeyUser{Public: user, Permissions: `{ subscribe: { allow: ["_INBOX.*.*"] } }`})
	rig := rigOn(t, testnats.Connect(t, url, testnats.SeedOption(t, seed)))
	rig.publish(t, 1)
	var restarts atomic.Int32
	r := openReader(t, rig, 1, WithDial(bus.DialWith(url, testnats.SeedOption(t, seed))), WithNotes(func(n unanswered.Note) {
		if n.Kind == unanswered.Restarted {
			restarts.Add(1)
		}
	}))
	ctx, cancel := context.WithTimeout(testwait.Context(t), goesOnWithin)
	defer cancel()
	_, err := r.Next(ctx)
	if !errors.Is(err, nats.ErrPermissionViolation) || !strings.Contains(err.Error(), "Subscription to") || restarts.Load() != 0 {
		t.Fatalf("the reading ended with %v after %d new starts, want the probe's refusal of its reply subscription at its first pull", err, restarts.Load())
	}
}

// TestLiveAnotherSubscribersOrSendersRefusalEndsNoPermittedReadOrPull has the server refuse, while a
// reader's permitted read or pull goes unanswered, a subscription of another subscriber under the reader's
// inbox prefix, or another sender's read of another log, on the reader's connection, which other senders
// share. Neither refusal is the reader's own, so the read and the pull read on and get message 1. It
// catches a reader that takes a refusal of a subscription under its inbox prefix, or of a subject that
// begins with its own, for its own, and so ends a reading on a right that it holds.
func TestLiveAnotherSubscribersOrSendersRefusalEndsNoPermittedReadOrPull(t *testing.T) {
	t.Parallel()
	for _, refusal := range []struct {
		name    string
		cause   func(*nats.Conn) error
		refused func(error) bool
	}{
		{"sibling inbox", func(conn *nats.Conn) error {
			_, err := conn.SubscribeSync(siblingInbox)
			return err
		}, func(last error) bool {
			return errors.Is(last, nats.ErrPermissionViolation) && strings.Contains(last.Error(), `Subscription to "`+siblingInbox+`"`)
		}},
		{"another log's read", func(conn *nats.Conn) error {
			return conn.Publish(otherLogRead, []byte(`{"seq":1}`))
		}, func(last error) bool {
			refused, ok := bus.RefusedPublishSubject(last)
			return ok && refused == otherLogRead
		}},
	} {
		for _, pull := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/pull=%t", refusal.name, pull), func(t *testing.T) {
				t.Parallel()
				seed, user := testnats.User(t)
				_, url := testnats.StartNkeyUsers(t, testnats.NkeyUser{Public: user, Permissions: fmt.Sprintf("{ publish: { deny: [%q] }, subscribe: { deny: [%q] } }", otherLogRead, siblingInbox)})
				setup, err := nats.Connect(url, testnats.SeedOption(t, seed))
				if err != nil {
					t.Fatal(err)
				}
				rig := rigOn(t, setup)
				rig.publish(t, 1)
				proxy := testnats.StartProxy(t, url)
				conn, err := nats.Connect(proxy.URL(), testnats.SeedOption(t, seed))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(conn.Close)
				r := openReader(t, sharedRig(t, conn, rig), 1, WithDial(bus.DialWith(url, testnats.SeedOption(t, seed))))
				subject, contains := apiGet+"LOG", `{"seq":1}`
				if pull {
					subject, contains = apiPull+"LOG."+r.consumer, ""
				}
				held := proxy.Withhold(subject, contains)
				answered := make(chan nextAnswer, 1)
				go func() {
					var m route.Message
					var err error
					if pull {
						m, err = r.Next(testwait.Context(t))
					} else {
						m, err = r.Get(testwait.Context(t), 1)
					}
					answered <- nextAnswer{seq: m.Seq, err: err}
				}()
				testwait.Receive(t, "the proxy to hold the reader's request", held.Held())
				if err := refusal.cause(conn); err != nil {
					t.Fatal(err)
				}
				testwait.Until(t, "the client to parse the server's refusal of "+refusal.name, func() (error, bool) {
					last := conn.LastError()
					return last, last != nil && refusal.refused(last)
				})
				stillOpen(t, "the permitted request", answered)
				held.Drop()
				if got := testwait.Receive(t, "the permitted request's answer", answered); got.err != nil || got.seq != 1 {
					t.Fatalf("the permitted request answered message %d, %v after the refusal of %s, want message 1", got.seq, got.err, refusal.name)
				}
			})
		}
	}
}
