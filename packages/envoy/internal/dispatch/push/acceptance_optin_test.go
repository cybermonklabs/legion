package push

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestSenderNotifiesAWaitStartedAfterOptInBeforeItsFirstPass(t *testing.T) {
	t.Parallel()
	f := newSenderTest(t)
	f.ask("Already waiting before opt-in?")
	f.device(canonical, 0)
	want := f.ask("Started waiting after opt-in?")

	f.pass()
	got := f.requests(1)
	if tag := readNotification(t, got[0]).Notification.Tag; tag != "ask-"+want {
		t.Fatalf("sent %q, want the wait that started after opt-in (%s)", tag, want)
	}
}

func TestFirstEnrollmentKeepsItsBaselineAcrossAConcurrentSenderPass(t *testing.T) {
	t.Parallel()
	f := newSenderTest(t)
	f.ask("Already waiting before opt-in?")
	device := f.newSubscription(canonical, 0)

	ctx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	reached, release := make(chan struct{}), make(chan struct{})
	cfg := f.config()
	read := cfg.WaitingPairs
	cfg.WaitingPairs = func(ctx context.Context, q store.Queryer, logins []string, now time.Time) ([]WaitingPair, error) {
		close(reached)
		select {
		case <-release:
			return read(ctx, q, logins, now)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	compared := make(chan error, 1)
	go func() {
		_, err := NewSender(cfg).reconcile(ctx, f.clock.Now())
		compared <- err
	}()
	testwait.Receive(t, "sender reads the empty subscription set", reached)

	enrolled := make(chan struct{})
	var enrollmentErr error
	go func() {
		enrollmentErr = f.storeDevice(ctx, device)
		close(enrolled)
	}()
	// With both locks, enrollment must be queued. Without either lock, let it commit
	// while the sender still holds its old list, so the comparison deletes its baseline.
	testwait.Until(t, "enrollment queued or committed", func() (bool, bool) {
		select {
		case <-enrolled:
			return true, true
		default:
		}
		var waiting bool
		checkTest(t, f.db.QueryRow(ctx, `select exists (
			select from pg_locks where locktype = 'advisory' and not granted
			and database = (select oid from pg_database where datname = current_database())
		)`).Scan(&waiting))
		return waiting, waiting
	})
	close(release)
	checkTest(t, testwait.Receive(t, "sender completed its comparison", compared))
	testwait.Receive(t, "first enrollment committed", enrolled)
	checkTest(t, enrollmentErr)

	f.pass()
	f.requests(0)
	later := f.ask("Started waiting after opt-in?")
	f.pass()
	got := readNotification(t, f.requests(1)[0]).Notification.Tag
	if got != "ask-"+later {
		t.Fatalf("notification tag = %q, want the later wait %s", got, later)
	}
}
