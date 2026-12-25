//go:build natslive

package markcheck

import (
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// alpha is a topic the cases' sessions follow.
const alpha = "notifications.team.alpha"

// heldFor is how long (2b) keeps the session's writes held after fan-out decided the mark: many
// times the answer's latency where nothing holds it, so an answer that does not wait for the hold
// goes out within it.
const heldFor = 5 * time.Second

// marks-v-mail (2b): mark a session whose writes below the mark are held under fan-out's session
// hold, and end the hold. The hold is INFRA-8633's for its unavailable cause: a context whose
// registration follows a topic whose text fan-out's reads of envoy_context_records cannot find, so
// every later source of the session waits, in both its contexts. Pass: the mark is answered only
// after the held copies are stored, and its answer names the last of them.
func TestMarksVMail2b(t *testing.T) {
	t.Parallel()
	const sid = "ses_held"
	r := StartRig(t, RigOptions{})
	f := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	ctx := testnats.Context(t)
	send := func(what string, seq uint64, err error) uint64 {
		t.Helper()
		if err != nil {
			t.Fatalf("store %s: %v", what, err)
		}
		return seq
	}

	held, open := r.Context(sid, 1, 1), r.Context(sid, 2, 1)
	open.Register()
	r.AwaitItems(t, "before the hold", open, native.MarkerRegistration)
	missing := fanouttest.NoMessageForKey(t, f.Proxy, fanouttest.TopicKey(t, sid, held.Ctx, alpha), testnats.UntilReleased)
	held.Register(alpha)
	d1, err := r.Senders.Daemon(ctx, sid, []byte(`{"test":"held 1"}`))
	d1 = send("the daemon's first message", d1, err)
	t1, err := r.Senders.Topic(ctx, alpha, []byte(`{"test":"held topic"}`))
	t1 = send("the topic source's message", t1, err)
	d2, err := r.Senders.Daemon(ctx, sid, []byte(`{"test":"held 2"}`))
	d2 = send("the daemon's second message", d2, err)
	testwait.Until(t, "the held context's value to record its hold", func() (listenerwire.FanoutContextState, bool) {
		value, ok := r.ContextValue(t, held)
		return value, ok && value.HoldSeq != nil
	})
	testwait.Until(t, "partition 0's checkpoint to pass the last held source", func() (uint64, bool) {
		got := r.Checkpoint(t, 0)
		return got, got >= d2
	})
	if got := r.Items(t, held); len(got) != 0 {
		t.Fatalf("while held, %s's held context's mailbox holds %v, want nothing", sid, got)
	}
	if got := r.Items(t, open); len(got) != 1 {
		t.Fatalf("while held, %s's other context's mailbox holds %v, want its registration alone", sid, got)
	}

	id, p := r.Mark(t, sid, 1, 1)
	testwait.Until(t, "fan-out to decide the mark at "+strconv.FormatUint(p, 10)+" and write its record", func() (native.MarkRecord, bool) {
		rec, ok := r.Record(t, sid)
		return rec, ok && rec.N == 1 && rec.Ended == nil
	})
	for until := time.Now().Add(heldFor); time.Now().Before(until); time.Sleep(100 * time.Millisecond) {
		if answers := r.AnswersTo(t, sid, id); len(answers) != 0 {
			t.Fatalf("while %s's writes below the mark are held, fan-out answered the mark with %+v, want no answer", sid, answers[0].MarkAnswer)
		}
	}
	missing.Release()

	answer := testwait.Until(t, "fan-out's answer to the mark once the hold ends", func() (LaneAnswer, bool) {
		answers := r.AnswersTo(t, sid, id)
		if len(answers) == 0 {
			return LaneAnswer{}, false
		}
		return answers[0], true
	})
	r.AwaitItems(t, "once the hold ends", held, native.MarkerRegistration, CopyOf(d1), CopyOf(t1), CopyOf(d2))
	r.AwaitItems(t, "once the hold ends", open, native.MarkerRegistration, CopyOf(d1), CopyOf(d2))
	want := map[string]uint64{}
	for _, c := range []*fanouttest.HeadContext{held, open} {
		for _, msg := range r.Mailbox(t, c) {
			if natsgo.Header(msg.Header).Get(native.HeaderMarker) != "" {
				continue
			}
			if msg.Time.After(answer.Time) {
				t.Errorf("the held copy of %s at %d in %s's mailbox was stored at %s, after the mark's answer at %s", natsgo.Header(msg.Header).Get(native.HeaderSourceSeq), msg.Sequence, c.Ctx, msg.Time.Format(time.RFC3339Nano), answer.Time.Format(time.RFC3339Nano))
			}
			want[c.Ctx] = msg.Sequence
		}
	}
	if answer.Applied == nil {
		t.Fatalf("the mark is answered %+v, want applied", answer.MarkAnswer)
	}
	got := map[string]uint64{}
	for _, c := range answer.Applied.Contexts {
		got[c.Context] = c.LastBelowP
	}
	if len(got) != len(want) || got[held.Ctx] != want[held.Ctx] || got[open.Ctx] != want[open.Ctx] {
		t.Fatalf("the applied answer names the last copies below the mark %v, want the last held copy of each context %v", got, want)
	}
}
