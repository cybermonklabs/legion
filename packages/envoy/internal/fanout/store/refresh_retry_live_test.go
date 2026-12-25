//go:build natslive

package store_test

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func ownerOnFake(t *testing.T, w *world, p uint32, holder string) (*store.Owner, *testnats.Proxy, *clocktest.Fake) {
	t.Helper()
	fake := clocktest.New(time.Now())
	cfg := config(p, holder)
	cfg.Clock = fake
	owner, _, proxy := w.acquire(t, 0, cfg)
	return owner, proxy, fake
}

func refresh(t *testing.T, owner *store.Owner) <-chan error {
	t.Helper()
	refreshed := make(chan error, 1)
	go func() { refreshed <- owner.RefreshFences(noDeadline(t)) }()
	return refreshed
}

func awaitRefreshWait(t *testing.T, fake *clocktest.Fake, refreshed <-chan error) time.Time {
	t.Helper()
	var ended error
	done := false
	armed := testwait.Until(t, "the refresh's wait after a write or read with no answer", func() ([]time.Time, bool) {
		select {
		case ended = <-refreshed:
			done = true
			return nil, true
		default:
		}
		armed := fake.Armed()
		return armed, len(armed) > 0
	})
	if done {
		t.Fatalf("the refresh ended with %v before it waited to read its fence again", ended)
	}
	return armed[0]
}

// A fence refresh whose copy-fence store landed and whose answer the connection lost does not
// stop its owner, which R8 stops only at a refusal: it lets its locks go, waits a retry interval on
// the owner's clock, reads the fence at its leader, finds its own new version there, and goes on
// with no second store, so the fence holds the activation's version and the refresh's alone.
func TestARefreshWhoseStoreLandedWithNoAnswerReadsItsOwnVersionAndGoesOn(t *testing.T) {
	w := startWorld(t)
	const p = 1
	owner, proxy, fake := ownerOnFake(t, w, p, holderA)
	lost := proxy.LoseAnswers(native.CopyFenceSubject(p), "", 1, 0)
	refreshed := refresh(t, owner)
	testwait.Receive(t, "the copy-fence store's answer to be lost", lost.Lost())
	fake.Set(awaitRefreshWait(t, fake, refreshed))
	if err := testwait.Receive(t, "the refresh", refreshed); err != nil || owner.Err() != nil {
		t.Fatalf("the refresh whose landed store lost its answer = %v, owner's stop %v; want it done with the owner running", err, owner.Err())
	}
	versions := w.requireVersions(t, bus.Stream, native.CopyFenceSubject(p), owner.Term(), owner.Term())
	if got := owner.CopyFence().Seq; got != versions[1].seq {
		t.Fatalf("the owner writes under the copy fence at %d, want the refresh's version at %d", got, versions[1].seq)
	}
}

// A fence refresh whose copy-fence store never reached the stream, its send dropped on the way, and
// so drew no answer, waits a retry interval, reads the fence at its leader, finds the version it
// holds still the newest, and stores the new version once more, under the same condition: the fence
// holds the activation's version and the refresh's, and the owner runs.
func TestARefreshWhoseStoreDidNotLandStoresItOnceMore(t *testing.T) {
	w := startWorld(t)
	const p = 1
	owner, proxy, fake := ownerOnFake(t, w, p, holderA)
	dropped := proxy.Withhold(native.CopyFenceSubject(p), "")
	refreshed := refresh(t, owner)
	testwait.Receive(t, "the copy-fence store to leave the owner", dropped.Held())
	dropped.Drop()
	fake.Set(awaitRefreshWait(t, fake, refreshed))
	if err := testwait.Receive(t, "the refresh", refreshed); err != nil || owner.Err() != nil {
		t.Fatalf("the refresh whose dropped store drew no answer = %v, owner's stop %v; want it done with the owner running", err, owner.Err())
	}
	versions := w.requireVersions(t, bus.Stream, native.CopyFenceSubject(p), owner.Term(), owner.Term())
	if got := owner.CopyFence().Seq; got != versions[1].seq {
		t.Fatalf("the owner writes under the copy fence at %d, want the refresh's version at %d", got, versions[1].seq)
	}
}

// A fence refresh whose copy-fence store drew no answer, and whose read after its wait finds
// another holder's version on the fence, a takeover's at a higher term, takes that as a fence
// refusal and stops its owner.
func TestARefreshThatFindsAnotherHoldersVersionAfterAStoreWithNoAnswerStops(t *testing.T) {
	w := startWorld(t)
	const p = 1
	owner, proxy, fake := ownerOnFake(t, w, p, holderA)
	lost := proxy.LoseAnswers(native.CopyFenceSubject(p), "", 1, 0)
	refreshed := refresh(t, owner)
	testwait.Receive(t, "the copy-fence store's answer to be lost", lost.Lost())
	wait := awaitRefreshWait(t, fake, refreshed)
	b, _, _ := w.contender(t, 1, config(p, holderB))
	takeKey(t, b)
	if err := b.InstallCopyFence(testnats.Context(t)); err != nil {
		t.Fatalf("B's copy-fence install: %v", err)
	}
	fake.Set(wait)
	err := testwait.Receive(t, "the refresh", refreshed)
	if err == nil || owner.Err() == nil || !errors.Is(err, store.ErrSuperseded) {
		t.Fatalf("the refresh that read B's version after a store with no answer = %v, owner's stop %v; want the owner stopped superseded", err, owner.Err())
	}
}
