package push

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

type stalledDB struct {
	*store.Pool
	stall    func()
	compared func()
}

func (d stalledDB) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	d.stall()
	return d.Pool.BeginTx(ctx, options)
}

func (d stalledDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	d.compared()
	return d.Pool.Exec(ctx, sql, args...)
}

func (f *senderTest) takeHold() *duty.Hold {
	f.t.Helper()
	options := holdOptions
	options.Clock = clocktest.New(f.clock.Now())
	hold, err := duty.TryHold(f.ctx, f.db, holdName, uuid.New(), options)
	checkTest(f.t, err)
	if hold == nil {
		f.t.Fatal("the push sender hold is not free")
	}
	return hold
}

func TestACompareThatReadItsTimeBeforeAStallLeavesTheNewerWait(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		enrolled bool
		during   func(f *senderTest)
		pushes   int
	}{
		{"a successor sent the push of the wait", true, func(f *senderTest) {
			f.exec(`update duty_holds set expires_at = clock_timestamp() - interval '1 second' where name = $1`, holdName)
			f.takeHold()
			f.pass()
			f.requests(1)
		}, 1},
		{"a person enrolled a first device while the ask waited", false, func(f *senderTest) {
			f.device(canonical, 0)
		}, 0},
	} {
		for _, resumes := range []bool{false, true} {
			name := c.name + ", and the stalled compare never resumes"
			if resumes {
				name = c.name + ", and the stalled compare resumes"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				f := newSenderTest(t)
				if c.enrolled {
					f.device(canonical, 0)
					f.pass()
				}
				id := f.ask("Does the snooze end during the stall?")
				f.exec(`insert into user_ask_snooze (login, ask_id, snoozed_until) values ($1, $2, $3)`, subscriberLogin, id, f.clock.Now().Add(time.Millisecond))
				former := f.takeHold()
				during := sync.OnceFunc(func() {
					f.clock.Advance(10 * time.Second)
					if n := f.number(`select count(*) from user_ask_snooze where ask_id = $1 and snoozed_until < clock_timestamp()`, id); n != 1 {
						t.Fatal("the snooze has not ended on the database's clock")
					}
					c.during(f)
					if n := f.number(`select count(*) from push_waits where ask_id = $1`, id); n != 1 {
						t.Fatalf("%d waits are recorded during the stall, want 1", n)
					}
				})
				if resumes {
					ctx, cancel := context.WithCancel(f.ctx)
					defer cancel()
					cfg := f.config()
					cfg.DB = stalledDB{Pool: f.db, stall: during, compared: cancel}
					NewSender(cfg).runHeld(ctx, former)
				} else {
					during()
				}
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
			client := *cfg.Client
			client.Transport = duringSend{client.Transport, sync.OnceFunc(func() {
				go func() {
					_, err := NewSender(f.config()).sendDue(f.ctx, waiting)
					second <- err
				}()
				testwait.WithinPolling(t, 2*time.Second, 10*time.Millisecond, "the second sender to wait for the first one's subscription", func() bool {
					return f.number(`select count(*) from pg_stat_activity where datname = current_database() and `+lockwaittest.Waiting+` and query like '%push_subscriptions%for no key update%'`) == 1
				})
			})}
			cfg.Client = &client
			_, err := NewSender(cfg).sendDue(f.ctx, waiting)
			checkTest(t, err)
			checkTest(t, testwait.Receive(t, "the second sender's pass", second))
			f.requests(1)
		})
	}
}
