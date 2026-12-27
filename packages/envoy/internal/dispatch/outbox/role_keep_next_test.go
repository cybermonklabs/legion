package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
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

func snapshotStream(t *testing.T, client *bus.Client) testnats.StreamSnapshot {
	t.Helper()
	snap, err := testnats.SnapshotStream(testwait.Context(t), client.Conn, bus.Stream)
	if err != nil {
		t.Fatalf("take a snapshot of the stream: %v", err)
	}
	return snap
}

func loseTail(t *testing.T, client *bus.Client, snap testnats.StreamSnapshot) {
	t.Helper()
	if err := client.JS().DeleteStream(bus.Stream); err != nil {
		t.Fatalf("delete the stream: %v", err)
	}
	if err := testnats.RestoreStream(testwait.Context(t), client.Conn, bus.Stream, snap); err != nil {
		t.Fatalf("restore the stream under its identity: %v", err)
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

func (w *slicedWalk) NextKeptMessage(ctx context.Context, subject string, search bus.KeptSearch) (bus.StoredMessage, bus.KeptSearch, error) {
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
	stored, searched, err := w.KeptLaneReader.NextKeptMessage(ctx, subject, search)
	w.reads.Before(nil)
	w.slices++
	if w.after != nil {
		w.after(w.slices)
	}
	return stored, searched, err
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
		snap         testnats.StreamSnapshot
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
				if slice == found {
					s.holder.session = second
				}
			},
			want: []string{contracts.LegacyAgentSubject(second) + " 3"},
		},
		{
			name: "a drain ends the copy under the walk",
			after: func(t *testing.T, s laneState, slice int) {
				if slice == found {
					s.end(t, role, s.kept, s.cursor)
				}
			},
		},
		{
			name: "the stream loses its tail between two slices and takes an earlier copy",
			after: func(t *testing.T, s laneState, slice int) {
				if slice == found-1 {
					loseTail(t, s.client, s.snap)
					earlier := s.keep(t, role, "4")
					s.endedOnOtherRoles(t, "again", between)
					if again := s.keep(t, role, "3"); earlier > s.cursor+uint64(slice)*crosses || again <= s.cursor+uint64(slice)*crosses {
						t.Errorf("the earlier copy is at %d and the one just kept at %d, want the walk's place between them", earlier, again)
					}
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
			s.snap = snapshotStream(t, lanes.client)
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
			if walk.slices < found {
				t.Errorf("the walk took %d slices, want at least %d, so the row tests nothing", walk.slices, found)
			}
			for _, read := range lanes.reads.Reads()[before:] {
				if read.Kind == bustest.NextRead && read.Subject == bus.KeptRoleSubject(role) {
					t.Errorf("a search of role %s's lane started at %d, want none: the server holds every publish while a search crosses blocks", role, read.Seq)
				}
			}
		})
	}
}

// cutKeptWalk ends the first walk, as probeTimeout does, once it has crossed crosses kept messages.
type cutKeptWalk struct {
	KeptLaneReader
	crosses int
	starts  []uint64
	crossed uint64
}

func (w *cutKeptWalk) NextKeptMessage(ctx context.Context, subject string, search bus.KeptSearch) (bus.StoredMessage, bus.KeptSearch, error) {
	w.starts = append(w.starts, search.Next())
	if len(w.starts) > 1 {
		return w.KeptLaneReader.NextKeptMessage(ctx, subject, search)
	}
	for range w.crosses {
		stored, err := w.NextStoredMessage(ctx, bus.KeptTopicPrefix+">", search.Next())
		if err != nil {
			return bus.StoredMessage{}, search, err
		}
		search.Last = bus.KeptPosition{Sequence: stored.Sequence, Stored: stored.Time}
	}
	w.crossed = search.Last.Sequence
	return bus.StoredMessage{}, search, context.DeadlineExceeded
}

func TestAnExpiryReadThatRanOutOfTimeGoesOnFromWhereItStopped(t *testing.T) {
	for _, row := range []struct {
		name string
		lost bool
	}{
		{name: "the stream stands"},
		{name: "the stream loses its tail between the reads and takes a notice below their place", lost: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := context.Background()
			rig := newRoleRig(t)
			const role, others = "expiry-read-cut", 3
			walk := &cutKeptWalk{KeptLaneReader: rig.client, crosses: 1 + 2*others}
			deps := rig.deps()
			deps.KeptLanes = walk
			outbox := holding(t, deps)
			event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
			outbox.scan(ctx, unfenced{})
			lane := keptLane(t, rig.client, role)
			if len(lane) != 1 {
				t.Fatalf("role %s's kept lane holds %d copies, want the scan's one", role, len(lane))
			}
			walk.starts = nil
			lanes := keptLanes{client: rig.client}
			snap := snapshotStream(t, rig.client)
			lanes.endedOnOtherRoles(t, "other", others)
			expire(t, rig.client, role, lane[0])

			if full, failed := outbox.readKeptExpiries(ctx, unfenced{}); !full || failed {
				t.Fatalf("the read that ran out of time answered full %t, failed %t; want it to ask for another pass at once", full, failed)
			}
			if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 0 {
				t.Fatalf("the read that ran out of time recorded %+v, want nothing yet", rows)
			}
			if row.lost {
				loseTail(t, rig.client, snap)
				expire(t, rig.client, role, lane[0])
				lanes.endedOnOtherRoles(t, "again", others)
			}
			if full, failed := outbox.readKeptExpiries(ctx, unfenced{}); full || failed {
				t.Fatalf("the next read answered full %t, failed %t; want it to reach the notices' end", full, failed)
			}
			if goesOn := len(walk.starts) > 1 && walk.starts[1] == walk.crossed+1; goesOn == row.lost {
				t.Errorf("the reads started at %v and the first stopped at the kept message at %d; the second went on from there: %t, want %t", walk.starts, walk.crossed, goesOn, !row.lost)
			}
			if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 1 {
				t.Fatalf("the notice left %+v, want its one record", rows)
			}
		})
	}
}
