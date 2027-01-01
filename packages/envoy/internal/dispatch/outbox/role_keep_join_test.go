package outbox

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	envoystore "github.com/sjawhar/envoy/internal/store"
)

type heldSend struct {
	bus.Sender
	stored chan error
}

func (s heldSend) PublishStoredAsync(string, contracts.Envelope, string, *bus.KeptCopyIdentity) <-chan error {
	return s.stored
}

func (s heldSend) Request(string, contracts.Envelope, bus.RequestOptions) <-chan error {
	return s.stored
}

func (s heldSend) Stop() {}

type countedClaims struct {
	roleClaimStub
	reads   atomic.Int32
	entered chan struct{}
	release chan struct{}
}

func (c *countedClaims) RoleClaim(ctx context.Context, role string) (envoystore.RoleClaim, error) {
	if c.reads.Add(1) == 1 && c.release != nil {
		close(c.entered)
		<-c.release
	}
	return c.roleClaimStub.RoleClaim(ctx, role)
}

func heldClaims() (*countedClaims, func()) {
	claims := &countedClaims{roleClaimStub: liveClaim("ses_holder"), entered: make(chan struct{}), release: make(chan struct{})}
	return claims, sync.OnceFunc(func() { close(claims.release) })
}

type unreadLanes struct{}

var errUnreadLane = errors.New("the test's lanes are never read")

func (unreadLanes) NextStoredMessage(context.Context, string, uint64) (bus.StoredMessage, error) {
	return bus.StoredMessage{}, errUnreadLane
}

func (unreadLanes) NextKeptMessage(context.Context, string, uint64, bus.KeptSearch) (bus.StoredMessage, bus.KeptSearch, error) {
	return bus.StoredMessage{}, bus.KeptSearch{}, errUnreadLane
}

func (unreadLanes) ReadKeptRoleCursor(context.Context, string) (bus.StoredKeptRoleCursor, error) {
	return bus.StoredKeptRoleCursor{}, errUnreadLane
}

func (unreadLanes) StreamID(context.Context) (string, error) {
	return "", errUnreadLane
}

func (unreadLanes) StoredMessageAt(context.Context, string, uint64) (bus.StoredMessage, error) {
	return bus.StoredMessage{}, errUnreadLane
}

func roleRelayRig(claims *countedClaims) (Deps, heldSend, *keptHandovers) {
	return Deps{KeptLanes: unreadLanes{}, RoleClaims: claims, Sessions: claims}, heldSend{stored: make(chan error, 1)}, newKeptHandovers()
}

func waitedFor(handed *keptHandovers) <-chan struct{} {
	waited := make(chan struct{})
	go func() {
		handed.wait()
		close(waited)
	}()
	return waited
}

var relayItem = contracts.Envelope{EventID: "evt-relay", DedupeKey: "relay"}

func TestARoleSendsRelayEndsWithItsPass(t *testing.T) {
	t.Parallel()
	t.Run("a keep still owed its acknowledgement", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			claims := &countedClaims{roleClaimStub: liveClaim("ses_holder")}
			deps, sender, handed := roleRelayRig(claims)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			defer func() {
				select {
				case sender.stored <- nil:
				default:
				}
			}()
			keep := &roleForward{keptFor: "issue.T-1.reviewer", resolvedAt: time.Now()}
			answer := keep.keep(ctx, deps, sender, relayItem, handed)
			cancel()
			waited := waitedFor(handed)
			synctest.Wait()
			select {
			case <-waited:
			default:
				t.Fatal("the pass's wait still waited for a keep acknowledgement owed after its pass ended")
			}
			if err := <-answer; !errors.Is(err, context.Canceled) {
				t.Fatalf("a keep whose pass ended before its acknowledgement answered %v, want the pass's end", err)
			}
			sender.stored <- nil
			synctest.Wait()
			if got := claims.reads.Load(); got != 0 {
				t.Fatalf("an acknowledgement that arrived after its pass ended read %d role claim(s) for a handover, want none", got)
			}
		})
	})
	t.Run("a forward still owed its acknowledgement", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			claims := &countedClaims{roleClaimStub: liveClaim("ses_holder")}
			deps, sender, handed := roleRelayRig(claims)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			defer func() {
				select {
				case sender.stored <- nil:
				default:
				}
			}()
			forward := &roleForward{holder: "ses_holder", resolvedAt: time.Now()}
			answer := forward.forward(ctx, deps, sender, relayItem, handed)
			cancel()
			waited := waitedFor(handed)
			synctest.Wait()
			select {
			case <-waited:
			default:
				t.Fatal("the pass's wait still waited for a forward acknowledgement owed after its pass ended")
			}
			if err := <-answer; !errors.Is(err, context.Canceled) {
				t.Fatalf("a forward whose pass ended before its acknowledgement answered %v, want the pass's end", err)
			}
		})
	})
	t.Run("an acknowledgement in before the relay read it, after its pass ended", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			claims, letGo := heldClaims()
			defer letGo()
			deps, sender, handed := roleRelayRig(claims)
			ctx, cancel := context.WithCancel(context.Background())
			sender.stored <- nil
			cancel()
			keep := &roleForward{keptFor: "issue.T-1.reviewer", resolvedAt: time.Now()}
			answer := keep.keep(ctx, deps, sender, relayItem, handed)
			waited := waitedFor(handed)
			synctest.Wait()
			if got := claims.reads.Load(); got != 0 {
				t.Fatalf("a keep whose pass had ended read %d role claim(s) for a handover, want none", got)
			}
			<-waited
			if err := <-answer; !errors.Is(err, context.Canceled) {
				t.Fatalf("a keep acknowledged after its pass ended answered %v, want the pass's end, so that its event is sent again", err)
			}
		})
	})
	t.Run("a handover entered before its pass ended", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			claims, letGo := heldClaims()
			defer letGo()
			deps, sender, handed := roleRelayRig(claims)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			keep := &roleForward{keptFor: "issue.T-1.reviewer", resolvedAt: time.Now()}
			answer := keep.keep(ctx, deps, sender, relayItem, handed)
			sender.stored <- nil
			<-claims.entered
			cancel()
			waited := waitedFor(handed)
			synctest.Wait()
			select {
			case <-waited:
				t.Fatal("the pass's wait returned while the handover behind its keep still ran")
			default:
			}
			letGo()
			synctest.Wait()
			select {
			case <-waited:
			default:
				t.Fatal("the pass's wait did not return after the handover behind its keep returned")
			}
			if err := <-answer; !errors.Is(err, context.Canceled) {
				t.Fatalf("a keep whose handover its pass's end cut answered %v, want the pass's end, so that its event is sent again", err)
			}
		})
	})
}

func TestASendPassWaitsForAKeepHandoverEnteredBeforeItsEnd(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		claims, letGo := heldClaims()
		defer letGo()
		deps, sender, _ := roleRelayRig(claims)
		sender.stored <- nil
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		keep := &roleForward{keptFor: "issue.T-1.reviewer", resolvedAt: time.Now()}
		chains := []*chain{{owner: "issue.T-1", sends: []*chainSend{{
			event: &batchEvent{},
			dest:  destination{subject: "notifications.role.issue.T-1.reviewer", forward: keep},
		}}}}
		var hold fence
		passed := make(chan struct{})
		go func() {
			sendChains(ctx, deps, hold, uuid.Nil, sender, chains, func(string) {})
			close(passed)
		}()
		<-claims.entered
		cancel()
		synctest.Wait()
		select {
		case <-passed:
			t.Fatal("the send pass returned while the handover behind its keep still ran")
		default:
		}
		letGo()
		synctest.Wait()
		select {
		case <-passed:
		default:
			t.Fatal("the send pass did not return after the handover behind its keep returned")
		}
	})
}
