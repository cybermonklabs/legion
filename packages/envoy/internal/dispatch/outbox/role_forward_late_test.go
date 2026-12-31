package outbox

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/roleresolution"
)

type heldForward struct {
	*envoybustest.Client
	subject string
	entered chan struct{}
	release chan struct{}
	taken   atomic.Bool
}

func (p *heldForward) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return heldForwardWindow{Sender: p.Client.WindowUntil(deadline), publisher: p}
}

type heldForwardWindow struct {
	envoybustest.Sender
	publisher *heldForward
}

func (w heldForwardWindow) Request(subject string, item contracts.Envelope, opts envoybustest.RequestOptions) <-chan error {
	if subject != w.publisher.subject || !w.publisher.taken.CompareAndSwap(false, true) {
		return w.Sender.Request(subject, item, opts)
	}
	answer := make(chan error, 1)
	close(w.publisher.entered)
	go func() {
		<-w.publisher.release
		answer <- <-w.Sender.Request(subject, item, opts)
	}()
	return answer
}

func TestAForwardStoredAfterItsFenceAndAckWindowIsNotADelivery(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role, first, second = "forward-stored-late", "ses_stored_late_first", "ses_stored_late_second"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	rig.claim(t, role, first, roleresolution.SessionEntry{SelfSubscribed: true})
	rig.receiver(t, first)
	next := rig.receiver(t, second)
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})

	publisher := &heldForward{Client: rig.client, subject: contracts.LegacyAgentSubject(first),
		entered: make(chan struct{}), release: make(chan struct{})}
	var offset atomic.Int64
	deps := rig.publisherOn(publisher)
	deps.clock = func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }
	outbox := holding(t, deps)
	scanned := make(chan struct{})
	go func() {
		defer close(scanned)
		outbox.scan(ctx, unfenced{})
	}()
	testwait.Receive(t, "the forward to the first holder to reach the window", publisher.entered)
	rig.claim(t, role, second, roleresolution.SessionEntry{SelfSubscribed: true})
	offset.Store(int64(roleresolution.ForwardFenceAge + roleForwardAckTimeout + 10*time.Minute))
	close(publisher.release)
	testwait.Receive(t, "the scan to return once the held forward is released", scanned)

	if at := publishedAt(t, rig.database, event.ID); at != nil {
		t.Fatalf("the event was published at %v, though its forward was stored too late to count as delivered", at)
	}
	if _, failure, destinations := eventState(t, rig.database, event.ID); failure == nil ||
		!strings.Contains(*failure, roleresolution.ErrForwardStoredTooLate.Error()) || strings.Contains(strings.Join(destinations, ","), contracts.RoleTopicPrefix) {
		t.Fatalf("publish_error %v, published_destinations %v: want the role route left pending, naming the late store", failure, destinations)
	}

	offset.Store(0)
	dueNow(t, rig.database, event.ID)
	outbox.scan(ctx, unfenced{})
	forward := handedNow(t, next, "the next read resolves the role's new holder")
	if want := fmt.Sprintf("dispatch-%d", event.ID); forward.EventID != want {
		t.Fatalf("the new holder took event %q, want %q", forward.EventID, want)
	}
	if publishedAt(t, rig.database, event.ID) == nil {
		t.Fatal("the event is still unpublished once its forward reached the new holder")
	}
	outbox.scan(ctx, unfenced{})
	if copies := storedCopies(t, rig.client, contracts.LegacyAgentSubject(second)); copies != 1 {
		t.Fatalf("the new holder's subject holds %d copies, want the event exactly once", copies)
	}
}
