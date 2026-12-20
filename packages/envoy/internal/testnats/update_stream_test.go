//go:build unix

package testnats

import (
	"context"
	"maps"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

// updateReturnBound is how long TestAnUpdateSentWhileTheStreamElectsItsLeaderIsFoundByARead lets
// UpdateStream take from its call while the stream's group has no leader: half of jetStreamWait.
// No member answers an update while the group has no leader, so a helper that waits for the
// update's answer, before its read-back or after it, takes jetStreamWait or more, and one that
// reads from its send returns at the first read of the copy left running that holds the update, a
// read cut at firstUpdateReadWait or at what that copy's answers set (ReadLimit); the bound
// sits far from both, and well below the fixed wait the row
// exists to exclude.
const updateReturnBound = jetStreamWait / 2

// An update sent while the stream's group has no leader is answered by no one, and UpdateStream
// must return from its read-back, within updateReturnBound, before the stopped members are
// recovered. The stream has three copies on a cluster of five, so the metadata group keeps its
// quorum, and applies the update, when two members stop. The row stops the stream's leader and
// one other copy, and goes on only once the copy left running answers a read naming no leader;
// when that copy took the leadership instead, it starts both again and chooses anew. It keeps the
// two stopped for twice jetStreamWait, past any helper that waits that wait out, so such a helper
// returns while the group still has no leader and fails the bound by name.
func TestAnUpdateSentWhileTheStreamElectsItsLeaderIsFoundByARead(t *testing.T) {
	t.Parallel()
	const stream = "ELECTING"
	cluster := StartCluster(t, 5)
	cluster.CreateStream(t, natsgo.StreamConfig{Name: stream, Subjects: []string{"electing.>"}, Replicas: 3, Storage: natsgo.FileStorage})
	held := HoldStreamWithoutLeader(t, cluster, stream, firstUpdateReadWait)

	config := held.Info.Config
	config.MaxAge = time.Hour
	recorder := &fatalRecorder{TB: t}
	js := cluster.MemberJetStream(t, held.Kept)
	var info *natsgo.StreamInfo
	var took time.Duration
	returned := make(chan struct{})
	began := time.Now()
	go func() {
		defer close(returned)
		info = UpdateStream(recorder, js, config)
		took = time.Since(began)
	}()
	returnedBeforeRecovery := false
	select {
	case <-returned:
		returnedBeforeRecovery = true
	case <-time.After(2 * jetStreamWait):
	}
	held.Restart(t)
	settled := AwaitStreamCopies(t, cluster.JetStream(t), stream, 3)
	if !returnedBeforeRecovery {
		select {
		case <-returned:
		case <-time.After(2 * time.Minute):
			t.Fatalf("UpdateStream did not return within 2m of the members' start again")
		}
		t.Fatalf("UpdateStream did not return within %s of its call while stream %s had no leader", 2*jetStreamWait, stream)
	}
	if recorder.message != "" || info == nil {
		t.Fatalf("the update sent while %s had no leader failed: %q", stream, recorder.message)
	}
	t.Logf("UpdateStream returned %s after its call, while stream %s had no leader", took.Round(time.Millisecond), stream)
	if took >= updateReturnBound {
		t.Fatalf("UpdateStream returned %s after its call while stream %s had no leader, want under %s: an update no member answers is read back from its send, not waited on for JetStream's fixed %s",
			took.Round(time.Millisecond), stream, updateReturnBound, jetStreamWait)
	}
	if info.Config.MaxAge != time.Hour {
		t.Fatalf("UpdateStream returned %s with age %s, want 1h0m0s", stream, info.Config.MaxAge)
	}
	if settled.Config.MaxAge != time.Hour {
		t.Fatalf("once it has a leader again, %s holds age %s, want 1h0m0s", stream, settled.Config.MaxAge)
	}
}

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

// deadlineRecorder is fatalRecorder with a test binary deadline of its own.
type deadlineRecorder struct {
	*fatalRecorder
	deadline time.Time
}

func (d deadlineRecorder) Deadline() (time.Time, bool) { return d.deadline, true }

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

// refusalWait is how long TestUpdateStreamReturnsTheAnswerAndFailsOnARefusal waits for its refusal:
// the server refuses an update of a stream that does not exist at once, before any read-back.
const refusalWait = 5 * time.Second

// A refused update fails the test at once with the server's answer, and an answered one returns
// that answer. The refusal's recorder has a deadline of refusalWait, so an UpdateStream that no
// longer fails on a refusal gives up on its read-back at that deadline and the row fails by name,
// not at go test's own timeout.
func TestUpdateStreamReturnsTheAnswerAndFailsOnARefusal(t *testing.T) {
	t.Parallel()
	conn := Connect(t, URL(t))
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.AddStream(&natsgo.StreamConfig{Name: "ANSWERED", Subjects: []string{"answered.>"}})
	if err != nil {
		t.Fatalf("add stream: %v", err)
	}
	config := info.Config
	config.MaxAge = time.Hour
	if got := UpdateStream(t, js, config); got.Config.MaxAge != time.Hour {
		t.Fatalf("UpdateStream returned age %s, want 1h0m0s", got.Config.MaxAge)
	}

	missing := config
	missing.Name = "MISSING"
	missing.Subjects = []string{"missing.>"}
	recorder := givingUpAt(t, time.Now().Add(refusalWait))
	giveUp, _ := testwait.GiveUpAt(recorder)
	done := make(chan struct{})
	go func() {
		defer close(done)
		UpdateStream(recorder, js, missing)
	}()
	<-done
	if !strings.Contains(recorder.message, "refused the update of stream MISSING") || !strings.Contains(recorder.message, "stream not found") {
		t.Fatalf("an update of a stream that does not exist failed with %q, want the server's refusal", recorder.message)
	}
	if !recorder.failedAt.Before(giveUp) {
		t.Fatalf("an update of a stream that does not exist failed with the server's refusal %s, want it before", againstGiveUp(recorder.failedAt, giveUp))
	}
}

// firstUpdateAnswered answers the first update of a stream with first, sending nothing; every later
// update, and every other request, is js's own.
type firstUpdateAnswered struct {
	natsgo.JetStreamContext
	first *natsgo.APIError
	sends atomic.Int32
}

func (f *firstUpdateAnswered) UpdateStream(cfg *natsgo.StreamConfig, opts ...natsgo.JSOpt) (*natsgo.StreamInfo, error) {
	if f.sends.Add(1) == 1 {
		return nil, f.first
	}
	return f.JetStreamContext.UpdateStream(cfg, opts...)
}

// leaderlessAnswer is the 503 a member answers while it knows no leader of the metadata group
// (JSClusterNotAvailErr), and insufficientResources a 503 that is a refusal (JSInsufficientResourcesErr),
// as nats-server v2.15.1 writes them.
var (
	leaderlessAnswer      = natsgo.APIError{Code: http.StatusServiceUnavailable, ErrorCode: 10008, Description: "JetStream system temporarily unavailable"}
	insufficientResources = natsgo.APIError{Code: http.StatusServiceUnavailable, ErrorCode: 10023, Description: "insufficient resources"}
)

// resentWait is how long TestAnUpdateAnsweredWithA503IsSentAgainAndLands gives UpdateStream before
// its recorder's give-up: a helper that took the 503 as a refusal fails at once, and one that never
// sent the update again gives up on its read-back here, so the row fails by name either way.
const resentWait = 10 * time.Second

// An update answered with a 503, which no member applied, is sent again, one read wait later, and
// lands; every other refusal still fails at once (TestUpdateStreamReturnsTheAnswerAndFailsOnARefusal).
func TestAnUpdateAnsweredWithA503IsSentAgainAndLands(t *testing.T) {
	t.Parallel()
	conn := Connect(t, URL(t))
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.AddStream(&natsgo.StreamConfig{Name: "LEADERLESS", Subjects: []string{"leaderless.>"}})
	if err != nil {
		t.Fatalf("add stream: %v", err)
	}
	config := info.Config
	config.MaxAge = time.Hour
	answer := leaderlessAnswer
	leaderless := &firstUpdateAnswered{JetStreamContext: js, first: &answer}
	recorder := givingUpAt(t, time.Now().Add(resentWait))
	var got *natsgo.StreamInfo
	done := make(chan struct{})
	go func() {
		defer close(done)
		got = UpdateStream(recorder, leaderless, config)
	}()
	<-done
	if recorder.message != "" || got == nil || got.Config.MaxAge != time.Hour {
		t.Fatalf("an update first answered with a 503 failed with %q and returned %+v, want it sent again and returned with age 1h0m0s", recorder.message, got)
	}
	if sends := leaderless.sends.Load(); sends != 2 {
		t.Fatalf("the update first answered with a 503 was sent %d times, want twice", sends)
	}
}

// An update answered with a 503 that is not the leaderless one, insufficient resources (10023), is
// a refusal: it fails the test at once with the server's answer, and is not sent again.
func TestAnUpdateAnsweredWithAnother503IsARefusal(t *testing.T) {
	t.Parallel()
	conn := Connect(t, URL(t))
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.AddStream(&natsgo.StreamConfig{Name: "INSUFFICIENT", Subjects: []string{"insufficient.>"}})
	if err != nil {
		t.Fatalf("add stream: %v", err)
	}
	config := info.Config
	config.MaxAge = time.Hour
	answer := insufficientResources
	refused := &firstUpdateAnswered{JetStreamContext: js, first: &answer}
	recorder := givingUpAt(t, time.Now().Add(refusalWait))
	giveUp, _ := testwait.GiveUpAt(recorder)
	done := make(chan struct{})
	go func() {
		defer close(done)
		UpdateStream(recorder, refused, config)
	}()
	<-done
	if !strings.Contains(recorder.message, "refused the update of stream INSUFFICIENT") || !strings.Contains(recorder.message, "insufficient resources") {
		t.Fatalf("an update answered 503 insufficient resources failed with %q, want the server's refusal", recorder.message)
	}
	if !recorder.failedAt.Before(giveUp) {
		t.Fatalf("an update answered 503 insufficient resources failed with the server's refusal %s, want it before", againstGiveUp(recorder.failedAt, giveUp))
	}
	if sends := refused.sends.Load(); sends != 1 {
		t.Fatalf("the refused update was sent %d times, want once", sends)
	}
}

// A read the server leaves unanswered, which waited its whole wait, doubles the next read's wait,
// with no cap of its own; a lost read that came back sooner, as the leader-unknown 503 does at once,
// grows it only to twice what that read waited, and never shrinks it; a read the server answers sets
// the next to three times that read's own time, never under firstUpdateReadWait.
func TestUpdateStreamsReadWaitDoublesAfterALostReadAndFollowsAnAnsweredOne(t *testing.T) {
	t.Parallel()
	limit := NewReadLimit()
	limit.lost(limit.limit)
	if limit.limit != 2*firstUpdateReadWait {
		t.Fatalf("after one read lost at its whole wait the next waits %s, want %s", limit.limit, 2*firstUpdateReadWait)
	}
	for range 10 {
		limit.lost(limit.limit)
	}
	if want := firstUpdateReadWait << 11; limit.limit != want {
		t.Fatalf("after eleven reads lost at their whole wait the next waits %s, want %s", limit.limit, want)
	}
	before := limit.limit
	for range 30 {
		limit.lost(0)
	}
	if limit.limit != before {
		t.Fatalf("after thirty 503s that came at once the next waits %s, want it unchanged at %s", limit.limit, before)
	}
	limit.lost(before)
	if want := 2 * before; limit.limit != want {
		t.Fatalf("after a read lost at its whole wait of %s the next waits %s, want %s", before, limit.limit, want)
	}
	limit.answered(100 * time.Millisecond)
	if limit.limit != firstUpdateReadWait {
		t.Fatalf("after a read answered in 100ms the next waits %s, want firstUpdateReadWait %s", limit.limit, firstUpdateReadWait)
	}
	limit.answered(time.Second)
	if limit.limit != 3*time.Second {
		t.Fatalf("after a read answered in 1s the next waits %s, want 3s", limit.limit)
	}
	limit.answered(jetStreamWait)
	if want := 3 * jetStreamWait; limit.limit != want {
		t.Fatalf("after a read answered in %s the next waits %s, want %s", jetStreamWait, limit.limit, want)
	}
	for _, lost := range []error{natsgo.ErrTimeout, context.DeadlineExceeded, &natsgo.APIError{Code: http.StatusServiceUnavailable, ErrorCode: 10008}} {
		if !readLost(lost) {
			t.Fatalf("readLost(%v) = false, want a read that came to nothing", lost)
		}
	}
	for _, answered := range []error{natsgo.ErrStreamNotFound, &insufficientResources} {
		if readLost(answered) {
			t.Fatalf("readLost(%v) = true, want an answer", answered)
		}
	}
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
			time.Sleep(fetch)
		}
		t.Fatalf("no read was answered within the %s window: %d sends", window, sends)
	})
}

// answerLost sends each update and drops its answer, as an update applied whose answer never came.
type answerLost struct{ natsgo.JetStreamContext }

func (a answerLost) UpdateStream(cfg *natsgo.StreamConfig, opts ...natsgo.JSOpt) (*natsgo.StreamInfo, error) {
	_, _ = a.JetStreamContext.UpdateStream(cfg, opts...)
	return nil, natsgo.ErrTimeout
}

// slowLinkWait is how long TestAReadBackOverALinkSlowerThanTheFirstReadWaitFindsTheUpdate gives
// UpdateStream before its recorder's give-up: a read-back whose wait never grows past the link's
// round trip reads nothing for that long and fails the row by name.
const slowLinkWait = 40 * time.Second

// Every round trip through the link takes 1.2 s, longer than UpdateStream's first read wait, and the
// update's answer is lost, so only a read-back whose wait grows past 1.2 s after its lost reads
// (ReadLimit) finds the update. A read-back that keeps firstUpdateReadWait cuts every read
// before its answer and gives up at slowLinkWait.
//
// The client connects before the link slows (SetLatency): the connect is the row's setup, and
// through the slow link its CONNECT reaches nats-server 1.2 s and the machine's delays after the
// server sends its INFO, against the server's 2 s auth timeout, so on a loaded machine the server
// can end the connect with "Authentication Timeout" before the row reads anything.
func TestAReadBackOverALinkSlowerThanTheFirstReadWaitFindsTheUpdate(t *testing.T) {
	t.Parallel()
	uri := URL(t)
	direct := Connect(t, uri)
	t.Cleanup(direct.Close)
	directJS, err := direct.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	info, err := directJS.AddStream(&natsgo.StreamConfig{Name: "SLOWLINK", Subjects: []string{"slowlink.>"}})
	if err != nil {
		t.Fatalf("add stream: %v", err)
	}
	proxy := StartProxy(t, uri)
	conn := Connect(t, proxy.URL())
	t.Cleanup(conn.Close)
	proxy.SetLatency(1200 * time.Millisecond)
	js, err := conn.JetStream(MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	config := info.Config
	config.MaxAge = time.Hour
	recorder := givingUpAt(t, time.Now().Add(slowLinkWait))
	var got *natsgo.StreamInfo
	began := time.Now()
	done := make(chan struct{})
	go func() {
		defer close(done)
		got = UpdateStream(recorder, answerLost{js}, config)
	}()
	<-done
	t.Logf("UpdateStream returned %s after its call over the 1.2s link", time.Since(began).Round(time.Millisecond))
	if recorder.message != "" || got == nil || got.Config.MaxAge != time.Hour {
		t.Fatalf("an update whose answer was lost, read back over a 1.2s link, failed with %q and returned %+v, want it found with age 1h0m0s", recorder.message, got)
	}
}

// storedStream answers every read of a stream with stored, the configuration the stream holds,
// whatever became of an update sent beside it: no update sent to a fake that embeds it reaches what
// it reads, so each read shows only what the stream held before the update. When firstRead is set,
// the first read draws that error instead. reads counts the reads; UpdateStream's goroutine makes
// every one, so a row reads the count only once it has joined UpdateStream. Every other request
// goes to the JetStreamContext it embeds, which these rows leave nil, so a request they do not
// expect panics in the row rather than reaching a server.
type storedStream struct {
	natsgo.JetStreamContext
	stored    natsgo.StreamConfig
	firstRead error
	reads     int
}

func (s *storedStream) StreamInfo(string, ...natsgo.JSOpt) (*natsgo.StreamInfo, error) {
	s.reads++
	if s.reads == 1 && s.firstRead != nil {
		return nil, s.firstRead
	}
	return &natsgo.StreamInfo{Config: s.stored}, nil
}

// heldUpdate is storedStream with each update held until the row closes release: it counts the
// update, waits for release, and answers with the configuration it was sent, as nats-server
// answers an update it applied with the stream's new configuration.
type heldUpdate struct {
	storedStream
	release chan struct{}
	sends   atomic.Int32
}

func (h *heldUpdate) UpdateStream(cfg *natsgo.StreamConfig, _ ...natsgo.JSOpt) (*natsgo.StreamInfo, error) {
	h.sends.Add(1)
	<-h.release
	return &natsgo.StreamInfo{Config: *cfg}, nil
}

// An update that changes only the server's own metadata, a key under "_nats.", cannot be read
// back: settingsNotHeld leaves those keys out (serverMetadata), so when the stream already holds
// every other setting of the update, a read taken before the update reaches the server already
// holds every setting it compares. Only the update's own answer shows that the update reached the
// server, so UpdateStream returns that answer or fails the test, and no read ends its wait. The
// stream holds the metadata nats-server v2.15.1 writes on a stream it creates (its version, its
// API level, JSApiLevel 5, and the level the stream requires), and the update adds one key under
// "_nats." and changes nothing else.
//
// Each row runs in a testing/synctest bubble (testwait.Bubble) on fakes of js that do no network
// I/O, and retries nothing. A row that reads what UpdateStream did while its update is held first
// holds a span of the bubble's clock, not of the real one, past UpdateStream's own timers
// (testwait.Idle). An UpdateStream that never returns fails the row at the shared wait's give-up on
// the bubble's clock, which runs ahead of the real one while every goroutine of the bubble waits.
func TestAReadDoesNotEndAnUpdateOfOnlyTheServersOwnMetadataBeforeItIsAnswered(t *testing.T) {
	t.Parallel()
	const stream, key, value = "SERVERMETADATA", "_nats.envoy.test", "set"
	stored := natsgo.StreamConfig{
		Name:     stream,
		Subjects: []string{"servermetadata.>"},
		Metadata: map[string]string{"_nats.ver": "2.15.1", "_nats.level": "5", "_nats.req.level": "0"},
	}
	config := stored
	config.Metadata = maps.Clone(stored.Metadata)
	config.Metadata[key] = value

	// waitsForTheAnswer runs UpdateStream on held, which holds the update unanswered until the row
	// releases it, and whose reads of the stream, but a first that draws held's firstRead when the
	// row sets one, hold config but for the key, which settingsNotHeld leaves out. While the update
	// is held, it reads two absences: UpdateStream has not returned, and it has sent the update once
	// and no more. It proves them with testwait.Idle, which holds jetStreamWait on the bubble's
	// clock: every timer due within that span fires, and Idle returns once every other goroutine of
	// the bubble is durably blocked after it, the held send on its release and UpdateStream, unless
	// it returned, on a timer or a channel of its own. The span outlasts UpdateStream's own timers,
	// which Idle's why names, so by then UpdateStream has taken every try those timers let it take,
	// its reads before the send among them, and a return or a second send any of them made is seen.
	// Once released, the update's answer, which holds the key no read holds, is what UpdateStream
	// returns. It releases the update and joins UpdateStream however it ends, so a row that fails
	// leaves no goroutine of the bubble blocked.
	waitsForTheAnswer := func(t testing.TB, held *heldUpdate) {
		release := sync.OnceFunc(func() { close(held.release) })
		recorder := &fatalRecorder{TB: t}
		var info *natsgo.StreamInfo
		returned := make(chan struct{})
		go func() {
			defer close(returned)
			info = UpdateStream(recorder, held, config)
		}()
		defer func() {
			release()
			<-returned
		}()
		testwait.Idle(t, jetStreamWait, "jetStreamWait outlasts UpdateStream's own timers: the shared wait's pace between its tries, and the read wait before it sends the update again after the leader-unknown 503, which these rows' reads, each of which returns at once on the bubble's clock, leave at firstUpdateReadWait")
		select {
		case <-returned:
			t.Fatalf("UpdateStream of stream %s returned while its update was held unanswered, failing with %q and returning %+v; want it to wait for the update's answer, since a read holds every setting it compares before the update lands", stream, recorder.message, info)
		default:
		}
		if sends := held.sends.Load(); sends != 1 {
			t.Fatalf("UpdateStream sent %d updates of stream %s while the first was held unanswered, want one", sends, stream)
		}
		release()
		testwait.Receive(t, "UpdateStream of stream "+stream+" to return once its update is answered", returned)
		if recorder.message != "" {
			t.Fatalf("UpdateStream of stream %s failed with %q once its update was answered, want the answer returned", stream, recorder.message)
		}
		if info == nil || info.Config.Metadata[key] != value {
			t.Fatalf("UpdateStream of stream %s returned %+v once its update was answered, want the update's answer, whose metadata holds %s=%s", stream, info, key, value)
		}
	}

	t.Run("an update held unanswered", func(t *testing.T) {
		t.Parallel()
		testwait.Bubble(t, func(t testing.TB) {
			waitsForTheAnswer(t, &heldUpdate{storedStream: storedStream{stored: stored}, release: make(chan struct{})})
		})
	})

	// The first read of the stream draws no responders, as a read draws when no server subscribes
	// to its subject (requestWithContext, nats.go v1.55.0 context.go:84), and every later read holds
	// config but for the key. No responders is no answer about the stream, so it must not be taken
	// for a stream that does not hold the update: UpdateStream would then read the stream after the
	// send, and the first such read, which holds config, would end the wait while the update is
	// held. UpdateStream reads the stream again before the send, and then waits for the update's
	// answer as in the row above. The row checks after the join that the stream was read at least
	// twice, so it knows the first read drew no responders and UpdateStream read past it.
	t.Run("an update held unanswered after a read that drew no responders", func(t *testing.T) {
		t.Parallel()
		testwait.Bubble(t, func(t testing.TB) {
			held := &heldUpdate{storedStream: storedStream{stored: stored, firstRead: natsgo.ErrNoResponders}, release: make(chan struct{})}
			waitsForTheAnswer(t, held)
			if held.reads < 2 {
				t.Fatalf("control: stream %s was read %d times, want the read that drew %q and one after it", stream, held.reads, natsgo.ErrNoResponders)
			}
		})
	})

	// The update's call draws an error that is neither the server's refusal nor the leader-unknown
	// 503 (droppedUpdates), and the stream already holds config but for the key, as in the rows
	// above. In nats.go v1.55.0 an update whose answer was lost draws context.DeadlineExceeded:
	// js.UpdateStream turns js's wait into a context deadline (getJSContextOpts, jsm.go:1836-1838;
	// the request at jsm.go:1191), and requestWithContext returns ctx.Err() when that context ends
	// (context.go:75-79). nats.go's ErrTimeout is what a request made without a context draws. The
	// row runs once for each, and UpdateStream fails on either, as on any error but a refusal or the
	// leader-unknown 503 (leaderUnknown): such an error leaves open whether the update still reaches
	// the server later, since nats.go sends a request held in its reconnect buffer once the
	// connection is back, and no read of the stream can show that it did, since the stream held
	// config before it. So UpdateStream fails the test on the error, naming the stream and the error,
	// before its wait gives up, and returns nothing. It does not send the update again: an update
	// replaces the whole configuration, so a second send could write over a change the code under
	// test made after the first landed.
	//
	// The row runs UpdateStream on a goroutine of its own and joins it however the row ends: a row
	// that failed and left a goroutine of the bubble blocked would make synctest panic, and that
	// panic ends the package's test binary. UpdateStream's own wait gives up at the same moment as
	// the row's (testwait.GiveUpAt of the same t), so the join always ends. The row proves the
	// absence of a second send with synctest.Wait, not a span: once the row has joined UpdateStream,
	// synctest.Wait returns only when every other goroutine of the bubble has ended or is durably
	// blocked, so a second send UpdateStream started has been counted by then.
	t.Run("an update whose call timed out", func(t *testing.T) {
		t.Parallel()
		for _, drew := range []error{natsgo.ErrTimeout, context.DeadlineExceeded} {
			t.Run(drew.Error(), func(t *testing.T) {
				t.Parallel()
				testwait.Bubble(t, func(t testing.TB) {
					dropped := &droppedUpdates{JetStreamContext: &storedStream{stored: stored}, err: drew}
					recorder := &fatalRecorder{TB: t}
					var info *natsgo.StreamInfo
					returned := make(chan struct{})
					go func() {
						defer close(returned)
						info = UpdateStream(recorder, dropped, config)
					}()
					defer func() { <-returned }()
					testwait.Receive(t, "UpdateStream of stream "+stream+" to end on its update's error ("+drew.Error()+")", returned)
					for _, want := range []string{"stream " + stream, drew.Error()} {
						if !strings.Contains(recorder.message, want) {
							t.Fatalf("UpdateStream of stream %s, whose update drew %q, failed with %q; want it to name %q", stream, drew, recorder.message, want)
						}
					}
					if giveUp, bounded := testwait.GiveUpAt(recorder); bounded && !recorder.failedAt.Before(giveUp) {
						t.Fatalf("UpdateStream of stream %s, whose update drew %q, failed %s, want it before: it fails on that error, not at its wait's end", stream, drew, againstGiveUp(recorder.failedAt, giveUp))
					}
					if info != nil {
						t.Fatalf("UpdateStream of stream %s, whose update drew %q, returned %+v; want it to fail and return nothing", stream, drew, info)
					}
					// sends is a plain int the send's goroutine writes: the row reads it only after
					// UpdateStream failed naming the send's error, which the send returned after that write.
					synctest.Wait()
					if dropped.sends != 1 {
						t.Fatalf("UpdateStream sent %d updates of stream %s after the first drew %q, want one", dropped.sends, stream, drew)
					}
				})
			})
		}
	})
}
