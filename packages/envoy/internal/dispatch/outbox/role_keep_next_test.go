package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/roles"
	envoystore "github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

type keptLanes struct {
	client *bus.Client
	reads  *bustest.UnreadableReads
}

func startKeptLanes(t *testing.T) keptLanes {
	t.Helper()
	_, url := testnats.Start(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	reads := bustest.StartUnreadableReads(t, url)
	client, err := bus.Connect([]string{reads.URL()})
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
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
	ack, err := l.client.JS().Publish(bus.KeptRoleSubject(role), data, natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("keep a copy for role %s: %v", role, err)
	}
	return ack.Sequence
}

func (l keptLanes) end(t *testing.T, role string, kept, expected uint64) uint64 {
	t.Helper()
	body, err := json.Marshal(bus.KeptRoleCursor{Kept: kept})
	if err != nil {
		t.Fatal(err)
	}
	seq, err := l.client.PublishCursorAt(testwait.Context(t), bus.KeptRoleCursorSubject(role), body, expected)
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

func (h *movingHolder) RoleClaim(context.Context, string) (envoystore.RoleClaim, error) {
	return envoystore.RoleClaim{HolderSessionID: h.session}, nil
}

type sentForwards struct {
	bus.Sender
	sent []string
}

func (s *sentForwards) Request(subject string, item contracts.Envelope, _ bus.RequestOptions) <-chan error {
	s.sent = append(s.sent, subject+" "+item.EventID)
	return failedAnswer(nil)
}

// slicedWalk ends each real walk once it has crossed crosses kept messages, as probeTimeout does.
type slicedWalk struct {
	KeptLaneReader
	reads   *bustest.UnreadableReads
	crosses int
	after   func(slice int)
	slices  int
}

func (w *slicedWalk) NextKeptMessage(ctx context.Context, subject string, after uint64, searched bus.KeptSearch) (bus.StoredMessage, bus.KeptSearch, error) {
	ctx, cut := context.WithCancel(ctx)
	defer cut()
	steps := 0
	w.reads.Before(func(read bustest.StoredRead) {
		if read.Kind == bustest.NextRead && read.Subject == bus.KeptTopicPrefix+">" {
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
			s := laneState{keptLanes: lanes, holder: &movingHolder{heldRoles: heldRoles{Windows: roles.Windows{Now: roleRigNow}}, session: first}}
			lanes.end(t, "first", lanes.keep(t, "first", "1"), 0)
			s.cursor = lanes.end(t, role, lanes.keep(t, role, "2"), 0)
			lanes.endedOnOtherRoles(t, "other", between)
			s.kept = lanes.keep(t, role, "3")
			walk := &slicedWalk{KeptLaneReader: lanes.client, reads: lanes.reads, crosses: crosses}
			if row.after != nil {
				walk.after = func(slice int) { row.after(t, s, slice) }
			}
			sender := &sentForwards{}
			before := len(lanes.reads.Reads())

			err := handOverKeptCopy(testwait.Context(t), Deps{KeptLanes: walk, RoleClaims: s.holder, Sessions: s.holder}, sender, role, keptItem(role, "3"), time.Now(), newKeptHandovers())

			if err != nil || !slices.Equal(sender.sent, row.want) {
				t.Fatalf("the handover sent %v in %d slices of its walk (%v), want %v", sender.sent, walk.slices, err, row.want)
			}
			if walk.slices != found {
				t.Errorf("the walk took %d slices, want %d: each goes on from the one before, and the one that finds the copy is the last", walk.slices, found)
			}
			for _, read := range lanes.reads.Reads()[before:] {
				if read.Kind == bustest.NextRead && read.Subject == bus.KeptRoleSubject(role) {
					t.Errorf("a search of role %s's lane started at %d, want none: the server holds every publish while a search crosses blocks", role, read.Seq)
				}
			}
		})
	}
}

type endlessWalk struct{ KeptLaneReader }

func (endlessWalk) ReadKeptRoleCursor(context.Context, string) (bus.StoredKeptRoleCursor, error) {
	return bus.StoredKeptRoleCursor{}, nil
}

func (endlessWalk) NextKeptMessage(ctx context.Context, _ string, _ uint64, searched bus.KeptSearch) (bus.StoredMessage, bus.KeptSearch, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	<-ctx.Done()
	searched.Through++
	return bus.StoredMessage{}, searched, ctx.Err()
}

func TestAHandoverStillWalkingAtItsBoundIsLeftToTheSweep(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const role = "kept-endless"
		ctx, cancel := context.WithTimeout(t.Context(), 2*keptHandoverBound)
		defer cancel()
		holder := &movingHolder{heldRoles: heldRoles{Windows: roles.Windows{Now: time.Now}}, session: "ses_kept_endless"}
		sender := &sentForwards{}
		began := time.Now()

		err := handOverKeptCopy(ctx, Deps{KeptLanes: endlessWalk{}, RoleClaims: holder, Sessions: holder}, sender, role, keptItem(role, "1"), began, newKeptHandovers())

		if took := time.Since(began); !errors.Is(err, context.DeadlineExceeded) || took != keptHandoverBound {
			t.Errorf("a handover whose every slice got further ended after %s (%v), want context.DeadlineExceeded after %s", took, err, keptHandoverBound)
		}
		if len(sender.sent) != 0 {
			t.Errorf("the handover that did not reach its copy sent %v, want nothing", sender.sent)
		}
	})
}

// cutKeptWalk ends the first walk, as probeTimeout does, once it has crossed crosses kept messages.
type cutKeptWalk struct {
	*bus.Client
	crosses int
	passed  []bus.KeptSearch
	crossed bus.KeptSearch
}

func (w *cutKeptWalk) NextKeptMessage(ctx context.Context, subject string, after uint64, searched bus.KeptSearch) (bus.StoredMessage, bus.KeptSearch, error) {
	w.passed = append(w.passed, searched)
	if len(w.passed) > 1 {
		return w.Client.NextKeptMessage(ctx, subject, after, searched)
	}
	newest, err := w.LastStoredMessage(ctx, subject)
	if err != nil {
		return bus.StoredMessage{}, searched, err
	}
	w.crossed = bus.KeptSearch{After: after, Through: after, Witness: bus.KeptPosition{Sequence: newest.Sequence, Stored: newest.Time}}
	for range w.crosses {
		stored, err := w.NextStoredMessage(ctx, bus.KeptTopicPrefix+">", w.crossed.Through+1)
		if err != nil {
			return bus.StoredMessage{}, searched, err
		}
		w.crossed.Through = stored.Sequence
	}
	return bus.StoredMessage{}, w.crossed, context.DeadlineExceeded
}

func TestAnExpiryReadThatRanOutOfTimeGoesOnFromWhereItStopped(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role, others = "expiry-read-cut", 3
	walk := &cutKeptWalk{Client: rig.client, crosses: 1 + 2*others}
	deps := rig.deps()
	deps.KeptLanes = walk
	outbox := holding(t, deps)
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	outbox.scan(ctx, unfenced{})
	lane := keptLane(t, rig.client, role)
	if len(lane) != 1 {
		t.Fatalf("role %s's kept lane holds %d copies, want the scan's one", role, len(lane))
	}
	walk.passed = nil
	keptLanes{client: rig.client}.endedOnOtherRoles(t, "other", others)
	expire(t, rig.client, role, lane[0])

	if full, failed := outbox.readKeptExpiries(ctx, unfenced{}); !full || failed {
		t.Fatalf("the read that ran out of time answered full %t, failed %t; want it to ask for another pass at once", full, failed)
	}
	if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 0 {
		t.Fatalf("the read that ran out of time recorded %+v, want nothing yet", rows)
	}
	if full, failed := outbox.readKeptExpiries(ctx, unfenced{}); full || failed {
		t.Fatalf("the next read answered full %t, failed %t; want it to reach the notices' end", full, failed)
	}
	if len(walk.passed) < 2 || walk.passed[1] != walk.crossed {
		t.Errorf("the reads went on from %+v, want the second from where the first stopped, %+v", walk.passed, walk.crossed)
	}
	if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 1 {
		t.Fatalf("the notice left %+v, want its one record", rows)
	}
}
