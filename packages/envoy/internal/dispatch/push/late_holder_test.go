package push

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type stalledDB struct {
	*store.Pool
	stall func()
}

func (d stalledDB) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	tx, err := d.Pool.BeginTx(ctx, options)
	return stalledTx{tx, d.stall}, err
}

type stalledTx struct {
	pgx.Tx
	stall func()
}

func (tx stalledTx) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	tx.stall()
	return tx.Tx.SendBatch(ctx, batch)
}

func TestACompareThatStallsBeforeItsLockLeavesTheNewerWait(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		enrolled bool
		during   func(f *senderTest)
		pushes   int
	}{
		{"a successor sent the push of the wait", true, func(f *senderTest) {
			f.pass()
			f.requests(1)
		}, 1},
		{"a person enrolled a first device while the ask waited", false, func(f *senderTest) {
			f.device(canonical, 0)
		}, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newSenderTest(t)
			if c.enrolled {
				f.device(canonical, 0)
				f.pass()
			}
			id := f.ask("Does the snooze end during the stall?")
			f.exec(`insert into user_ask_snooze (login, ask_id, snoozed_until) values ($1, $2, $3)`, subscriberLogin, id, f.clock.Now().Add(time.Millisecond))
			cfg := f.config()
			cfg.DB = stalledDB{f.db, func() {
				f.clock.Advance(10 * time.Second)
				if n := f.number(`select count(*) from user_ask_snooze where ask_id = $1 and snoozed_until < clock_timestamp()`, id); n != 1 {
					t.Fatal("the snooze has not ended on the database's clock")
				}
				c.during(f)
				if n := f.number(`select count(*) from push_waits where ask_id = $1`, id); n != 1 {
					t.Fatalf("%d waits are recorded during the stall, want 1", n)
				}
			}}
			_, err := NewSender(cfg).reconcile(f.ctx)
			checkTest(t, err)
			if n := f.number(`select count(*) from push_waits where ask_id = $1`, id); n != 1 {
				t.Errorf("%d waits stand after the stall, want the newer one", n)
			}
			f.clock.Advance(comparePeriod)
			f.pass()
			if n := len(f.service.Requests()); n != c.pushes {
				t.Errorf("the person got %d pushes, want %d", n, c.pushes)
			}
		})
	}
}

func TestASenderThatWaitedForAnotherSendReadsItsResult(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusCreated, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			f := newSenderTest(t)
			f.device(canonical, 0)
			f.pass()
			f.ask("Is this ask pushed once?")
			f.reconcile()
			f.service.SetStatus(status)
			waiting := f.waiting
			second := make(chan error, 1)
			cfg := f.config()
			recheck := cfg.AskWaitsOn
			cfg.AskWaitsOn = func(ctx context.Context, q store.Queryer, ask, login string, now time.Time) (bool, error) {
				go func() {
					_, err := NewSender(f.config()).sendDue(f.ctx, waiting)
					second <- err
				}()
				testwait.Until(t, "the second sender to wait for the first one's subscription", func() (int, bool) {
					n, err := storetest.CountLockWaits(f.ctx, &store.Store{Pool: f.db}, `%push_subscriptions%for no key update%`)
					checkTest(t, err)
					return n, n == 1
				})
				return recheck(ctx, q, ask, login, now)
			}
			_, err := NewSender(cfg).sendDue(f.ctx, waiting)
			checkTest(t, err)
			checkTest(t, testwait.Receive(t, "the second sender's pass", second))
			f.requests(1)
		})
	}
}
