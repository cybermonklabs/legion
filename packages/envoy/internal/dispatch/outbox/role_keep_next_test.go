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

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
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
			s.kept = lanes.keep(t, role, "3")
			walk := &slicedWalk{KeptLaneReader: lanes.client, reads: lanes.reads, crosses: crosses}
			if row.after != nil {
				walk.after = func(slice int) { row.after(t, s, slice) }
			}
			sender := &sentForwards{}
			before := len(lanes.reads.Reads())

			err := handOverKeptCopy(testwait.Context(t), Deps{KeptLanes: walk, RoleClaims: s.holder, Sessions: s.holder}, sender, &roleForward{keptFor: role}, keptItem(role, "3"), time.Now(), newKeptHandovers())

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

		err := handOverKeptCopy(ctx, Deps{KeptLanes: endlessWalk{}, RoleClaims: holder, Sessions: holder}, sender, &roleForward{keptFor: role}, keptItem(role, "1"), began, newKeptHandovers())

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
			return handOverKeptCopy(ctx, deps, sender, &roleForward{keptFor: role}, keptItem(role, event), time.Now(), handed)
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
	before := len(lanes.reads.Reads())

	held, err := laneCopyAt(testwait.Context(t), lanes.client, role, named, envoybustest.KeptCopyOutbox, "", "dispatch-1")

	if err != nil || held.state != laneCopyNone {
		t.Errorf("the read of the copy that left answered state %d (%v), want none", held.state, err)
	}
	for _, read := range lanes.reads.Reads()[before:] {
		if read.Kind == envoybustest.NextRead && read.Subject != envoybustest.KeptTopicPrefix+">" {
			t.Errorf("the read searched %s from %d, want no search by a role's name", read.Subject, read.Seq)
		}
	}
}
