package people_test

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/login/people"
)

func TestUnstartedContactCannotDelayContactLoss(t *testing.T) {
	t.Parallel()
	a := applyFixture(t, true)
	apply(t, a, 10, accessList(t, false))
	execute(t, a.store.Pool, `update dispatch_access_state set contact_at = clock_timestamp() - interval '601 seconds', begun_contact_at = clock_timestamp() - interval '601 seconds'`)
	stopped := errors.New("closure could not begin")
	a.store.StartCuts = func(context.Context, []int64) error { return stopped }
	p := pending(t, a)
	held := accessList(t, false, "held@example.com")
	if _, err := a.store.Apply(t.Context(), p, answerFor(t, a, p, 11, held), a.keys); !errors.Is(err, stopped) {
		t.Fatalf("apply without starting closure = %v, want the closure error", err)
	}
	if readApplied(t, a).Usable {
		t.Fatal("unstarted contact extended the expired admission deadline")
	}
	cuts, err := a.store.ExpireContact(t.Context())
	if !errors.Is(err, stopped) || len(cuts) != 1 {
		t.Fatalf("expiry with newer unstarted contact = %v, %v, want one durable contact-loss cut and the closure error", cuts, err)
	}
	if count := scalar[int](t, a.store.Pool, `select count(*) from nats_cuts where kind = $1`, people.KindContact); count != 1 {
		t.Fatalf("expiry stored %d contact-loss cuts, want one", count)
	}
	a.store.StartCuts = func(context.Context, []int64) error { return nil }
	if err := a.store.ResumeCuts(t.Context()); err != nil {
		t.Fatal(err)
	}
	lost := readApplied(t, a)
	if lost.Usable {
		t.Fatal("the lost contact counts again before Dispatch has answered since its loss")
	}
	apply(t, a, 11, held)
	if back := readApplied(t, a); !back.Usable || back.Epoch <= lost.Epoch {
		t.Fatalf("Dispatch's next answer left the contact at %+v after %+v, want it usable in another epoch", back, lost)
	}
}
