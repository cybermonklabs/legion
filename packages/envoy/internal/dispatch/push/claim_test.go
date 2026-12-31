package push

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/platform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/push/pushstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/roles"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/peoplestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func (f *senderTest) signOut(sessions *peoplestore.PgSessionStore, generation int64) func() *httptest.ResponseRecorder {
	f.t.Helper()
	signing := auth.SingleSigningKey("push-test-signing-key")
	people := peoplestore.NewPgPeopleStore(f.db, signing, nil)
	browser := identity.CookieIdentity{SigningKey: signing, Sessions: sessions, RecordRequest: people.RecordRequest}
	database, broker := &store.Store{Pool: f.db}, events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Events: broker, Identity: browser})
	f.t.Cleanup(func() { checkTest(f.t, docstest.Shutdown(f.t, context.WithoutCancel(f.ctx), documents)) })
	ctx, cancel := context.WithCancel(f.ctx)
	app, err := routes.BuildAppContext(routes.AppContextOptions{
		SigningKey: signing, People: people, Sessions: sessions, Identity: browser, Store: database,
		Events: broker, Docs: documents, Lifetime: ctx, ServerURL: canonical,
	})
	if err != nil {
		cancel()
		f.t.Fatal(err)
	}
	handler, background := routes.New(app, api.Register, roles.All)
	f.t.Cleanup(func() { cancel(); testwait.Returns(f.t, "router background stopped", background.Wait) })
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(subscriberLogin, generation, signing, true))
	checkTest(f.t, err)
	return func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, canonical+"/auth/logout", nil)
		req.Header.Set("Origin", canonical)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.AddCookie(cookie)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response
	}
}

func blockedSends(cfg *Config) (sending <-chan struct{}, release func()) {
	base := cfg.Client.Transport
	reached, released := make(chan struct{}, 1), make(chan struct{})
	cfg.Client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		reached <- struct{}{}
		<-released
		return base.RoundTrip(req.WithContext(context.WithoutCancel(req.Context())))
	})}
	return reached, sync.OnceFunc(func() { close(released) })
}

func (f *senderTest) sendDueIn(cfg Config, pairs []WaitingPair, unblock func()) (ended <-chan struct{}, err *error) {
	done, result := make(chan struct{}), new(error)
	go func() {
		defer close(done)
		_, *result = NewSender(cfg).sendDue(f.ctx, pairs)
	}()
	f.t.Cleanup(func() {
		unblock()
		testwait.Receive(f.t, "the sender's pass ended", done)
	})
	return done, result
}

type lateClaimReply struct {
	clock   *clocktest.Fake
	by      time.Duration
	claimed atomic.Bool
}

type lateClaimReplyKey struct{}

func (l *lateClaimReply) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	switch {
	case strings.Contains(data.SQL, "returning next_attempt_at"):
		l.claimed.Store(true)
	case strings.EqualFold(strings.TrimSpace(data.SQL), "commit") && l.claimed.CompareAndSwap(true, false):
		return context.WithValue(ctx, lateClaimReplyKey{}, true)
	}
	return ctx
}

func (l *lateClaimReply) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if late, _ := ctx.Value(lateClaimReplyKey{}).(bool); late {
		l.clock.Advance(l.by)
	}
}

func TestASignOutDoesNotWaitForAPushInFlight(t *testing.T) {
	t.Parallel()
	f := newSenderTest(t)
	database := &store.Store{Pool: f.db}
	signingOut := storetest.SingleConnection(t, database)
	sessions := peoplestore.NewPgSessionStore(signingOut.Pool)
	var signOutPID uint32
	checkTest(t, signingOut.Pool.QueryRow(f.ctx, `select pg_backend_pid()`).Scan(&signOutPID))
	generation, err := sessions.EnsureSession(f.ctx, subscriberLogin)
	checkTest(t, err)
	f.device(canonical, generation)
	f.pass()
	f.ask("Still sending when the person signs out?")
	f.reconcile()
	signOut := f.signOut(sessions, generation)
	cfg := f.config()
	cfg.DB = storetest.SingleConnection(t, database).Pool
	var senderPID uint32
	checkTest(t, cfg.DB.QueryRow(f.ctx, `select pg_backend_pid()`).Scan(&senderPID))
	sending, release := blockedSends(&cfg)
	sent, sendErr := f.sendDueIn(cfg, f.waiting, release)
	testwait.Receive(t, "the push reached the push service", sending)
	signedOut := make(chan *httptest.ResponseRecorder, 1)
	go func() { signedOut <- signOut() }()
	response, answered := storetest.WaitForQueuedBehindBackend(t, database, senderPID, signOutPID, signedOut)
	if !answered {
		t.Fatal("the sign-out queued behind the push while its send was in flight")
	}
	if response.Code != http.StatusOK {
		t.Fatalf("POST /auth/logout = %d: %s", response.Code, response.Body.String())
	}
	release()
	testwait.Receive(t, "the sender's pass ended", sent)
	checkTest(t, *sendErr)
}

func TestTwoSendersSendAClaimedDeliveryOnce(t *testing.T) {
	t.Parallel()
	f := newSenderTest(t)
	f.device(canonical, 0)
	f.pass()
	f.ask("Sent once by two senders?")
	f.reconcile()
	late := f.config()
	read, resumed := make(chan struct{}, 1), make(chan struct{})
	resume := sync.OnceFunc(func() { close(resumed) })
	late.ConfirmMembership = func(context.Context, string) error {
		read <- struct{}{}
		<-resumed
		return nil
	}
	first := f.config()
	sending, release := blockedSends(&first)
	lateDone, lateErr := f.sendDueIn(late, f.waiting, resume)
	testwait.Receive(t, "the late sender read the delivery as due", read)
	firstDone, firstErr := f.sendDueIn(first, f.waiting, release)
	testwait.Receive(t, "the first sender reached the push service", sending)
	resume()
	testwait.Receive(t, "the late sender's pass ended", lateDone)
	checkTest(t, *lateErr)
	f.requests(0)
	release()
	testwait.Receive(t, "the first sender's pass ended", firstDone)
	checkTest(t, *firstErr)
	f.requests(1)
	if n := f.number(`select count(*) from push_deliveries where sent_at is not null`); n != 1 {
		t.Fatalf("sent deliveries = %d, want 1", n)
	}
}

func TestASenderThatWaitedOnAClaimLeavesItStanding(t *testing.T) {
	t.Parallel()
	f := newSenderTest(t)
	f.device(canonical, 0)
	f.pass()
	f.ask("Still claimed after another sender waited?")
	f.reconcile()
	first := f.config()
	checking, checked := make(chan int32, 1), make(chan struct{})
	check := sync.OnceFunc(func() { close(checked) })
	first.AskWaitsOn = func(ctx context.Context, q store.Queryer, askID, login string, now time.Time) (bool, error) {
		var backend int32
		err := q.QueryRow(ctx, `select pg_backend_pid()`).Scan(&backend)
		checking <- backend
		if err != nil {
			return false, err
		}
		<-checked
		return platform.AskWaitsOn(ctx, q, askID, login, now)
	}
	sending, release := blockedSends(&first)
	firstDone, firstErr := f.sendDueIn(first, f.waiting, func() { check(); release() })
	holder := testwait.Receive(t, "the first sender holds the delivery's locks", checking)
	other := f.config()
	other.DB = storetest.SingleConnection(t, &store.Store{Pool: f.db}).Pool
	reading := make(chan int32, 1)
	other.WaitingPairs = func(ctx context.Context, q store.Queryer, _ []string, _ time.Time) ([]WaitingPair, error) {
		var backend int32
		err := q.QueryRow(ctx, `select pg_backend_pid()`).Scan(&backend)
		reading <- backend
		return nil, err
	}
	otherDone, otherErr := f.sendDueIn(other, nil, check)
	waiter := testwait.Receive(t, "the other sender read on its one connection", reading)
	testwait.Until(t, "the other sender queues behind the first", func() (bool, bool) {
		select {
		case <-firstDone:
			t.Fatalf("first pass ended before the wait: %v", *firstErr)
		case <-otherDone:
			t.Fatalf("other pass ended before the wait: %v", *otherErr)
		default:
		}
		queued := f.number(`select count(*) from pg_stat_activity where pid = $1 and $2 = any(pg_blocking_pids(pid))`, waiter, holder) == 1
		return queued, queued
	})
	check()
	testwait.Receive(t, "the first sender reached the push service", sending)
	testwait.Receive(t, "the other sender's pass ended", otherDone)
	checkTest(t, *otherErr)
	release()
	testwait.Receive(t, "the first sender's pass ended", firstDone)
	checkTest(t, *firstErr)
	f.requests(1)
	if n := f.number(`select count(*) from push_deliveries where sent_at is not null`); n != 1 {
		t.Fatalf("sent deliveries = %d, want 1", n)
	}
}

func TestAClaimWhoseCommitAnswersPastTheSendsWindowSendsNothing(t *testing.T) {
	t.Parallel()
	f := newSenderTest(t)
	f.device(canonical, 0)
	f.pass()
	f.ask("Claimed too late to send?")
	f.reconcile()
	cfg := f.config()
	late := requestTimeout + time.Second
	cfg.DB = storetest.Traced(t, f.db, &lateClaimReply{clock: f.clock, by: late}, nil)
	claimedAt := f.clock.Now()
	_, err := NewSender(cfg).sendDue(f.ctx, f.waiting)
	checkTest(t, err)
	f.requests(0)
	var attempts int
	var failed bool
	var due time.Time
	checkTest(t, f.db.QueryRow(f.ctx, `select d.attempts, s.last_failure_at is not null, d.next_attempt_at from push_deliveries d join push_subscriptions s on s.endpoint = d.endpoint and s.login = d.login`).Scan(&attempts, &failed, &due))
	if until := claimedAt.Add(claimLapse); attempts != 0 || failed || !due.Equal(until) {
		t.Fatalf("attempts=%d failure=%t due=%s; want 0, false, %s", attempts, failed, due, until)
	}
	f.clock.Advance(claimLapse - late - time.Microsecond)
	f.send()
	f.requests(0)
	f.clock.Advance(time.Microsecond)
	f.send()
	f.requests(1)
}

func TestASendHasItsFullTimeOnTheSendersClock(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		late, takes time.Duration
		sent        bool
	}{
		{"answered just in time", 0, requestTimeout - time.Microsecond, true},
		{"answered just in time after a late claim", requestTimeout - time.Microsecond, requestTimeout - time.Microsecond, true},
		{"not answered in time", 0, requestTimeout, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := newSenderTest(t)
			f.device(canonical, 0)
			f.pass()
			f.ask("Sent within its time?")
			f.reconcile()
			cfg := f.config()
			cfg.DB = storetest.Traced(t, f.db, &lateClaimReply{clock: f.clock, by: row.late}, nil)
			base := cfg.Client.Transport
			cfg.Client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				f.clock.Advance(row.takes)
				if err := req.Context().Err(); err != nil {
					return nil, err
				}
				return base.RoundTrip(req)
			})}
			_, err := NewSender(cfg).sendDue(f.ctx, f.waiting)
			checkTest(t, err)
			var sent, failed bool
			var attempts int
			checkTest(t, f.db.QueryRow(f.ctx, `select d.sent_at is not null, d.attempts, s.last_failure_at is not null from push_deliveries d join push_subscriptions s on s.endpoint = d.endpoint and s.login = d.login`).Scan(&sent, &attempts, &failed))
			wantAttempts := 1
			if row.sent {
				wantAttempts = 0
			}
			if sent != row.sent || failed == row.sent || attempts != wantAttempts {
				t.Fatalf("sent=%t failure=%t attempts=%d; want %t, %t, %d", sent, failed, attempts, row.sent, !row.sent, wantAttempts)
			}
		})
	}
}

func TestASendWhoseDeliveryIsFoundAgainLeavesTheNewDeliveryToBeSent(t *testing.T) {
	t.Parallel()
	for _, claimedAgain := range []bool{false, true} {
		t.Run(fmt.Sprintf("the new delivery is claimed until the same moment %t", claimedAgain), func(t *testing.T) {
			t.Parallel()
			f := newSenderTest(t)
			f.device(canonical, 0)
			f.pass()
			ask := f.ask("Found again during the send?")
			f.reconcile()
			until := f.clock.Now().Add(claimLapse)
			cfg := f.config()
			base := cfg.Client.Transport
			var due time.Time
			cfg.Client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				response, err := base.RoundTrip(req)
				f.answer(ask)
				f.reconcile()
				f.exec(`update asks set state = 'open', answer = null where id = $1`, ask)
				f.clock.Advance(time.Microsecond)
				f.reconcile()
				due = f.clock.Now()
				if claimedAgain {
					due = until
					f.exec(`update push_deliveries set next_attempt_at = $2 where ask_id = $1`, ask, due)
				}
				return response, err
			})}
			_, err := NewSender(cfg).sendDue(f.ctx, f.waiting)
			checkTest(t, err)
			f.requests(1)
			var sent bool
			var attempts int
			var next time.Time
			checkTest(t, f.db.QueryRow(f.ctx, `select sent_at is not null, attempts, next_attempt_at from push_deliveries where ask_id = $1`, ask).Scan(&sent, &attempts, &next))
			if sent || attempts != 0 || !next.Equal(due) {
				t.Fatalf("the new delivery after the old send's record: sent=%t attempts=%d due=%s; want false, 0, %s", sent, attempts, next, due)
			}
			if claimedAgain {
				f.clock.Advance(claimLapse)
			}
			f.send()
			f.requests(2)
			if n := f.number(`select count(*) from push_deliveries where ask_id = $1 and sent_at is not null`, ask); n != 1 {
				t.Fatalf("sent deliveries = %d, want 1", n)
			}
		})
	}
}

func TestASendWhoseDeviceRegistersAgainLeavesTheNewRegistrationItsPush(t *testing.T) {
	t.Parallel()
	rekeyed := func(f *senderTest, device pushstore.Subscription) pushstore.Subscription {
		again := f.service.Rekey(f.t, device.Endpoint)
		device.P256dh, device.Auth = base64.RawURLEncoding.EncodeToString(again.P256dh), base64.RawURLEncoding.EncodeToString(again.Auth)
		return device
	}
	for _, again := range []struct {
		name     string
		register func(*senderTest, pushstore.Subscription) pushstore.Subscription
		readsOld bool
	}{
		{"in a newer session", func(_ *senderTest, d pushstore.Subscription) pushstore.Subscription { d.SessionGeneration++; return d }, true},
		{"with new keys", rekeyed, false},
	} {
		for _, status := range []int{http.StatusCreated, http.StatusGone} {
			t.Run(fmt.Sprintf("%s, the old send answered %d", again.name, status), func(t *testing.T) {
				t.Parallel()
				f := newSenderTest(t)
				device := f.device(canonical, 0)
				f.pass()
				f.ask("Registered again during the send?")
				f.reconcile()
				f.service.SetStatus(status)
				cfg := f.config()
				base := cfg.Client.Transport
				var registered pushstore.Subscription
				cfg.Client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					response, err := base.RoundTrip(req)
					registered = again.register(f, device)
					f.put(registered)
					return response, err
				})}
				_, err := NewSender(cfg).sendDue(f.ctx, f.waiting)
				checkTest(t, err)
				f.requests(1)
				delivered := status == http.StatusCreated && again.readsOld
				var sent, stamped bool
				var attempts int
				checkTest(t, f.db.QueryRow(f.ctx, `select d.sent_at is not null,d.attempts,s.last_success_at is not null or s.last_failure_at is not null from push_deliveries d join push_subscriptions s on s.endpoint=d.endpoint and s.login=d.login where s.p256dh=$1 and s.auth=$2 and s.session_generation=$3`, registered.P256dh, registered.Auth, registered.SessionGeneration).Scan(&sent, &attempts, &stamped))
				if sent != delivered || attempts != 0 || stamped {
					t.Fatalf("sent=%t attempts=%d stamped=%t; want %t, 0, false", sent, attempts, stamped, delivered)
				}
				f.service.SetStatus(http.StatusCreated)
				f.clock.Advance(claimLapse - time.Microsecond)
				f.send()
				f.requests(1)
				f.clock.Advance(time.Microsecond)
				f.send()
				if delivered {
					f.requests(1)
				} else {
					f.requests(2)
				}
			})
		}
	}
}
