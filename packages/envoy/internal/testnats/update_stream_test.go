//go:build unix

package testnats

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

// droppedUpdates sends no update of a stream at all and answers each with err, the error the row
// chooses for an update that draws no answer: in nats.go v1.55.0 js.UpdateStream draws
// context.DeadlineExceeded then, since it waits for the answer under a context (getJSContextOpts,
// jsm.go:1836-1838), and nats.go's ErrTimeout is what a request made without a context draws.
// Every other request is js's own.
type droppedUpdates struct {
	natsgo.JetStreamContext
	err   error
	sends int
}

func (d *droppedUpdates) UpdateStream(*natsgo.StreamConfig, ...natsgo.JSOpt) (*natsgo.StreamInfo, error) {
	d.sends++
	return nil, d.err
}

// givingUpAt is a deadlineRecorder of t whose shared waits give up at end: its deadline is end and
// the margin the shared wait leaves before a deadline, read from testwait.GiveUpAt, so this file
// keeps no copy of that margin.
func givingUpAt(t testing.TB, end time.Time) deadlineRecorder {
	lessMargin, _ := testwait.GiveUpAt(deadlineRecorder{deadline: end})
	return deadlineRecorder{fatalRecorder: &fatalRecorder{TB: t}, deadline: end.Add(end.Sub(lessMargin))}
}

// againstGiveUp is where failedAt, the moment a recorder's Fatalf was called, falls against
// giveUp, that recorder's give-up read back from it (testwait.GiveUpAt), as a failure names it:
// "<span> before its give-up" or "<span> past its give-up".
func againstGiveUp(failedAt, giveUp time.Time) string {
	if failedAt.Before(giveUp) {
		return giveUp.Sub(failedAt).Round(time.Millisecond).String() + " before its give-up"
	}
	return failedAt.Sub(giveUp).Round(time.Millisecond).String() + " past its give-up"
}

// heldUp is how long before its call TestAnUpdateThatNeverLandsFailsAtTheTestsDeadlineNamingTheStreamAndTheSetting
// counts its recorder's wait from, as a machine that holds the test goroutine between making the
// recorder and the call does. The row reads the give-up it checks from the recorder
// (testwait.GiveUpAt), the moment UpdateStream's wait reads, so the hold moves nothing it checks; a
// row that measured the wait from a clock read of its own at the call would find UpdateStream
// giving up a second early.
const heldUp = time.Second

// An update that never lands fails the test once the shared wait gives up (the test's deadline
// less testwait's margin), and not before, naming the stream and the setting no read held. The row
// checks the moment UpdateStream failed its recorder against that give-up as the recorder names
// it, and the recorder counts the wait from heldUp before the call.
func TestAnUpdateThatNeverLandsFailsAtTheTestsDeadlineNamingTheStreamAndTheSetting(t *testing.T) {
	t.Parallel()
	const stream, waited = "NEVER", 2 * time.Second
	conn := Connect(t, URL(t))
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.AddStream(&natsgo.StreamConfig{Name: stream, Subjects: []string{"never.>"}})
	if err != nil {
		t.Fatalf("add stream: %v", err)
	}
	config := info.Config
	config.MaxAge = time.Hour
	dropped := &droppedUpdates{JetStreamContext: js, err: natsgo.ErrTimeout}
	recorder := givingUpAt(t, time.Now().Add(-heldUp).Add(waited))
	giveUp, _ := testwait.GiveUpAt(recorder)
	done := make(chan struct{})
	go func() {
		defer close(done)
		UpdateStream(recorder, dropped, config)
	}()
	select {
	case <-done:
	case <-time.After(time.Until(giveUp) + time.Minute):
		t.Fatalf("UpdateStream did not give up on an update that never lands within a minute of its give-up")
	}
	for _, want := range []string{"stream " + stream, "max_age: sent 1h0m0s, the stream holds 0s"} {
		if !strings.Contains(recorder.message, want) {
			t.Fatalf("UpdateStream failed with %q, want it to name %q", recorder.message, want)
		}
	}
	if recorder.failedAt.Before(giveUp) {
		t.Fatalf("UpdateStream gave up on an update that never lands %s", againstGiveUp(recorder.failedAt, giveUp))
	}
	if dropped.sends != 1 {
		t.Fatalf("the update that never lands sent %d updates, want one", dropped.sends)
	}
}

// An unanswered read must stop at the caller's give-up, so the shared wait can fail naming the
// stream and its last read. The guard releases a stuck read: a read detached from the caller's
// context must fail this row rather than hang the suite.
func TestAnUnansweredReadFailsAtGiveUpNamingTheStream(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		answerFirst bool
		want        string
	}{
		{name: "before update", want: "before its update is sent"},
		{name: "after update", answerFirst: true, want: "no read of the stream was answered"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				const stream = "NEVER_ANSWERED"
				recorder := givingUpAt(t, time.Now().Add(4*time.Second))
				giveUp, _ := testwait.GiveUpAt(recorder)
				read := &neverAnsweredStream{release: make(chan struct{}), answerFirst: tc.answerFirst}
				done := make(chan struct{})
				go func() {
					defer close(done)
					UpdateStream(recorder, read, natsgo.StreamConfig{Name: stream, MaxAge: time.Hour})
				}()
				select {
				case <-done:
					close(read.release)
				case <-time.After(time.Until(giveUp) + time.Second):
					close(read.release)
					<-done
					t.Fatalf("the unanswered read of stream %s was still running a second after its give-up", stream)
				}
				if read.reads == 0 || read.stream != stream {
					t.Fatalf("reads of stream %s: count %d, last name %q", stream, read.reads, read.stream)
				}
				if recorder.failedAt.Before(giveUp) || recorder.failedAt.After(giveUp.Add(10*time.Millisecond)) {
					t.Fatalf("the unanswered read of stream %s failed %s", stream, againstGiveUp(recorder.failedAt, giveUp))
				}
				for _, want := range []string{"stream " + stream, tc.want, "context deadline exceeded"} {
					if !strings.Contains(recorder.message, want) {
						t.Fatalf("the unanswered read failed with %q, want it to name %q", recorder.message, want)
					}
				}
			})
		})
	}
}

// neverAnsweredStream leaves every read unanswered, except an optional initial read of the old
// configuration. Its update never answers, so only a later read could show that it landed.
type neverAnsweredStream struct {
	natsgo.JetStreamContext
	release     chan struct{}
	stream      string
	reads       int
	answerFirst bool
}

func (s *neverAnsweredStream) UpdateStream(*natsgo.StreamConfig, ...natsgo.JSOpt) (*natsgo.StreamInfo, error) {
	return nil, natsgo.ErrTimeout
}

func (s *neverAnsweredStream) StreamInfo(stream string, opts ...natsgo.JSOpt) (*natsgo.StreamInfo, error) {
	s.stream = stream
	s.reads++
	if s.answerFirst && s.reads == 1 {
		return &natsgo.StreamInfo{Config: natsgo.StreamConfig{Name: stream}}, nil
	}
	for _, opt := range opts {
		if ctx, ok := opt.(natsgo.ContextOpt); ok {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-s.release:
				return nil, natsgo.ErrTimeout
			}
		}
	}
	panic("a stream read without a context")
}

// A read whose answer comes only after jetStreamWait, as a loaded member's can, is answered once
// the run's wait has grown past that time: a lost read doubles the wait with no cap of its own, and
// only the caller's context ends the run. The row runs in a testing/synctest bubble
// (testwait.Bubble) on the bubble's clock, so its hour of context costs no real time.
func TestReadAgainWaitsOutAnAnswerSlowerThanJetStreamWait(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		const answerTakes = jetStreamWait + time.Second
		ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
		defer cancel()
		sends := 0
		value, err := ReadAgain(ctx, NewReadLimit(), func(ctx context.Context) (string, error) {
			sends++
			answer := time.NewTimer(answerTakes)
			defer answer.Stop()
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-answer.C:
				return "answered", nil
			}
		})
		if err != nil || value != "answered" {
			t.Fatalf("ReadAgain of a read answered %s after its send returned %q, %v after %d sends, want its answer", answerTakes, value, err, sends)
		}
	})
}

// The leader-unknown 503 comes back at once, so a burst of them waits for nothing, and the wait of
// the read after them must be no longer than the reads before it showed the server needs: here
// firstUpdateReadWait, since none of them waited at all. UpdateStream's read-back meets such a burst
// while the stream's group elects a leader, and the read sent into that moment can go unanswered.
// A wait the burst doubled thirty times would hold that read for years of the bubble's clock, past
// the shared wait's give-up. The row runs UpdateStream in a testing/synctest bubble
// (testwait.Bubble) on a fake of js (electingStream) and joins it however the row ends.
func TestAReadAfterABurstOf503sWaitsNoLongerThanTheReadsBeforeIt(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		stored := natsgo.StreamConfig{Name: "ELECTING", Subjects: []string{"electing.>"}}
		updated := stored
		updated.MaxAge = time.Hour
		electing := &electingStream{stored: stored, updated: updated, burst: 30}
		recorder := &fatalRecorder{TB: t}
		var info *natsgo.StreamInfo
		returned := make(chan struct{})
		go func() {
			defer close(returned)
			info = UpdateStream(recorder, electing, updated)
		}()
		testwait.Receive(t, "UpdateStream of stream ELECTING to find the update after the burst of 503s", returned)
		if recorder.message != "" || info == nil || info.Config.MaxAge != time.Hour {
			t.Fatalf("UpdateStream failed with %q and returned %+v, want the update found with age 1h0m0s", recorder.message, info)
		}
		if electing.unanswered > firstUpdateReadWait {
			t.Fatalf("the read after %d 503s that came at once waited %s for its answer, want no more than firstUpdateReadWait %s: no read before it waited", electing.burst, electing.unanswered, firstUpdateReadWait)
		}
	})
}

// electingStream is a stream whose group elects a leader just after an update: it answers the
// first read with stored, so UpdateStream sends the update and reads it back, and drops the
// update's answer, as one applied while the group has no leader gets none. It answers the next
// burst reads with the leader-unknown 503 at once, leaves the read after them unanswered until its
// wait ends, recording how long it waited, and answers every later read with updated. Only
// UpdateStream's goroutine reads, so the row reads the record only once it has joined UpdateStream.
type electingStream struct {
	natsgo.JetStreamContext
	stored, updated natsgo.StreamConfig
	burst, reads    int
	unanswered      time.Duration
}

func (e *electingStream) UpdateStream(*natsgo.StreamConfig, ...natsgo.JSOpt) (*natsgo.StreamInfo, error) {
	return nil, natsgo.ErrTimeout
}

func (e *electingStream) StreamInfo(_ string, opts ...natsgo.JSOpt) (*natsgo.StreamInfo, error) {
	e.reads++
	switch {
	case e.reads == 1:
		return &natsgo.StreamInfo{Config: e.stored}, nil
	case e.reads <= 1+e.burst:
		return nil, &natsgo.APIError{Code: http.StatusServiceUnavailable, ErrorCode: 10008}
	case e.reads == 2+e.burst:
		began := time.Now()
		err := readWaitEnds(opts)
		e.unanswered = time.Since(began)
		return nil, err
	}
	return &natsgo.StreamInfo{Config: e.updated}, nil
}

// readWaitEnds blocks until the context a read's options give ends, as a read nats-server leaves
// unanswered does, and returns the context's error, as nats.go does then.
func readWaitEnds(opts []natsgo.JSOpt) error {
	for _, opt := range opts {
		if opt, ok := opt.(natsgo.ContextOpt); ok {
			<-opt.Done()
			return opt.Err()
		}
	}
	panic("a read with no context")
}

// A caller that only reads again, as ReadAgain's do, has nothing else to do in its window, so its
// sends wait the run's whole wait however little of the window is left, and an answer slower than
// half of what is left is still found: here every send is answered part way through a short window,
// as consumernames' read loop takes (protocolWindow). Sends cut at half the window left, as
// ReadWithin's are, find no answer in it. The row runs in a testing/synctest bubble
// (testwait.Bubble), so its window costs no real time.
func TestReadAgainWaitsItsWholeWaitInAShortWindow(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		const window, answerTakes = 8 * time.Second, 3 * time.Second
		ctx, cancel := context.WithTimeout(context.Background(), window)
		defer cancel()
		sends := 0
		value, err := ReadAgain(ctx, NewReadLimit(), func(ctx context.Context) (string, error) {
			sends++
			answer := time.NewTimer(answerTakes)
			defer answer.Stop()
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-answer.C:
				return "answered", nil
			}
		})
		if err != nil || value != "answered" {
			t.Fatalf("ReadAgain in a %s window, of a read answered %s after each send, returned %q, %v after %d sends, want its answer", window, answerTakes, value, err, sends)
		}
	})
}

// A caller that only reads again (ReadAgain) must still send again inside a fixed window after its
// grown wait passes what the window has left, or one send run past the window's end leaves no room
// for the retry that finds the answer. A lost read doubles the wait with no cap of its own, so in a
// fixed window the wait soon outgrows the remainder; a send bounded to leave the window at least half
// its remaining time (never under readAgainFloor, since this caller waits for an answer) sends again
// and finds the answer, an unbounded one does not. Here every send started before the election ends
// goes unanswered and every later send is answered at once, and a 30 s window holds that answer. The
// row runs in a testing/synctest bubble (testwait.Bubble), so its window costs no real time.
func TestReadAgainSendsAgainAfterItsWaitPassesTheWindowsRemainder(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		const window, electionEnds = 30 * time.Second, 20 * time.Second
		ctx, cancel := context.WithTimeout(context.Background(), window)
		defer cancel()
		start := time.Now()
		sends := 0
		value, err := ReadAgain(ctx, NewReadLimit(), func(ctx context.Context) (string, error) {
			sends++
			if time.Since(start) >= electionEnds {
				return "answered", nil
			}
			<-ctx.Done()
			return "", ctx.Err()
		})
		if err != nil || value != "answered" {
			t.Fatalf("ReadAgain in a %s window, of a read unanswered until %s then answered at once, returned %q, %v after %d sends, want its answer: a send must leave the window room to send again past %s", window, electionEnds, value, err, sends, electionEnds)
		}
	})
}

// A read that goes unanswered returns while at least half of its caller's window is left, however
// long the reads before it waited, so a caller with other work in the window, as internal/bus's
// drained has its fetches, does that work rather than wait out the window on one read. Seven reads
// in a row go unanswered, each at its whole wait, between fetches of a second each, and the eighth is
// answered: the doubling waits would hold the seventh past the window's end. The row runs in a
// testing/synctest bubble (testwait.Bubble), so its minute of window costs no real time.
func TestALostReadLeavesHalfItsWindow(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		const window, fetch, lost = time.Minute, time.Second, 7
		ctx, cancel := context.WithTimeout(context.Background(), window)
		defer cancel()
		deadline, _ := ctx.Deadline()
		reads := NewReadLimit()
		sends := 0
		for time.Now().Before(deadline) {
			sent := time.Now()
			value, err := ReadWithin(ctx, reads, func(ctx context.Context) (string, error) {
				sends++
				if sends > lost {
					return "answered", nil
				}
				<-ctx.Done()
				return "", ctx.Err()
			})
			if err == nil {
				if value != "answered" {
					t.Fatalf("read %d answered %q, want \"answered\"", sends, value)
				}
				return
			}
			if half := sent.Add(deadline.Sub(sent) / 2); time.Now().After(half) {
				t.Fatalf("lost read %d, sent with %s of the window left, returned %s after it was sent, want within half of that, %s", sends, deadline.Sub(sent), time.Since(sent), deadline.Sub(sent)/2)
			}
			synctest.Sleep(fetch)
		}
		t.Fatalf("no read was answered within the %s window: %d sends", window, sends)
	})
}
