package outbox

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roleresolution"
	"github.com/sjawhar/envoy/testnatsstream"
)

type keptLanes struct {
	client *envoybustest.Client
	reads  *envoybustest.UnreadableReads
}

func startKeptLanes(t *testing.T) keptLanes {
	t.Helper()
	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	reads := envoybustest.StartUnreadableReads(t, url)
	client, err := envoybustest.Connect([]string{reads.URL()}, envoybustest.WithLogger(envoybustest.Logger(t)))
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	return keptLanes{client: client, reads: reads}
}

func keptItem(role, event string) contracts.Envelope {
	return contracts.Envelope{EventID: event, Source: "dispatch", Topic: contracts.RoleTopicPrefix + role, DedupeKey: "dispatch-" + event}
}

func routineKeptItem(role, event string) contracts.Envelope {
	item := keptItem(role, event)
	item.ControllerDelivery = contracts.ControllerDeliveryRoutine
	return item
}

func (l keptLanes) keep(t *testing.T, role, event string) uint64 {
	t.Helper()
	return l.keepItem(t, role, keptItem(role, event))
}

func (l keptLanes) keepItem(t *testing.T, role string, item contracts.Envelope) uint64 {
	t.Helper()
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	ack, err := l.client.JS().Publish(envoybustest.KeptRoleSubject(role), data, natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("keep a copy for role %s: %v", role, err)
	}
	return ack.Sequence
}

func (l keptLanes) end(t *testing.T, role string, kept, expected uint64) uint64 {
	t.Helper()
	body, err := json.Marshal(envoybustest.KeptRoleCursor{Kept: kept})
	if err != nil {
		t.Fatal(err)
	}
	seq, err := l.client.PublishCursorAt(testwait.Context(t), envoybustest.KeptRoleCursorSubject(role), body, expected)
	if err != nil {
		t.Fatalf("write role %s's cursor at %d: %v", role, kept, err)
	}
	return seq
}

func (l keptLanes) endedOnOtherRoles(t *testing.T, name string, roles int) {
	t.Helper()
	for i := range roles {
		other := fmt.Sprintf("%s-%d", name, i)
		l.end(t, other, l.keep(t, other, fmt.Sprintf("1%02d", i)), 0)
	}
}

type movingHolder struct {
	heldRoles
	session string
}

func (h *movingHolder) RoleClaim(context.Context, string) (roleresolution.RoleClaim, error) {
	return roleresolution.RoleClaim{HolderSessionID: h.session}, nil
}

type sentForwards struct {
	envoybustest.Sender
	sent []string
}

func (s *sentForwards) Request(subject string, item contracts.Envelope, _ envoybustest.RequestOptions) <-chan error {
	s.sent = append(s.sent, subject+" "+item.EventID)
	return failedAnswer(nil)
}

type automaticForwards struct {
	Publisher
	answers map[string]chan error
	mu      sync.Mutex
	sent    []string
}

func (f *automaticForwards) PublishAutomaticEnvelope(_ context.Context, _, subject string, item contracts.Envelope, _ string, _ envoybustest.Keep) (envoybustest.StoredAck, error) {
	f.mu.Lock()
	f.sent = append(f.sent, subject+" "+item.EventID)
	f.mu.Unlock()
	if answer, held := f.answers[item.EventID]; held {
		return envoybustest.StoredAck{}, <-answer
	}
	return envoybustest.StoredAck{}, nil
}

func (f *automaticForwards) forwarded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.sent)
}

type slicedWalk struct {
	KeptLaneReader
	reads   *envoybustest.UnreadableReads
	crosses int
	after   func(slice int)
	slices  int
}

func (w *slicedWalk) NextKeptMessage(ctx context.Context, subject string, after uint64, searched envoybustest.KeptSearch) (envoybustest.StoredMessage, envoybustest.KeptSearch, error) {
	ctx, cut := context.WithCancel(ctx)
	defer cut()
	steps := 0
	w.reads.Before(func(read envoybustest.StoredRead) {
		if read.Kind == envoybustest.NextRead && read.Subject == envoybustest.KeptTopicPrefix+">" {
			if steps++; steps > w.crosses {
				cut()
			}
		}
	})
	stored, crossed, err := w.KeptLaneReader.NextKeptMessage(ctx, subject, after, searched)
	w.reads.Before(nil)
	w.slices++
	if w.after != nil {
		w.after(w.slices)
	}
	return stored, crossed, err
}

func TestAHandoverWalksAFarLaneInSlices(t *testing.T) {
	t.Parallel()
	const (
		role          = "kept-far-outbox"
		first, second = "ses_kept_far_first", "ses_kept_far_second"
		between       = 20
		crosses       = 15
		found         = 3
	)
	type laneState struct {
		keptLanes
		holder       *movingHolder
		kept, cursor uint64
	}
	for _, row := range []struct {
		name  string
		after func(t *testing.T, s laneState, slice int)
		want  []string
	}{
		{name: "nothing changes under the walk", want: []string{contracts.LegacyAgentSubject(first) + " 3"}},
		{
			name: "the role changes hands under the walk",
			after: func(_ *testing.T, s laneState, slice int) {
				if slice == found-1 {
					s.holder.session = second
				}
			},
			want: []string{contracts.LegacyAgentSubject(second) + " 3"},
		},
		{
			name: "a drain ends the copy under the walk",
			after: func(t *testing.T, s laneState, slice int) {
				if slice == found-1 {
					s.end(t, role, s.kept, s.cursor)
				}
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			lanes := startKeptLanes(t)
			s := laneState{keptLanes: lanes, holder: &movingHolder{heldRoles: heldRoles{Windows: roleresolution.Windows{Now: roleRigNow}}, session: first}}
			lanes.end(t, "first", lanes.keep(t, "first", "1"), 0)
			s.cursor = lanes.end(t, role, lanes.keep(t, role, "2"), 0)
			lanes.endedOnOtherRoles(t, "other", between)
			item := keptItem(role, "3")
			item.ControllerDelivery = contracts.ControllerDeliveryDeliberate
			s.kept = lanes.keepItem(t, role, item)
			walk := &slicedWalk{KeptLaneReader: lanes.client, reads: lanes.reads, crosses: crosses}
			if row.after != nil {
				walk.after = func(slice int) { row.after(t, s, slice) }
			}
			sender := &sentForwards{}
			before := len(lanes.reads.Reads())

			_, err := handOverKeptCopy(testwait.Context(t), Deps{KeptLanes: walk, RoleClaims: s.holder, Sessions: s.holder}, sender, &roleForward{keptFor: role}, item, time.Now(), newKeptHandovers())

			if err != nil || !slices.Equal(sender.sent, row.want) {
				t.Fatalf("the handover sent %v in %d slices of its walk (%v), want %v", sender.sent, walk.slices, err, row.want)
			}
			if walk.slices != found {
				t.Errorf("the walk took %d slices, want %d: each goes on from the one before, and the one that finds the copy is the last", walk.slices, found)
			}
			for _, read := range lanes.reads.Reads()[before:] {
				if read.Kind == envoybustest.NextRead && read.Subject == envoybustest.KeptRoleSubject(role) {
					t.Errorf("a search of role %s's lane started at %d, want none: the server holds every publish while a search crosses blocks", role, read.Seq)
				}
			}
		})
	}
}

type endlessWalk struct{ KeptLaneReader }

func (endlessWalk) ReadKeptRoleCursor(context.Context, string) (envoybustest.StoredKeptRoleCursor, error) {
	return envoybustest.StoredKeptRoleCursor{}, nil
}

func (endlessWalk) NextKeptMessage(ctx context.Context, _ string, _ uint64, searched envoybustest.KeptSearch) (envoybustest.StoredMessage, envoybustest.KeptSearch, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	<-ctx.Done()
	searched.Through++
	return envoybustest.StoredMessage{}, searched, ctx.Err()
}

func TestAHandoverStillWalkingAtItsBoundIsLeftToTheSweep(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const role = "kept-endless"
		ctx, cancel := context.WithTimeout(t.Context(), 2*keptHandoverBound)
		defer cancel()
		holder := &movingHolder{heldRoles: heldRoles{Windows: roleresolution.Windows{Now: time.Now}}, session: "ses_kept_endless"}
		sender := &sentForwards{}
		began := time.Now()

		_, err := handOverKeptCopy(ctx, Deps{KeptLanes: endlessWalk{}, RoleClaims: holder, Sessions: holder}, sender, &roleForward{keptFor: role}, keptItem(role, "1"), began, newKeptHandovers())

		if took := time.Since(began); !errors.Is(err, context.DeadlineExceeded) || took != keptHandoverBound {
			t.Errorf("a handover whose every slice got further ended after %s (%v), want context.DeadlineExceeded after %s", took, err, keptHandoverBound)
		}
		if len(sender.sent) != 0 {
			t.Errorf("the handover that did not reach its copy sent %v, want nothing", sender.sent)
		}
	})
}

type stuckWalk struct {
	endlessWalk
	stuck int
	from  []uint64
}

func (w *stuckWalk) NextKeptMessage(ctx context.Context, subject string, after uint64, searched envoybustest.KeptSearch) (envoybustest.StoredMessage, envoybustest.KeptSearch, error) {
	w.from = append(w.from, searched.Through)
	stored, crossed, err := w.endlessWalk.NextKeptMessage(ctx, subject, after, searched)
	if len(w.from) == w.stuck {
		crossed = searched
	}
	return stored, crossed, err
}

func TestTheKeepsOfARoleInOneBatchShareOneWalkAndItsBound(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const role = "kept-shared-bound"
		ctx, cancel := context.WithTimeout(t.Context(), 5*keptHandoverBound)
		defer cancel()
		holder := &movingHolder{heldRoles: heldRoles{Windows: roleresolution.Windows{Now: time.Now}}, session: "ses_kept_shared_bound"}
		sender := &sentForwards{}
		walk := &stuckWalk{stuck: 2}
		deps := Deps{KeptLanes: walk, RoleClaims: holder, Sessions: holder}
		handed := newKeptHandovers()
		began := time.Now()
		keep := func(event string) error {
			_, err := handOverKeptCopy(ctx, deps, sender, &roleForward{keptFor: role}, keptItem(role, event), time.Now(), handed)
			return err
		}

		if err := keep("1"); !errors.Is(err, context.DeadlineExceeded) || len(walk.from) != walk.stuck {
			t.Fatalf("the first keep's handover ended after %d slices (%v), want context.DeadlineExceeded after slice %d, which got no further", len(walk.from), err, walk.stuck)
		}
		if err := keep("2"); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the second keep's handover ended with %v, want context.DeadlineExceeded: the copy is never reached", err)
		}
		if got, want := walk.from[walk.stuck], uint64(walk.stuck-1); got != want {
			t.Errorf("the second keep's walk went on from %d, want %d, where the first one stopped", got, want)
		}
		if took := time.Since(began); took != keptHandoverBound {
			t.Errorf("both keeps' handovers took %s, want %s together", took, keptHandoverBound)
		}
		walked := len(walk.from)
		if err := keep("3"); err != nil || len(walk.from) != walked {
			t.Errorf("with no time left the third keep's handover read %d slices and ended with %v, want none and nil", len(walk.from)-walked, err)
		}
		if len(sender.sent) != 0 {
			t.Errorf("the handovers that reached no copy sent %v, want nothing", sender.sent)
		}
	})
}

type farWalk struct {
	endlessWalk
	copied envoybustest.StoredMessage
	left   time.Duration
	from   []uint64
}

func (w *farWalk) NextKeptMessage(ctx context.Context, _ string, _ uint64, searched envoybustest.KeptSearch) (envoybustest.StoredMessage, envoybustest.KeptSearch, error) {
	w.from = append(w.from, searched.Through)
	began := time.Now()
	select {
	case <-time.After(w.left):
		return w.copied, searched, nil
	case <-ctx.Done():
		w.left -= time.Since(began)
		searched.Through++
		return envoybustest.StoredMessage{}, searched, ctx.Err()
	}
}

func TestAHandoverWhoseSearchNeedsMoreThanOneReadHandsItsCopyOver(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const role, session = "kept-far", "ses_kept_far"
		holder := &movingHolder{heldRoles: heldRoles{Windows: roleresolution.Windows{Now: time.Now}}, session: session}
		walk := &farWalk{copied: storedKeep(t, role, "1", 7), left: 2*probeTimeout + probeTimeout/4}
		var wall timerClock = clock.Real()
		forwards := &automaticForwards{}
		deps := Deps{KeptLanes: boundedKeptLanes{reader: walk, clock: &wall}, RoleClaims: holder, Sessions: holder, ControllerDeliveryGate: true, Publisher: forwards}
		sender := &sentForwards{}

		_, err := handOverKeptCopy(t.Context(), deps, sender, &roleForward{keptFor: role}, routineKeptItem(role, "1"), time.Now(), newKeptHandovers())

		if want := []string{contracts.LegacyAgentSubject(session) + " 1"}; err != nil || !slices.Equal(forwards.forwarded(), want) || len(sender.sent) != 0 {
			t.Errorf("the handover whose search takes 4.5 s stored %v and requested %v (%v), want %v stored and nothing requested", forwards.forwarded(), sender.sent, err, want)
		}
		if want := []uint64{0, 1, 2}; !slices.Equal(walk.from, want) {
			t.Errorf("the reads of the search began past %v, want %v: each goes on where the one before stopped", walk.from, want)
		}
	})
}

func TestEachRoleOfABatchHasItsOwnReadingTime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		holder := &movingHolder{heldRoles: heldRoles{Windows: roleresolution.Windows{Now: time.Now}}, session: "ses_kept_own_time"}
		deps := Deps{KeptLanes: endlessWalk{}, RoleClaims: holder, Sessions: holder}
		handed, ended := newKeptHandovers(), make(chan time.Duration, 2)
		for i, role := range []string{"kept-first", "kept-second"} {
			go func() {
				time.Sleep(time.Duration(i) * probeTimeout / 4)
				began := time.Now()
				if _, err := handOverKeptCopy(t.Context(), deps, &sentForwards{}, &roleForward{keptFor: role}, keptItem(role, "1"), began, handed); !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("role %s's handover, whose search never ends, ended with %v, want context.DeadlineExceeded", role, err)
				}
				ended <- time.Since(began)
			}()
		}
		for range 2 {
			if took := <-ended; took != keptHandoverBound {
				t.Errorf("one of two roles' handovers side by side read for %s, want %s for each", took, keptHandoverBound)
			}
		}
	})
}

type stalledClaims struct{ heldRoles }

func (stalledClaims) RoleClaim(ctx context.Context, _ string) (roleresolution.RoleClaim, error) {
	<-ctx.Done()
	return roleresolution.RoleClaim{}, ctx.Err()
}

type stalledCopies struct{ KeptLaneReader }

func (stalledCopies) StoredMessageAt(ctx context.Context, _ string, _ uint64) (envoybustest.StoredMessage, error) {
	<-ctx.Done()
	return envoybustest.StoredMessage{}, ctx.Err()
}

func TestAReadThatGetsNoAnswerEndsAtItsBound(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		bound time.Duration
		read  func(ctx context.Context) error
	}{
		{name: "the holder of a handover's role", bound: keptHandoverBound, read: func(ctx context.Context) error {
			holder := stalledClaims{heldRoles{Windows: roleresolution.Windows{Now: time.Now}}}
			deps := Deps{KeptLanes: stalledCopies{}, RoleClaims: holder, Sessions: holder}
			_, err := handOverKeptCopy(ctx, deps, &sentForwards{}, &roleForward{keptFor: "kept-stalled"}, keptItem("kept-stalled", "1"), time.Now(), newKeptHandovers())
			return err
		}},
		{name: "the copy that an expiry notice names", bound: probeTimeout, read: func(ctx context.Context) error {
			var wall timerClock = clock.Real()
			_, err := boundedKeptLanes{reader: stalledCopies{}, clock: &wall}.StoredMessageAt(ctx, envoybustest.KeptTopicPrefix+">", 1)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
				defer cancel()
				began := time.Now()
				if err := row.read(ctx); !errors.Is(err, context.DeadlineExceeded) || time.Since(began) != row.bound {
					t.Errorf("the read ended after %s with %v, want context.DeadlineExceeded after %s", time.Since(began), err, row.bound)
				}
			})
		})
	}
}

type slowWalk struct {
	endlessWalk
	take  func()
	walks int
}

func (w *slowWalk) NextKeptMessage(_ context.Context, _ string, _ uint64, searched envoybustest.KeptSearch) (envoybustest.StoredMessage, envoybustest.KeptSearch, error) {
	w.walks++
	w.take()
	return envoybustest.StoredMessage{}, searched, natsgo.ErrMsgNotFound
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestAKeepPastItsRolesReadingTimeIsLeftToTheSweepWithOneWarningARole(t *testing.T) {
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	synctest.Test(t, func(t *testing.T) {
		const role, other = "kept-out-of-time", "kept-out-of-time-too"
		holder := &movingHolder{heldRoles: heldRoles{Windows: roleresolution.Windows{Now: time.Now}}, session: "ses_kept_out_of_time"}
		walk := &slowWalk{take: func() { time.Sleep(3 * time.Second) }}
		deps := Deps{KeptLanes: walk, RoleClaims: holder, Sessions: holder}
		handed := newKeptHandovers()
		warned := func() (of []string) {
			for _, record := range recorder.Records() {
				record.Attrs(func(attr slog.Attr) bool {
					if record.Level == slog.LevelWarn && attr.Key == "role" {
						of = append(of, attr.Value.String())
					}
					return true
				})
			}
			return of
		}
		keep := func(role, event string) {
			t.Helper()
			if _, err := handOverKept(t.Context(), deps, &sentForwards{}, &roleForward{keptFor: role}, keptItem(role, event), time.Now(), handed); err != nil {
				t.Fatalf("the handover behind the keep of %s for role %s failed: %v", event, role, err)
			}
		}

		keep(role, "1")
		keep(role, "2")
		if of := warned(); len(of) != 0 || walk.walks != 2 {
			t.Fatalf("two keeps that found nothing to hand over made %d walks and warned of %v, want two and nothing", walk.walks, of)
		}
		for _, next := range []string{role, role, other, other, other, other} {
			keep(next, "3")
		}
		if of := warned(); !slices.Equal(of, []string{role, other}) || walk.walks != 4 {
			t.Errorf("two keeps past role %s's time and four of role %s warned of roles %v and made %d walks, want one warning for each role and the second role's own two walks", role, other, of, walk.walks-2)
		}
	})
}

func storedKeep(t *testing.T, role, event string, seq uint64) envoybustest.StoredMessage {
	t.Helper()
	data, err := json.Marshal(routineKeptItem(role, event))
	if err != nil {
		t.Fatal(err)
	}
	return envoybustest.StoredMessage{Sequence: seq, Data: data}
}

type leadingCopies struct {
	KeptLaneReader
	next []envoybustest.StoredMessage
}

func (*leadingCopies) ReadKeptRoleCursor(context.Context, string) (envoybustest.StoredKeptRoleCursor, error) {
	return envoybustest.StoredKeptRoleCursor{}, nil
}

func (l *leadingCopies) NextKeptMessage(context.Context, string, uint64, envoybustest.KeptSearch) (envoybustest.StoredMessage, envoybustest.KeptSearch, error) {
	stored := l.next[0]
	l.next = l.next[1:]
	return stored, envoybustest.KeptSearch{}, nil
}

func TestAHandoverThatEndsLastMovesItsRolesRecordNoFurtherBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const role, session = "kept-record", "ses_kept_record"
		const earlier, later = 3, 5
		lane := &leadingCopies{next: []envoybustest.StoredMessage{storedKeep(t, role, "1", earlier), storedKeep(t, role, "2", later)}}
		forwards := &automaticForwards{answers: map[string]chan error{"1": make(chan error, 1), "2": make(chan error, 1)}}
		holder := &movingHolder{heldRoles: heldRoles{Windows: roleresolution.Windows{Now: time.Now}}, session: session}
		deps := Deps{KeptLanes: lane, RoleClaims: holder, Sessions: holder, ControllerDeliveryGate: true, Publisher: forwards}
		handed, first := newKeptHandovers(), make(chan error, 1)
		keep := func(event string) error {
			_, err := handOverKeptCopy(t.Context(), deps, &sentForwards{}, &roleForward{keptFor: role}, routineKeptItem(role, event), time.Now(), handed)
			return err
		}

		go func() { first <- keep("1") }()
		synctest.Wait()
		forwards.answers["2"] <- nil
		if err := keep("2"); err != nil || handed.handedTo(role, session).sequence != later {
			t.Fatalf("the handover of the copy at %d left the record at %d (%v), want it there", later, handed.handedTo(role, session).sequence, err)
		}
		forwards.answers["1"] <- nil
		if err := <-first; err != nil {
			t.Fatalf("the handover of the copy at %d failed: %v", earlier, err)
		}
		if got := handed.handedTo(role, session).sequence; got != later {
			t.Errorf("the handover of the copy at %d, which ended last, left the record at %d, want it still at %d", earlier, got, later)
		}
	})
}

func TestAWaitForAnAcknowledgementTakesNoneOfItsRolesReadingTime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const role, session = "kept-slow-acknowledgement", "ses_kept_slow_acknowledgement"
		lane := &leadingCopies{next: []envoybustest.StoredMessage{storedKeep(t, role, "1", 3), storedKeep(t, role, "2", 5)}}
		forwards := &automaticForwards{answers: map[string]chan error{"1": make(chan error, 1), "2": make(chan error, 1)}}
		forwards.answers["2"] <- nil
		time.AfterFunc(keptHandoverBound, func() { forwards.answers["1"] <- nil })
		holder := &movingHolder{heldRoles: heldRoles{Windows: roleresolution.Windows{Now: time.Now}}, session: session}
		deps := Deps{KeptLanes: lane, RoleClaims: holder, Sessions: holder, ControllerDeliveryGate: true, Publisher: forwards}
		handed := newKeptHandovers()

		for _, event := range []string{"1", "2"} {
			if _, err := handOverKeptCopy(t.Context(), deps, &sentForwards{}, &roleForward{keptFor: role}, routineKeptItem(role, event), time.Now(), handed); err != nil {
				t.Fatalf("the handover of copy %s failed: %v", event, err)
			}
		}

		if got := handed.handedTo(role, session).sequence; got != 5 {
			t.Errorf("behind a forward acknowledged after %s, the role's next copy at 5 was not handed over: the last one handed over is at %d", keptHandoverBound, got)
		}
	})
}

func TestANamedCopyIsReadFromAnyLaneOfItsRole(t *testing.T) {
	t.Parallel()
	const role = "kept-named-lane"
	lanes := startKeptLanes(t)
	for _, row := range []struct {
		name, subject string
		event, key    string
		want          laneCopyState
	}{
		{name: "the default lane", subject: envoybustest.KeptRoleSubject(role), want: laneCopyOfEvent},
		{name: "a lane of a keep time", subject: envoybustest.KeptRoleForSubject(2*time.Hour, role), want: laneCopyOfEvent},
		{name: "another role's lane", subject: envoybustest.KeptRoleSubject("another"), want: laneCopyElsewhere},
		{name: "another event's copy", subject: envoybustest.KeptRoleSubject(role), event: "2", want: laneCopyOther},
		{name: "a copy of the event that was kept under another key", subject: envoybustest.KeptRoleSubject(role), key: "dispatch-2", want: laneCopyOther},
	} {
		item := keptItem(role, "1")
		item.SourceEventID = cmp.Or(row.event, "1")
		data, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		stored := &natsgo.Msg{Subject: row.subject, Data: data, Header: natsgo.Header{}}
		if row.key != "" {
			stored.Header.Set(envoybustest.KeptKeepForHeader, time.Hour.String())
			stored.Header.Set(envoybustest.KeptKeepKeyHeader, row.key)
		}
		ack, err := lanes.client.JS().PublishMsg(stored, natsgo.Context(testwait.Context(t)))
		if err != nil {
			t.Fatalf("%s: store the copy: %v", row.name, err)
		}
		if held, err := laneCopyAt(testwait.Context(t), lanes.client, role, ack.Sequence, envoybustest.KeptCopyOutbox, "1", "dispatch-1"); err != nil || held.state != row.want {
			t.Errorf("%s: the read of the copy at %d answered state %d (%v), want %d", row.name, ack.Sequence, held.state, err, row.want)
		}
	}
}

func TestTheReadOfANamedCopyThatLeftSearchesForNoRole(t *testing.T) {
	t.Parallel()
	const role = "kept-named-copy"
	lanes := startKeptLanes(t)
	named := lanes.keep(t, role, "1")
	lanes.keep(t, "another", "2")
	lanes.keep(t, role, "3")
	if err := lanes.client.JS().DeleteMsg(testnatsstream.NotificationsStream, named); err != nil {
		t.Fatalf("delete the named copy at %d: %v", named, err)
	}
	sent := len(lanes.reads.Reads())

	held, err := laneCopyAt(testwait.Context(t), lanes.client, role, named, envoybustest.KeptCopyOutbox, "", "dispatch-1")

	if err != nil || held.state != laneCopyNone {
		t.Errorf("the read of the copy that left answered state %d (%v), want none", held.state, err)
	}
	if len(lanes.reads.Reads()) == sent {
		t.Error("the relay saw no read of the copy that left")
	}
	lanes.reads.RequireNoSearch(t)
}

func TestAnExpiryReadThatRanOutOfTimeGoesOnFromWhereItStopped(t *testing.T) {
	ctx := context.Background()
	lanes := startKeptLanes(t)
	rig := newRoleRigOn(t, lanes.reads.URL(), lanes.client, testnats.Connect(t, lanes.reads.URL()))
	const role, later, others = "expiry-read-cut", "expiry-read-cut-later", 3
	walk := &slicedWalk{KeptLaneReader: lanes.client, reads: lanes.reads, crosses: 2 + 2*others}
	deps := rig.deps()
	deps.KeptLanes = walk
	outbox := holding(t, deps)
	alice := model.Actor{Kind: "user", ID: "alice"}
	event := rig.routedEvent(t, "T-1", role, alice)
	rig.routedEvent(t, "T-2", later, alice)
	outbox.scan(ctx, unfenced{})
	copies, laterCopies := keptLane(t, lanes.client, role), keptLane(t, lanes.client, later)
	if len(copies) != 1 || len(laterCopies) != 1 {
		t.Fatalf("the lanes of roles %s and %s hold %d and %d copies, want the scan's one on each", role, later, len(copies), len(laterCopies))
	}
	lanes.endedOnOtherRoles(t, "other", others)
	expire(t, lanes.client, role, copies[0])
	notice, err := lanes.client.LastStoredMessage(ctx, envoybustest.KeptExpiredSubject(role))
	if err != nil {
		t.Fatalf("read back role %s's expiry notice: %v", role, err)
	}
	expire(t, lanes.client, later, laterCopies[0])

	if full, failed := outbox.readKeptExpiries(ctx, unfenced{}); !full || failed {
		t.Fatalf("the read that ran out of time answered full %t, failed %t; want it to ask for another pass at once", full, failed)
	}
	if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 0 {
		t.Fatalf("the read that ran out of time recorded %+v, want nothing yet", rows)
	}
	before := len(lanes.reads.Reads())
	if full, failed := outbox.readKeptExpiries(ctx, unfenced{}); full || failed {
		t.Fatalf("the next read answered full %t, failed %t; want it to reach the notices' end", full, failed)
	}
	for _, read := range lanes.reads.Reads()[before:] {
		if read.Kind == envoybustest.NextRead && read.Subject == envoybustest.KeptTopicPrefix+">" && read.Seq < notice.Sequence {
			t.Errorf("the next read asked for a kept message from %d, want nothing before the notice at %d, where the first one stopped", read.Seq, notice.Sequence)
		}
	}
	if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 1 {
		t.Fatalf("the notice left %+v, want its one record", rows)
	}
}

// Not parallel: the damaged expiry read captures the default logger.
func TestAnUnreadableNewestNoticeHoldsBackNoOlderOne(t *testing.T) {
	ctx := context.Background()
	server, rig := newRoleRigOfItsOwnServer(t)
	client := rig.client
	const role, unread = "expiry-older", "expiry-unread"
	outbox := holding(t, rig.deps())
	alice := model.Actor{Kind: "user", ID: "alice"}
	older, newer := rig.routedEvent(t, "T-1", role, alice), rig.routedEvent(t, "T-2", unread, alice)
	outbox.scan(ctx, unfenced{})
	copies, unreadCopies := keptLane(t, client, role), keptLane(t, client, unread)
	if len(copies) != 1 || len(unreadCopies) != 1 {
		t.Fatalf("the lanes of roles %s and %s hold %d and %d copies, want the scan's one on each", role, unread, len(copies), len(unreadCopies))
	}
	expire(t, client, role, copies[0])
	expire(t, client, unread, unreadCopies[0])
	notice, err := client.LastStoredMessage(ctx, envoybustest.KeptExpiredSubject(unread))
	if err != nil {
		t.Fatalf("read back role %s's expiry notice: %v", unread, err)
	}
	keptLanes{client: client}.keep(t, "expiry-after", "1")
	rig.flipStored(t, server, notice.Data)

	checkUnreadableExpiryPass(t, ctx, outbox)
	if rows := expiryRows(t, rig.database, older.ID, role); len(rows) != 1 {
		t.Fatalf("with the newest notice unreadable role %s's older one left %+v, want its one record", role, rows)
	}
	rig.flipStored(t, server, notice.Data)
	if full, failed := outbox.readKeptExpiries(ctx, unfenced{}); full || failed {
		t.Fatalf("the read of the notice that is whole again answered full %t, failed %t; want it to reach the notices' end", full, failed)
	}
	if rows := expiryRows(t, rig.database, newer.ID, unread); len(rows) != 1 {
		t.Fatalf("role %s's notice, once whole again, left %+v, want its one record", unread, rows)
	}
}

func checkUnreadableExpiryPass(t *testing.T, ctx context.Context, outbox *Outbox) {
	t.Helper()
	var logged logtest.Recorder
	restore := logtest.Swap(t, &logged)
	_, failed := outbox.readKeptExpiries(ctx, unfenced{})
	restore()
	if !failed {
		t.Error("the read that could not read the newest notice did not fail, so nothing says that a notice is unread")
	}
	var reasons []error
	for _, record := range logged.Records() {
		if record.Level != slog.LevelError || record.Message != "dispatch outbox: read the expiry notices" {
			continue
		}
		var reason error
		record.Attrs(func(attr slog.Attr) bool {
			if attr.Key != "error" {
				return true
			}
			reason, _ = attr.Value.Any().(error)
			return false
		})
		reasons = append(reasons, reason)
	}
	if len(reasons) != 1 || !errors.Is(reasons[0], envoybustest.ErrUnreadableSubject) {
		t.Errorf("the outbox ended the damaged expiry pass with %v, want one bus.ErrUnreadableSubject", reasons)
	}
}
