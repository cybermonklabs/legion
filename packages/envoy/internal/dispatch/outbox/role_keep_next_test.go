package outbox

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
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

func storedKeep(t *testing.T, role, event string, seq uint64) envoybustest.StoredMessage {
	t.Helper()
	data, err := json.Marshal(keptItem(role, event))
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
