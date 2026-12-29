package outbox

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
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
	client, err := envoybustest.Connect([]string{reads.URL()})
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	return keptLanes{client: client, reads: reads}
}

func keptItem(role, event string) contracts.Envelope {
	return contracts.Envelope{EventID: event, Source: "dispatch", Topic: contracts.RoleTopicPrefix + role, DedupeKey: "dispatch-" + event}
}

func (l keptLanes) keep(t *testing.T, role, event string) uint64 {
	t.Helper()
	data, err := json.Marshal(keptItem(role, event))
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

type heldForwards struct {
	envoybustest.Sender
	answers map[string]chan error
}

func (s heldForwards) Request(_ string, item contracts.Envelope, _ envoybustest.RequestOptions) <-chan error {
	return s.answers[item.EventID]
}

type slicedWalk struct {
	KeptLaneReader
	reads   *envoybustest.UnreadableReads
	crosses int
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
	defer w.reads.Before(nil)
	return w.KeptLaneReader.NextKeptMessage(ctx, subject, after, searched)
}

func TestAHandoverReachesItsCopyPastOtherRolesMessages(t *testing.T) {
	t.Parallel()
	const role, session = "kept-far-outbox", "ses_kept_far_outbox"
	lanes := startKeptLanes(t)
	lanes.end(t, role, lanes.keep(t, role, "1"), 0)
	lanes.endedOnOtherRoles(t, "other", 5)
	lanes.keep(t, role, "2")
	holder := &movingHolder{heldRoles: heldRoles{Windows: roleresolution.Windows{Now: roleRigNow}}, session: session}
	sender := &sentForwards{}
	var still timerClock = clocktest.New(time.Time{})
	deps := Deps{KeptLanes: lanes.client, RoleClaims: holder, Sessions: holder, laneClock: &still}
	before := len(lanes.reads.Reads())

	err := handOverKeptCopy(testwait.Context(t), deps, sender, role, keptItem(role, "2"), time.Now(), newKeptHandovers())

	if want := []string{contracts.LegacyAgentSubject(session) + " 2"}; err != nil || !slices.Equal(sender.sent, want) {
		t.Fatalf("the handover sent %v (%v), want %v", sender.sent, err, want)
	}
	for _, read := range lanes.reads.Reads()[before:] {
		if read.Kind == envoybustest.NextRead && read.Subject == envoybustest.KeptRoleSubject(role) {
			t.Errorf("a search of role %s's lane started at %d, want none: the server holds every publish while a search crosses blocks", role, read.Seq)
		}
	}
}

type timedWalk struct {
	KeptLaneReader
	takes time.Duration
	walks atomic.Int32
}

func (*timedWalk) ReadKeptRoleCursor(context.Context, string) (envoybustest.StoredKeptRoleCursor, error) {
	return envoybustest.StoredKeptRoleCursor{}, nil
}

func (w *timedWalk) NextKeptMessage(ctx context.Context, _ string, _ uint64, searched envoybustest.KeptSearch) (envoybustest.StoredMessage, envoybustest.KeptSearch, error) {
	w.walks.Add(1)
	select {
	case <-time.After(w.takes):
		return envoybustest.StoredMessage{}, searched, natsgo.ErrMsgNotFound
	case <-ctx.Done():
		return envoybustest.StoredMessage{}, searched, ctx.Err()
	}
}

func TestHandoversOfABatchSideBySideEndAtOneDeadline(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		holder := &movingHolder{heldRoles: heldRoles{Windows: roleresolution.Windows{Now: time.Now}}, session: "ses_kept_side_by_side"}
		deps := Deps{KeptLanes: &timedWalk{takes: time.Hour}, RoleClaims: holder, Sessions: holder}
		handed, ended := newKeptHandovers(), make(chan error, 3)
		began := time.Now()
		for i, role := range []string{"kept-first", "kept-first", "kept-second"} {
			go func() {
				time.Sleep(time.Duration(i) * probeTimeout / 4)
				ended <- handOverKeptCopy(t.Context(), deps, &sentForwards{}, role, keptItem(role, fmt.Sprint(i)), time.Now(), handed)
			}()
		}
		for range 3 {
			if err := <-ended; !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("a handover that reads to the deadline ended with %v, want context.DeadlineExceeded", err)
			}
		}
		if took := time.Since(began); took != probeTimeout {
			t.Errorf("three handovers of a batch, each begun beside the one before, took %s, want %s together", took, probeTimeout)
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
	for name, read := range map[string]func(ctx context.Context) error{
		"the holder of a handover's role": func(ctx context.Context) error {
			holder := stalledClaims{heldRoles{Windows: roleresolution.Windows{Now: time.Now}}}
			deps := Deps{KeptLanes: stalledCopies{}, RoleClaims: holder, Sessions: holder}
			return handOverKeptCopy(ctx, deps, &sentForwards{}, "kept-stalled", keptItem("kept-stalled", "1"), time.Now(), newKeptHandovers())
		},
		"the copy that an expiry notice names": func(ctx context.Context) error {
			laneClock := Deps{}.keptLaneClock()
			_, err := boundedKeptLanes{reader: stalledCopies{}, clock: &laneClock}.StoredMessageAt(ctx, envoybustest.KeptTopicPrefix+">", 1)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
				defer cancel()
				began := time.Now()
				if err := read(ctx); !errors.Is(err, context.DeadlineExceeded) || time.Since(began) != probeTimeout {
					t.Errorf("the read ended after %s with %v, want context.DeadlineExceeded after %s", time.Since(began), err, probeTimeout)
				}
			})
		})
	}
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestAKeepPastItsBatchsTimeIsLeftToTheSweepWithOneWarningARole(t *testing.T) {
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	synctest.Test(t, func(t *testing.T) {
		const role, other = "kept-out-of-time", "kept-out-of-time-too"
		holder := &movingHolder{heldRoles: heldRoles{Windows: roleresolution.Windows{Now: time.Now}}, session: "ses_kept_out_of_time"}
		walk := &timedWalk{takes: probeTimeout / 2}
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
			if err := handOverKept(t.Context(), deps, &sentForwards{}, role, keptItem(role, event), time.Now(), handed); err != nil {
				t.Fatalf("the handover behind the keep of %s for role %s failed: %v", event, role, err)
			}
		}

		keep(role, "1")
		keep(role, "2")
		if of := warned(); len(of) != 0 || walk.walks.Load() != 2 {
			t.Fatalf("two keeps that found nothing to hand over made %d walks and warned of %v, want two and nothing", walk.walks.Load(), of)
		}
		for _, late := range []string{role, role, other, other} {
			keep(late, "3")
		}
		if of := warned(); !slices.Equal(of, []string{role, other}) || walk.walks.Load() != 2 {
			t.Errorf("the keeps past the batch's time warned of roles %v and made %d more walks, want one warning for each of %s and %s and no walk", of, walk.walks.Load()-2, role, other)
		}
	})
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
		lane := &leadingCopies{}
		for seq, event := range map[uint64]string{earlier: "1", later: "2"} {
			data, err := json.Marshal(keptItem(role, event))
			if err != nil {
				t.Fatal(err)
			}
			lane.next = append(lane.next, envoybustest.StoredMessage{Sequence: seq, Data: data})
		}
		slices.SortFunc(lane.next, func(a, b envoybustest.StoredMessage) int { return cmp.Compare(a.Sequence, b.Sequence) })
		sender := heldForwards{answers: map[string]chan error{"1": make(chan error, 1), "2": make(chan error, 1)}}
		holder := &movingHolder{heldRoles: heldRoles{Windows: roleresolution.Windows{Now: time.Now}}, session: session}
		deps := Deps{KeptLanes: lane, RoleClaims: holder, Sessions: holder}
		handed, first := newKeptHandovers(), make(chan error, 1)
		keep := func(event string) error {
			return handOverKeptCopy(t.Context(), deps, sender, role, keptItem(role, event), time.Now(), handed)
		}

		go func() { first <- keep("1") }()
		synctest.Wait()
		sender.answers["2"] <- nil
		if err := keep("2"); err != nil || handed.handedTo(role, session) != later {
			t.Fatalf("the handover of the copy at %d left the record at %d (%v), want it there", later, handed.handedTo(role, session), err)
		}
		sender.answers["1"] <- nil
		if err := <-first; err != nil {
			t.Fatalf("the handover of the copy at %d failed: %v", earlier, err)
		}
		if got := handed.handedTo(role, session); got != later {
			t.Errorf("the handover of the copy at %d, which ended last, left the record at %d, want it still at %d", earlier, got, later)
		}
	})
}

func TestANamedCopyIsReadFromAnyLaneOfItsRole(t *testing.T) {
	t.Parallel()
	const role = "kept-named-lane"
	lanes := startKeptLanes(t)
	item := keptItem(role, "1")
	item.SourceEventID = "1"
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, subject string
		want          laneCopyState
	}{
		{name: "the default lane", subject: envoybustest.KeptRoleSubject(role), want: laneCopyOfEvent},
		{name: "a lane of a keep time", subject: bus.KeptRoleForSubject(2*time.Hour, role), want: laneCopyOfEvent},
		{name: "another role's lane", subject: envoybustest.KeptRoleSubject("another"), want: laneCopyElsewhere},
	} {
		ack, err := lanes.client.JS().Publish(row.subject, data, natsgo.Context(testwait.Context(t)))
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

	if _, failed := outbox.readKeptExpiries(ctx, unfenced{}); !failed {
		t.Error("the read that could not read the newest notice did not fail, so nothing says that a notice is unread")
	}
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
