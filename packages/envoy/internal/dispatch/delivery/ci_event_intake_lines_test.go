package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The CI intake writes one envoy.durable_ack line for each answer it sends dispatch-ci, once the
// client sent it: ack for the acknowledgement of a message applied, parked for a missing handler or
// refused as a copy of one applied or parked for a missing handler, and of a held message; give_up,
// and no ack, for the acknowledgement of a message it will never apply, parked poison or undecodable
// or refused for its subject; and nak for each hand-back, with a delay or without, held or not. A
// copy of a held message, which the intake skips, and a message whose metadata does not parse get
// no answer and so no line. Each row runs an intake of its own and stops it before it reads the
// lines, so every answer the intake sent has its line by then. Each message of a row is a clause of
// its own, and so is a line at a sequence no answer of the row was sent for. Mutants, each failing
// its own message's clause: a held message's answers write no line; a failed commit's hand-back
// writes none; the hand-back at the stop writes none; the poison park writes ack; the refusal for
// its subject writes ack; the skipped copy of a held message writes nak; the message whose metadata
// does not parse writes a line.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestTheCIIntakeWritesALineForEachAnswerToItsDurable(t *testing.T) {
	t.Run("applied, refused, parked and held messages", func(t *testing.T) {
		lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
		var laterCalls, heldNakCalls atomic.Int64
		r := newCIRig(t, ciLinesRegistry(func(_ context.Context, _ pgx.Tx, msg cievents.Message) error {
			switch msg.ID {
			case "later":
				if laterCalls.Add(1) == 1 {
					return fmt.Errorf("%w: at its first delivery", cievents.RetryLater)
				}
			case "held-ack":
				msg.AfterCommit(func(h cievents.HeldMessage) {
					if err := h.Ack(); err != nil {
						t.Errorf("acknowledge the held message: %v", err)
					}
				})
				return cievents.Held
			case "held-nak":
				first := heldNakCalls.Add(1) == 1
				msg.AfterCommit(func(h cievents.HeldMessage) {
					answer := h.Ack
					if first {
						answer = func() error { return h.NakWithDelay(10 * time.Millisecond) }
					}
					if err := answer(); err != nil {
						t.Errorf("answer the held message (its first hold %t): %v", first, err)
					}
				})
				return cievents.Held
			}
			return nil
		}), ciRigOptions{noDurable: true})
		r.makeWiderDurable()
		r.tuning.retryLaterDelay = 10 * time.Millisecond
		applied := r.publishDelivery(ciTestKind, "applied", `{}`)
		later := r.publishDelivery(ciTestKind, "later", `{}`)
		heldAck := r.publishDelivery(ciTestKind, "held-ack", `{}`)
		heldNak := r.publishDelivery(ciTestKind, "held-nak", `{}`)
		noHandler := r.publishDelivery(contracts.GithubCheckSuite, "suite", `{"action":"completed","check_suite":{"id":7}}`)
		undecodable := r.publishRaw(ciCopySubject(ciTestKind), "undecodable", []byte("not an envelope"))
		outside := r.publishDelivery(ciOutsideKind, "outside", `{}`)
		_, stop := r.start()
		r.awaitAckFloor(outside)
		copied := r.publishWithID(ciEnvelope(ciTestKind, "applied", `{}`), "applied-copy")
		parkedCopy := r.publishWithID(ciEnvelope(contracts.GithubCheckSuite, "suite", `{"action":"completed","check_suite":{"id":7}}`), "suite-copy")
		r.awaitAckFloor(parkedCopy)
		stop()

		assertCIAnswerLines(t, lines, []ciAnswers{
			{"the message applied", applied, []string{"github ack 1"}},
			{"the copy refused as a duplicate", copied, []string{"github ack 1"}},
			{"the copy of the message parked for a missing handler, refused as a duplicate", parkedCopy, []string{"github ack 1"}},
			{"the message handed back to retry later", later, []string{"github nak 1", "github ack 2"}},
			{"the held message acknowledged", heldAck, []string{"github ack 1"}},
			{"the held message handed back, then held and acknowledged", heldNak, []string{"github nak 1", "github ack 2"}},
			{"the message parked for a missing handler", noHandler, []string{"github ack 1"}},
			{"the message parked undecodable", undecodable, []string{"github give_up 1"}},
			{"the message refused outside the CI subjects", outside, []string{"github give_up 1"}},
		})
	})

	t.Run("a batch whose commit fails", func(t *testing.T) {
		lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
		r := newCIRig(t, ciLinesRegistry(nil), ciRigOptions{})
		batch := r.publishBatch("commit", 3)
		failOnce := failingOnce("the injected commit failure")
		r.tuning.beforeCommit.Store(&failOnce)
		_, stop := r.start()
		r.awaitAckFloor(batch[len(batch)-1])
		stop()
		assertCIAnswerLines(t, lines, handedBackOnce("the message of the batch whose commit failed", batch))
	})

	// The fetch holds three messages at their first delivery and one at its fifth, which the intake
	// applies alone: that one is handed back to retry later at each of its first four deliveries, and
	// the three are published while the intake waits after the fourth. The durable holds four
	// messages unacknowledged at most, so the fetch that brings the three stays open until the fifth
	// delivery comes, at the end of its 10 ms delay.
	t.Run("a batch whose fetch record fails", func(t *testing.T) {
		lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
		var aloneCalls atomic.Int64
		r := newCIRig(t, ciLinesRegistry(func(_ context.Context, _ pgx.Tx, msg cievents.Message) error {
			if msg.ID == "alone" && aloneCalls.Add(1) < ciRepeatedDeliveries {
				return fmt.Errorf("%w: at each of its first four deliveries", cievents.RetryLater)
			}
			return nil
		}), ciRigOptions{maxAckPending: 4})
		r.tuning.retryLaterDelay, r.tuning.fetchWait = 10*time.Millisecond, time.Second
		afterTheFourth := func() bool { return aloneCalls.Load() == ciRepeatedDeliveries-1 }
		atTheFourth, published := make(chan struct{}), make(chan struct{})
		var paused atomic.Bool
		counted := r.tuning.fetched.Load()
		pauseAfterTheFourth := func(n int) {
			(*counted)(n)
			if afterTheFourth() && paused.CompareAndSwap(false, true) {
				close(atTheFourth)
				<-published
			}
		}
		r.tuning.fetched.Store(&pauseAfterTheFourth)
		var failed atomic.Bool
		failWithTheFifth := func() error {
			if afterTheFourth() && failed.CompareAndSwap(false, true) {
				return errors.New("the injected failure of the fetch's record")
			}
			return nil
		}
		r.tuning.beforeFetchRecord.Store(&failWithTheFifth)
		alone := r.publishDelivery(ciTestKind, "alone", `{}`)
		_, stop := r.start()
		release := sync.OnceFunc(func() { close(published) })
		t.Cleanup(release)
		testwait.Receive(t, "the intake to hand the message back at its fourth delivery", atTheFourth)
		batch := r.publishBatch("record", 3)
		release()
		r.awaitAckFloor(batch[len(batch)-1])
		stop()
		assertCIAnswerLines(t, lines, append(handedBackOnce("the message of the fetch whose record failed", batch),
			ciAnswers{"the message of that fetch at its fifth delivery", alone, []string{
				"github nak 1", "github nak 2", "github nak 3", "github nak 4", "github nak 5", "github ack 6",
			}}))
	})

	// The message is handed back to retry later at each of its first four deliveries; at its fifth,
	// applied alone, its apply fails again and parks it poison.
	t.Run("a message parked poison at its fifth delivery", func(t *testing.T) {
		lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
		var calls atomic.Int64
		r := newCIRig(t, ciLinesRegistry(func(context.Context, pgx.Tx, cievents.Message) error {
			if calls.Add(1) < ciRepeatedDeliveries {
				return fmt.Errorf("%w: at each of its first four deliveries", cievents.RetryLater)
			}
			return errors.New("the injected failure of every apply")
		}), ciRigOptions{})
		r.tuning.retryLaterDelay = 10 * time.Millisecond
		poison := r.publishDelivery(ciTestKind, "poison", `{}`)
		_, stop := r.start()
		r.awaitAckFloor(poison)
		stop()
		if parked, ok := r.parked(r.streamEpoch(), poison); !ok || parked.reason != cievents.ParkedPoison {
			t.Fatalf("the message is parked as %+v (held %t), want poison", parked, ok)
		}
		assertCIAnswerLines(t, lines, []ciAnswers{{"the message parked poison", poison, []string{
			"github nak 1", "github nak 2", "github nak 3", "github nak 4", "github give_up 5",
		}}})
	})

	// A hook holds the batch the intake's first fetch brought until the stop begins, so the stop
	// comes while the fetch holds messages; the intake hands back what it brought.
	t.Run("a fetched batch handed back at the stop", func(t *testing.T) {
		lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
		r := newCIRig(t, ciLinesRegistry(nil), ciRigOptions{})
		batch := r.publishBatch("stop", 2)
		holding := make(chan struct{})
		var held atomic.Bool
		holdUntilTheStop := func(ctx context.Context, n int, _ error) {
			if n > 0 && held.CompareAndSwap(false, true) {
				close(holding)
				<-ctx.Done()
			}
		}
		r.tuning.afterFetch.Store(&holdUntilTheStop)
		_, stop := r.start()
		testwait.Receive(t, "the intake's fetch to bring the batch", holding)
		stop()
		answers := make([]ciAnswers, len(batch))
		for i, seq := range batch {
			answers[i] = ciAnswers{fmt.Sprintf("the message of the fetched batch %d", i), seq, []string{"github nak 1"}}
		}
		assertCIAnswerLines(t, lines, answers)
	})

	// The held message's work acknowledges it once the intake has fetched and skipped the copy the
	// server delivers again when the durable's ack wait has passed: the second fetch that brings a
	// message, since the stream holds no other.
	t.Run("a copy of a held message", func(t *testing.T) {
		lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
		skipped := make(chan struct{})
		r := newCIRig(t, ciLinesRegistry(func(_ context.Context, _ pgx.Tx, msg cievents.Message) error {
			msg.AfterCommit(func(h cievents.HeldMessage) {
				<-skipped
				if err := h.Ack(); err != nil {
					t.Errorf("acknowledge the held message: %v", err)
				}
			})
			return cievents.Held
		}), ciRigOptions{ackWait: time.Second})
		skip := sync.OnceFunc(func() { close(skipped) })
		counted := r.tuning.fetched.Load()
		var brought atomic.Int64
		skipWithTheCopy := func(n int) {
			(*counted)(n)
			if n > 0 && brought.Add(1) == 2 {
				skip()
			}
		}
		r.tuning.fetched.Store(&skipWithTheCopy)
		held := r.publishDelivery(ciTestKind, "held", `{}`)
		_, stop := r.start()
		t.Cleanup(skip)
		testwait.Receive(t, "the intake to fetch the copy of the held message", skipped)
		r.awaitAckFloor(held)
		stop()
		assertCIAnswerLines(t, lines, []ciAnswers{{"the held message, whose copy the intake skipped", held, []string{"github ack 1"}}})
	})

	// The test answers the intake's first pull with a message of its own that has no reply subject,
	// and so no metadata: the fetch fails on it, and the intake has nothing to answer it on. That pull
	// would take a message published while it waits, so a message is published only once a fetch
	// sent after it has ended, and is answered as any is.
	t.Run("a message whose metadata does not parse", func(t *testing.T) {
		lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
		r := newCIRig(t, ciLinesRegistry(nil), ciRigOptions{})
		r.tuning.fetchWait = time.Second
		var answered atomic.Bool
		pulls, err := r.admin.Subscribe("$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+ciRigDurable, func(pull *natsgo.Msg) {
			if answered.CompareAndSwap(false, true) {
				if err := r.admin.Publish(pull.Reply, []byte("a message with no metadata")); err != nil {
					t.Errorf("answer the intake's pull: %v", err)
				}
			}
		})
		if err != nil {
			t.Fatalf("watch the intake's pulls: %v", err)
		}
		t.Cleanup(func() { _ = pulls.Unsubscribe() })
		if err := r.admin.Flush(); err != nil {
			t.Fatalf("flush the watch of the intake's pulls: %v", err)
		}
		failed := make(chan struct{})
		fail := sync.OnceFunc(func() { close(failed) })
		failOnTheMessage := func(_ context.Context, _ int, err error) {
			if errors.Is(err, natsgo.ErrMsgNoReply) {
				fail()
			}
		}
		r.tuning.afterFetch.Store(&failOnTheMessage)
		_, stop := r.start()
		testwait.Receive(t, "the intake's fetch to fail on the message with no metadata", failed)
		r.awaitFetches(2)
		after := r.publishDelivery(ciTestKind, "after", `{}`)
		r.awaitAckFloor(after)
		stop()
		assertCIAnswerLines(t, lines, []ciAnswers{{"the message published after the one with no metadata", after, []string{"github ack 1"}}})
	})
}

// ciLinesRegistry is a registry with one handler of ciTestKind that answers answer's error (nil
// where answer is nil).
func ciLinesRegistry(answer func(context.Context, pgx.Tx, cievents.Message) error) *cievents.Registry {
	return cievents.NewRegistry(ciHandler(ciTestKind, "ci_rig_lines", &recordingCI{}, answer))
}

// ciOutsideKind is a CI kind outside dispatch-ci's filters, whose copies subjectRefusal refuses.
const ciOutsideKind = "deployment"

// makeWiderDurable makes dispatch-ci as makeDurable does, over its filters and ciOutsideKind's
// copies besides, as a change of its filters could leave it: the intake binds it as it is
// (ensureCIDurable) and refuses those copies for their subject.
func (r *ciRig) makeWiderDurable() {
	r.t.Helper()
	filters := append(slices.Clone(ciDurableFilters), contracts.GithubTopicPrefix+"*.*."+contracts.GithubCIKind+"."+ciOutsideKind+".>")
	if _, err := r.js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable: ciRigDurable, AckPolicy: natsgo.AckExplicitPolicy, AckWait: 2 * time.Minute, MaxAckPending: 1000,
		MaxDeliver: -1, DeliverPolicy: natsgo.DeliverAllPolicy, FilterSubjects: filters,
	}); err != nil {
		r.t.Fatalf("make %s with a filter outside the CI subjects: %v", ciRigDurable, err)
	}
}

// publishRaw stores data on subject under msgID, bytes no envelope decodes from, and answers its
// stream sequence.
func (r *ciRig) publishRaw(subject, msgID string, data []byte) uint64 {
	r.t.Helper()
	ack, err := r.js.PublishMsg(&natsgo.Msg{Subject: subject, Data: data, Header: natsgo.Header{natsgo.MsgIdHdr: []string{msgID}}})
	if err != nil {
		r.t.Fatalf("publish %s: %v", subject, err)
	}
	return ack.Sequence
}

// publishBatch publishes n deliveries of ciTestKind named after name and answers their stream
// sequences once the durable counts them all pending, so the intake's first fetch takes them in one
// batch: the stream acknowledges a publish before the server raises the durable's count.
func (r *ciRig) publishBatch(name string, n int) []uint64 {
	r.t.Helper()
	seqs := make([]uint64, n)
	for i := range seqs {
		seqs[i] = r.publishDelivery(ciTestKind, fmt.Sprintf("%s-%d", name, i), `{}`)
	}
	testwait.Until(r.t, fmt.Sprintf("the durable to count the %d messages pending", n), func() (uint64, bool) {
		pending := r.consumer().NumPending
		return pending, pending == uint64(n)
	})
	return seqs
}

// failingOnce is a hook that answers an error named cause at its first call and nil after.
func failingOnce(cause string) func() error {
	var failed atomic.Bool
	return func() error {
		if failed.CompareAndSwap(false, true) {
			return errors.New(cause)
		}
		return nil
	}
}

// handedBackOnce is the answers of a batch handed back whole at its first delivery and acknowledged
// at its second, each message named name with its place in the batch.
func handedBackOnce(name string, batch []uint64) []ciAnswers {
	answers := make([]ciAnswers, len(batch))
	for i, seq := range batch {
		answers[i] = ciAnswers{fmt.Sprintf("%s %d", name, i), seq, []string{"github nak 1", "github ack 2"}}
	}
	return answers
}

// ciAnswers is what the answers to one message wrote: the message's name in a failure, its stream
// sequence, and each line of dispatch-ci at that sequence as "<subject_family> <outcome>
// <delivery_count>".
type ciAnswers struct {
	name  string
	seq   uint64
	lines []string
}

// assertCIAnswerLines fails for each message of want whose dispatch-ci lines are not its lines, in
// any order, and for each stream sequence of no message of want that has a line: so each answer has
// exactly one line, and no answer the row did not cause has one.
func assertCIAnswerLines(t *testing.T, lines *eventlinetest.Lines, want []ciAnswers) {
	t.Helper()
	got := map[uint64][]string{}
	for _, entry := range lines.Entries(t) {
		if entry["event"] != "envoy.durable_ack" || entry["durable"] != ciIntakeDurable {
			continue
		}
		seq, _ := entry["stream_seq"].(float64)
		got[uint64(seq)] = append(got[uint64(seq)], fmt.Sprintf("%v %v %v", entry["subject_family"], entry["outcome"], entry["delivery_count"]))
	}
	for _, message := range want {
		have, wanted := slices.Sorted(slices.Values(got[message.seq])), slices.Sorted(slices.Values(message.lines))
		if !slices.Equal(have, wanted) {
			t.Errorf("%s, at %d: the lines of %s are %q, want %q", message.name, message.seq, ciIntakeDurable, have, wanted)
		}
		delete(got, message.seq)
	}
	for seq, unasked := range got {
		t.Errorf("stream sequence %d, for which no answer of the row was sent, has the lines %q", seq, unasked)
	}
}
