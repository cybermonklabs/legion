//go:build natslive

package logread

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/unanswered"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const (
	clientsLimit = 200 * time.Millisecond
	goesOnWithin = 10 * time.Second

	apiDelete = "$JS.API.CONSUMER.DELETE."
	apiCreate = "$JS.API.CONSUMER.CREATE."
	apiPull   = "$JS.API.CONSUMER.MSG.NEXT."
	apiGet    = "$JS.API.STREAM.MSG.GET."
)

func newOneServerRig(t testing.TB) liveRig {
	t.Helper()
	_, url := testnats.Start(t)
	return rigOn(t, testnats.Connect(t, url))
}

func rigOn(t testing.TB, conn *nats.Conn) liveRig {
	t.Helper()
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	cfg := requiredSettings()
	cfg.Name, cfg.Subjects, cfg.Storage, cfg.DenyDelete = "LOG", []string{"notifications.>"}, jetstream.FileStorage, false
	cfg.Metadata = map[string]string{bus.StreamIDMetadataKey: "log-identity"}
	stream, err := js.CreateStream(testwait.Context(t), cfg)
	if err != nil {
		t.Fatal(err)
	}
	return liveRig{js: js, conn: conn, stream: stream}
}

func (rig *liveRig) takeRequests(t testing.TB, take func(target string, req *nats.Msg) bool) {
	t.Helper()
	const prefix = "standin.API"
	sub, err := rig.conn.Subscribe(prefix+".>", func(req *nats.Msg) {
		target := "$JS.API" + strings.TrimPrefix(req.Subject, prefix)
		if !take(target, req) {
			_ = rig.conn.PublishRequest(target, req.Reply, req.Data)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := rig.conn.Flush(); err != nil {
		t.Fatal(err)
	}
	if rig.js, err = jetstream.NewWithAPIPrefix(rig.conn, prefix, jetstream.WithDefaultTimeout(clientsLimit)); err != nil {
		t.Fatal(err)
	}
}

func (rig *liveRig) crossFirst(t testing.TB, asked, other, body string) {
	t.Helper()
	var taken atomic.Bool
	rig.takeRequests(t, func(target string, req *nats.Msg) bool {
		if !strings.HasPrefix(target, asked) || !taken.CompareAndSwap(false, true) {
			return false
		}
		reply, err := rig.conn.Request(other, []byte(body), goesOnWithin)
		if err != nil {
			t.Error(err)
			return true
		}
		_ = req.Respond(reply.Data)
		return true
	})
}

func endPull(req *nats.Msg, status, description string) {
	end := nats.NewMsg(req.Reply)
	end.Header.Set("Status", status)
	end.Header.Set("Description", description)
	_ = req.RespondMsg(end)
}

type nextAnswer struct {
	seq uint64
	err error
}

func nextUnderALongDeadline(t testing.TB, r *Reader) nextAnswer {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	t.Cleanup(cancel)
	answered := make(chan nextAnswer, 1)
	go func() {
		m, err := r.Next(ctx)
		answered <- nextAnswer{m.Seq, err}
	}()
	select {
	case got := <-answered:
		return got
	case <-time.After(goesOnWithin):
		t.Fatalf("Next stands still %s after a request that nobody answers, with a client's limit of %s", goesOnWithin, clientsLimit)
		return nextAnswer{}
	}
}

func TestLiveNextGoesOnWhereNobodyAnswersARequest(t *testing.T) {
	for _, c := range []struct {
		request string
		times   int32
	}{{apiDelete, 1 << 30}, {apiCreate, 2}, {apiGet, 2}, {apiPull, 1}} {
		t.Run(strings.Trim(strings.TrimPrefix(c.request, "$JS.API."), "."), func(t *testing.T) {
			rig := newOneServerRig(t)
			var armed atomic.Bool
			var ended atomic.Bool
			var silent atomic.Int32
			rig.takeRequests(t, func(target string, req *nats.Msg) bool {
				switch {
				case !armed.Load():
					return false
				case strings.HasPrefix(target, c.request) && silent.Load() < c.times:
					silent.Add(1)
					return true
				case strings.HasPrefix(target, apiPull) && c.request != apiPull && ended.CompareAndSwap(false, true):
					endPull(req, "409", "Leadership Change")
					return true
				}
				return false
			})
			notes := map[unanswered.Kind]int{}
			r := openReader(t, rig, 1, WithNotes(func(n unanswered.Note) { notes[n.Kind]++ }))
			t.Cleanup(func() { armed.Store(false) })
			if _, err := rig.conn.Request("notifications.envoy.brokerwake.session", []byte("body"), goesOnWithin); err != nil {
				t.Fatal(err)
			}
			armed.Store(true)
			if got := nextUnderALongDeadline(t, r); got.err != nil || got.seq != 1 {
				t.Fatalf("the message after an unanswered request: %+v", got)
			}
			if silent.Load() == 0 {
				t.Fatal("the reader never sent the request that the test leaves without an answer")
			}
			limits := map[string]int{apiCreate: 2, apiGet: 2}[c.request]
			if notes[unanswered.Waited] == 0 || notes[unanswered.Limit] != limits || notes[unanswered.Restarted] != 1 || notes[unanswered.Unknown] != 0 {
				t.Fatalf("the reader's notes: %v, want a wait, %d limits and one new start", notes, limits)
			}
		})
	}
}

func TestLiveNextGoesOnAfterAPullThatTheServerEnds(t *testing.T) {
	for _, end := range []struct {
		status, description string
		unknown             int
	}{
		{"409", "Server Shutdown", 0}, {"409", "Batch Completed", 0}, {"409", "Something New", 1}, {"400", "Bad Request", 1}, {"412", "Unknown", 1},
	} {
		t.Run(end.description, func(t *testing.T) {
			rig := newOneServerRig(t)
			var ended atomic.Bool
			rig.takeRequests(t, func(target string, req *nats.Msg) bool {
				if !strings.HasPrefix(target, apiPull) || !ended.CompareAndSwap(false, true) {
					return false
				}
				endPull(req, end.status, end.description)
				return true
			})
			notes := map[unanswered.Kind]int{}
			r := openReader(t, rig, 1, WithNotes(func(n unanswered.Note) { notes[n.Kind]++ }))
			rig.publish(t, 1)
			if got := nextUnderALongDeadline(t, r); got.err != nil || got.seq != 1 || !ended.Load() {
				t.Fatalf("the message after a pull that ended with %q: %+v", end.description, got)
			}
			if notes[unanswered.Unknown] != end.unknown || notes[unanswered.Restarted] != 1 || notes[unanswered.Waited] != 1 {
				t.Fatalf("the reader's notes after %q: %v, want %d unknown errors, a new start and a wait", end.description, notes, end.unknown)
			}
		})
	}
}

func TestLiveAMissingRightEndsTheReading(t *testing.T) {
	for _, denied := range []string{apiCreate, apiPull, apiGet} {
		t.Run(strings.Trim(strings.TrimPrefix(denied, "$JS.API."), "."), func(t *testing.T) {
			seed, user := testnats.User(t)
			deny := denied + ">"
			if denied == apiGet {
				deny = denied + "LOG"
			}
			url := testnats.StartNkeyDenied(t, user, deny)
			rig := rigOn(t, testnats.Connect(t, url))
			if _, err := rig.conn.Request("notifications.envoy.brokerwake.session", []byte("body"), goesOnWithin); err != nil {
				t.Fatal(err)
			}
			conn, err := nats.Connect(url, testnats.SeedOption(t, seed))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(conn.Close)
			js, err := jetstream.New(conn, jetstream.WithDefaultTimeout(clientsLimit))
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
			t.Cleanup(cancel)
			ended := make(chan error, 1)
			go func() {
				r, err := Open(ctx, js, "LOG", 1)
				if err == nil {
					_, err = r.Next(ctx)
				}
				ended <- err
			}()
			select {
			case err := <-ended:
				if !errors.Is(err, nats.ErrPermissionViolation) {
					t.Fatalf("a reading without the right to publish to %s: %v, want the missing right", deny, err)
				}
			case <-time.After(goesOnWithin):
				t.Fatalf("a reading without the right to publish to %s goes on for %s", deny, goesOnWithin)
			}
		})
	}
}

func TestLiveAGoneLogAndAClosedConnectionEndTheReading(t *testing.T) {
	for name, c := range map[string]struct {
		end  func(liveRig) error
		want error
	}{
		"log gone":          {func(rig liveRig) error { return rig.js.DeleteStream(testwait.Context(t), "LOG") }, jetstream.ErrStreamNotFound},
		"connection closed": {func(rig liveRig) error { rig.conn.Close(); return nil }, nats.ErrConnectionClosed},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newOneServerRig(t)
			r, err := Open(testwait.Context(t), rig.js, "LOG", 1)
			if err != nil {
				t.Fatal(err)
			}
			if err := c.end(rig); err != nil {
				t.Fatal(err)
			}
			if got := nextUnderALongDeadline(t, r); !errors.Is(got.err, c.want) {
				t.Fatalf("the reading ended with %v, want %v", got.err, c.want)
			}
		})
	}
}

func TestLiveACallerAndACloseEndAWait(t *testing.T) {
	rig := newOneServerRig(t)
	var silent atomic.Bool
	asked := make(chan struct{}, 1024)
	rig.takeRequests(t, func(target string, req *nats.Msg) bool {
		switch {
		case !silent.Load():
			return false
		case strings.HasPrefix(target, apiPull):
			endPull(req, "409", "Leadership Change")
		case strings.HasPrefix(target, apiCreate):
			asked <- struct{}{}
		}
		return true
	})
	r, err := Open(testwait.Context(t), rig.js, "LOG", 1)
	if err != nil {
		t.Fatal(err)
	}
	silent.Store(true)
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	ended := make(chan error, 1)
	next := func(ctx context.Context) { _, err := r.Next(ctx); ended <- err }
	go next(ctx)
	for range 3 {
		testwait.Receive(t, "another try of the unanswered request", asked)
	}
	cancel()
	if err := testwait.Receive(t, "Next to end with its caller", ended); !errors.Is(err, context.Canceled) {
		t.Fatalf("Next ended with %v, want its caller's end", err)
	}
	again, stop := context.WithTimeout(context.Background(), time.Hour)
	defer stop()
	go next(again)
	for range 3 {
		testwait.Receive(t, "another try of the unanswered request", asked)
	}
	_ = r.Close()
	if err := testwait.Receive(t, "Next to end at Close", ended); !errors.Is(err, ErrClosed) {
		t.Fatalf("Next ended with %v, want %v", err, ErrClosed)
	}
}

func TestLiveAStoredHeaderThatNobodyCanReadEndsTheReading(t *testing.T) {
	rig := newOneServerRig(t)
	rig.publish(t, 3)
	js := rig.js
	var asked atomic.Int32
	rig.takeRequests(t, func(target string, req *nats.Msg) bool {
		if !strings.HasPrefix(target, apiGet) {
			return false
		}
		asked.Add(1)
		_ = req.Respond(fmt.Appendf(nil, `{"message":{"subject":"notifications.test","seq":1,"hdrs":%q,"time":"2026-12-23T00:00:00Z"}}`, base64.StdEncoding.EncodeToString([]byte("no header"))))
		return true
	})
	r := openReader(t, rig, 1)
	server := rig
	server.js = js
	plantConsumerSkip(t, server, r, 3)
	if got := nextUnderALongDeadline(t, r); got.err == nil || errors.Is(got.err, context.DeadlineExceeded) || asked.Load() != 1 {
		t.Fatalf("a message whose stored header is unreadable: %+v after %d reads, want the reading's end after one", got, asked.Load())
	}
}
