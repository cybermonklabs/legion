package push

import (
	"context"
	"crypto/ecdsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/push/pushstore"
	"github.com/sjawhar/envoy/internal/dispatch/push/webpush"
	"github.com/sjawhar/envoy/internal/dispatch/push/webpush/webpushtest"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	subscriberLogin = "person@example.test"
	canonical       = "https://dispatch.example.test"
	served          = "https://served.example.test"
	former          = "https://former.example.test"
	issueKey        = "PUSH-1"
)

func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.Main(m))
}

type senderTest struct {
	t       *testing.T
	db      *store.Pool
	ctx     context.Context
	service *webpushtest.Service
	clock   *clocktest.Fake
	key     *ecdsa.PrivateKey
	sender  *Sender
	waiting []WaitingPair
}

func newSenderTest(t *testing.T) *senderTest {
	t.Helper()
	db := storetest.Open(t).Pool
	ctx := testwait.Context(t)
	var now time.Time
	checkTest(t, db.QueryRow(ctx, `select clock_timestamp()`).Scan(&now))
	var scalar [32]byte
	scalar[31] = 1
	_, key, err := webpush.ParsePrivateKey(base64.RawURLEncoding.EncodeToString(scalar[:]))
	checkTest(t, err)
	f := &senderTest{t: t, db: db, ctx: ctx, service: webpushtest.New(t), clock: clocktest.New(now), key: key}
	f.exec(`insert into people (email, last_request_at) values ($1, $2)`, subscriberLogin, now)
	f.exec(`insert into projects (key, name, default_assignee) values ('PUSH', 'Push fixture', $1)`, subscriberLogin)
	f.exec(`insert into issues (key, project_key, number, title, created_by, rank) values ($1, 'PUSH', 1, 'Release plan', '{"kind":"user","id":"author"}', 'U')`, issueKey)
	f.sender = NewSender(f.config())
	return f
}

func (f *senderTest) config() Config {
	return Config{
		DB: f.db, Leases: f.db, Clock: f.clock,
		WaitingPairs: func(ctx context.Context, q store.Queryer, logins []string, now time.Time) ([]WaitingPair, error) {
			rows, err := api.WaitingPairs(ctx, q, logins, now)
			out := make([]WaitingPair, len(rows))
			for i, pair := range rows {
				out[i] = WaitingPair{AskID: pair.AskID, Login: pair.Login, ProjectKey: pair.ProjectKey,
					IssueKey: pair.IssueKey, IssueTitle: pair.IssueTitle, DocumentSlug: pair.DocumentSlug,
					DocumentName: pair.DocumentName, Question: pair.Question, AsOf: pair.AsOf}
			}
			return out, err
		},
		Key: f.key, Client: f.service.Client(),
		CanonicalOrigin: canonical, ServedOrigins: []string{served}, FormerOrigins: []string{former}, EndpointOrigins: []string{f.service.URL()},
	}
}

func checkTest(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (f *senderTest) exec(sql string, args ...any) {
	f.t.Helper()
	_, err := f.db.Exec(f.ctx, sql, args...)
	checkTest(f.t, err)
}

func (f *senderTest) number(sql string, args ...any) int {
	f.t.Helper()
	var count int
	checkTest(f.t, f.db.QueryRow(f.ctx, sql, args...).Scan(&count))
	return count
}

func (f *senderTest) ask(question string) string {
	f.t.Helper()
	id := uuid.NewString()
	f.exec(`insert into asks (id, issue_key, author, question) values ($1, $2, '{"kind":"user","id":"author"}', $3)`, id, issueKey, question)
	return id
}

func (f *senderTest) answer(id string) {
	f.t.Helper()
	f.exec(`update asks set state = 'answered', answer = '{"text":"yes"}' where id = $1`, id)
}

func (f *senderTest) device(origin string, generation int64) pushstore.Subscription {
	f.t.Helper()
	s := f.newSubscription(origin, generation)
	f.put(s)
	return s
}

func (f *senderTest) newSubscription(origin string, generation int64) pushstore.Subscription {
	f.t.Helper()
	device := f.service.Subscribe(f.t)
	return pushstore.Subscription{Endpoint: device.Endpoint, Login: subscriberLogin, Origin: origin,
		P256dh: base64.RawURLEncoding.EncodeToString(device.P256dh), Auth: base64.RawURLEncoding.EncodeToString(device.Auth),
		SessionGeneration: generation, DeviceLabel: device.Endpoint}
}

func (f *senderTest) put(s pushstore.Subscription) {
	f.t.Helper()
	checkTest(f.t, f.storeDevice(f.ctx, s))
}

func (f *senderTest) storeDevice(ctx context.Context, s pushstore.Subscription) error {
	return pgx.BeginTxFunc(ctx, f.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		return pushstore.Put(ctx, tx, s, canonical, []string{former},
			func(ctx context.Context, q store.Queryer, login string, now time.Time) ([]string, error) {
				pairs, err := api.WaitingPairs(ctx, q, []string{login}, now)
				if err != nil {
					return nil, err
				}
				ids := make([]string, len(pairs))
				for i, pair := range pairs {
					ids[i] = pair.AskID
				}
				return ids, nil
			})
	})
}

func (f *senderTest) reconcile() {
	f.t.Helper()
	pairs, err := f.sender.reconcile(f.ctx, f.clock.Now())
	checkTest(f.t, err)
	f.waiting = pairs
}

func (f *senderTest) send() {
	f.t.Helper()
	_, err := f.sender.sendDue(f.ctx, f.waiting)
	checkTest(f.t, err)
}

func (f *senderTest) pass() {
	f.t.Helper()
	f.reconcile()
	f.send()
}

func (f *senderTest) requests(n int) []webpushtest.Request {
	f.t.Helper()
	records := f.service.Requests()
	if len(records) != n {
		f.t.Fatalf("push service got %d requests, want %d", len(records), n)
	}
	for _, r := range records {
		checkTest(f.t, r.Err)
	}
	return records
}

func TestSenderSendsOnePushForEachWait(t *testing.T) {
	t.Parallel()
	t.Run("first device with three current waits", func(t *testing.T) {
		f := newSenderTest(t)
		for range 3 {
			f.ask("Already waiting?")
		}
		f.device(canonical, 0)
		f.pass()
		f.requests(0)
		if n := f.number(`select count(*) from push_waits`); n != 3 {
			t.Fatalf("initial wait rows = %d, want 3", n)
		}
		f.ask("New wait?")
		f.pass()
		f.requests(1)
	})
	t.Run("first device with no current waits", func(t *testing.T) {
		f := newSenderTest(t)
		device := f.device(canonical, 0)
		f.pass()
		f.requests(0)
		f.put(device)
		f.ask("New wait?")
		f.pass()
		f.requests(1)
	})
	t.Run("two devices and transient waits", func(t *testing.T) {
		f := newSenderTest(t)
		a := f.device(canonical, 0)
		f.pass()
		b := f.device(canonical, 0)
		id := f.ask("The next wait?")
		transient := f.ask("Starts and is answered between compares?")
		f.answer(transient)
		f.pass()
		got := f.requests(2)
		if got[0].Endpoint == got[1].Endpoint || !slices.Contains([]string{a.Endpoint, b.Endpoint}, got[0].Endpoint) || !slices.Contains([]string{a.Endpoint, b.Endpoint}, got[1].Endpoint) {
			t.Fatalf("both push endpoints should be distinct registered devices")
		}
		f.pass()
		f.requests(2)
		f.answer(id)
		f.exec(`update asks set state = 'open', answer = null where id = $1`, id)
		f.pass()
		f.requests(2)
		f.answer(id)
		f.pass()
		f.exec(`update asks set state = 'open', answer = null where id = $1`, id)
		f.pass()
		f.requests(4)

		f.exec(`insert into comments (ask_id, issue_key, author, body, turn) values ($1, $2, '{"kind":"user","id":"author"}', 'Needs agent', 'agent')`, f.ask("Agent's turn?"), issueKey)
		f.exec(`insert into user_ask_snooze (login, ask_id, snoozed_until) values ($1, $2, $3)`, subscriberLogin, f.ask("Snoozed?"), f.clock.Now().Add(time.Hour))
		f.exec(`insert into issues (key, project_key, number, title, status, created_by, closed_at, rank) values ('PUSH-2', 'PUSH', 2, 'Closed', 'done', '{"kind":"user","id":"author"}', now(), 'V')`)
		f.exec(`insert into asks (issue_key, author, question) values ('PUSH-2', '{"kind":"user","id":"author"}', 'Closed issue?')`)
		f.pass()
		f.requests(4)
	})
}

func TestSenderSendsWhenASnoozeEnds(t *testing.T) {
	t.Parallel()
	f := newSenderTest(t)
	f.device(canonical, 0)
	id := f.ask("Snoozed?")
	start := f.clock.Now()
	f.exec(`insert into user_ask_snooze (login, ask_id, snoozed_until) values ($1, $2, $3)`, subscriberLogin, id, start.Add(30*time.Second))
	f.start(f.config())
	f.clock.AwaitArmedAt(t, "first periodic compare", start.Add(time.Minute))
	f.requests(0)
	f.clock.Advance(time.Minute)
	f.clock.AwaitArmedAt(t, "periodic compare completed", start.Add(2*time.Minute))
	f.requests(1)
}

func TestSenderKeepsADueDeliveryAcrossARestart(t *testing.T) {
	t.Parallel()
	f := newSenderTest(t)
	f.device(canonical, 0)
	f.pass()
	f.ask("Send after restart?")
	f.reconcile()
	f.requests(0)
	f.sender = NewSender(f.config())
	f.pass()
	f.pass()
	f.requests(1)
}

func TestSenderRetriesAFailedPush(t *testing.T) {
	t.Parallel()
	for _, status := range []int{503, 429, 413} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			f := newSenderTest(t)
			f.device(canonical, 0)
			f.pass()
			f.ask("Try again?")
			f.service.SetStatus(status)
			f.pass()
			f.requests(1)
			if status == 413 {
				f.clock.Advance(time.Hour)
				f.pass()
				f.requests(1)
				if n := f.number(`select count(*) from push_subscriptions where last_failure_at is not null`); n != 1 {
					t.Fatalf("recorded failures = %d, want 1", n)
				}
				return
			}
			for attempt, delay := range []time.Duration{1, 2, 4, 8, 16, 32, 64, 128, 256, 300} {
				f.clock.Advance(delay*time.Second - time.Millisecond)
				f.send()
				f.requests(attempt + 1)
				f.clock.Advance(time.Millisecond)
				f.send()
				f.requests(attempt + 2)
			}
			f.service.SetStatus(http.StatusCreated)
			f.clock.Advance(5 * time.Minute)
			f.send()
			f.requests(12)
			if n := f.number(`select count(*) from push_deliveries where sent_at is not null`); n != 1 {
				t.Fatalf("sent deliveries = %d, want 1", n)
			}
			f.ask("Should expire before the next pass?")
			f.reconcile()
			f.clock.Advance(24*time.Hour + time.Second)
			f.send()
			f.requests(12)
			if n := f.number(`select count(*) from push_deliveries where sent_at is null`); n != 0 {
				t.Fatalf("expired deliveries left = %d", n)
			}
		})
	}
}

func TestSenderDeletesAGoneSubscription(t *testing.T) {
	t.Parallel()
	for _, status := range []int{404, 410} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			f := newSenderTest(t)
			f.device(canonical, 0)
			f.pass()
			f.ask("Is the device gone?")
			f.service.SetStatus(status)
			f.pass()
			f.requests(1)
			if n := f.number(`select count(*) from push_subscriptions`); n != 0 {
				t.Fatalf("gone subscriptions left = %d", n)
			}
		})
	}
}

func TestARepeatedPushKeepsItsTagAndTopic(t *testing.T) {
	t.Parallel()
	f := newSenderTest(t)
	f.device(canonical, 0)
	f.pass()
	id := f.ask("Was the first push acknowledged?")
	f.reconcile()
	cfg := f.config()
	ctx, stop := context.WithCancel(f.ctx)
	defer stop()
	base := cfg.Client.Transport
	cfg.Client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		response, err := base.RoundTrip(req)
		stop()
		return response, err
	})}
	_, err := NewSender(cfg).sendDue(ctx, f.waiting)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("the stopped sender should not record the accepted push: %v", err)
	}
	f.requests(1)
	if n := f.number(`select count(*) from push_deliveries where sent_at is null`); n != 1 {
		t.Fatalf("deliveries still due after cancellation = %d, want 1", n)
	}
	f.sender = NewSender(f.config())
	f.pass()
	wantTopic := uuid.MustParse(id)
	for _, r := range f.requests(2) {
		m := readNotification(t, r)
		if m.Notification.Tag != "ask-"+id || r.Header.Get("Topic") != base64.RawURLEncoding.EncodeToString(wantTopic[:]) || r.Header.Get("TTL") != "86400" || r.Header.Get("Urgency") != "high" {
			t.Fatal("retry did not preserve the tag and topic or carry the Web Push headers")
		}
	}
}

func TestSenderSendsNoPushForAWaitThatEnded(t *testing.T) {
	t.Parallel()
	f := newSenderTest(t)
	f.device(canonical, 0)
	f.pass()
	id := f.ask("Answer before send?")
	f.reconcile()
	f.answer(id)
	f.send()
	f.requests(0)
	f.pass()
	if n := f.number(`select count(*) from push_deliveries`); n != 0 {
		t.Fatalf("stale deliveries left = %d", n)
	}
}

func TestSenderRefreshesWaitingIDsAndBadgeAfterAccessRevocation(t *testing.T) {
	t.Parallel()
	f := newSenderTest(t)
	f.exec(`insert into people (email) values ('owner@example.test')`)
	f.exec(`insert into projects (key, name, owner, visibility, default_assignee)
		values ('HUSH', 'Private notes', 'owner@example.test', 'private', $1)`, subscriberLogin)
	f.exec(`insert into project_access (project_key, principal_kind, principal, added_by)
		values ('HUSH', 'person', $1, '{"kind":"user","id":"owner@example.test"}')`, subscriberLogin)
	f.exec(`insert into issues (key, project_key, number, title, created_by, rank)
		values ('HUSH-1', 'HUSH', 1, 'Private release plan', '{"kind":"user","id":"owner@example.test"}', 'U')`)
	f.device(canonical, 0)
	hidden, visible := uuid.NewString(), f.ask("Can we publish the public release?")
	f.exec(`insert into asks (id, issue_key, author, question)
		values ($1, 'HUSH-1', '{"kind":"user","id":"owner@example.test"}', 'Private release question?')`, hidden)
	f.reconcile()
	if len(f.waiting) != 2 {
		t.Fatalf("initial waiting snapshot = %+v, want both asks", f.waiting)
	}
	f.exec(`delete from project_access where project_key = 'HUSH' and principal_kind = 'person' and principal = $1`, subscriberLogin)
	f.send()
	m := readNotification(t, f.requests(1)[0])
	if m.Notification.Data.AskID != visible || !slices.Equal(m.Notification.Data.Waiting, []string{visible}) ||
		!m.Notification.Data.Complete || m.AppBadge == nil || *m.AppBadge != 1 {
		t.Fatalf("push after revocation disclosed a stale wait or suppressed the public ask: %+v", m)
	}
	if n := f.number(`select count(*) from push_deliveries where ask_id = $1 and sent_at is not null`, hidden); n != 0 {
		t.Fatalf("sent hidden ask deliveries = %d, want 0", n)
	}
	if n := f.number(`select count(*) from push_deliveries where ask_id = $1 and sent_at is not null`, visible); n != 1 {
		t.Fatalf("sent public ask deliveries = %d, want 1", n)
	}
}

func TestSenderFailsClosedWhenTheWaitingProjectionCannotBeRefreshed(t *testing.T) {
	t.Parallel()
	f := newSenderTest(t)
	f.device(canonical, 0)
	f.ask("Can we send without a current waiting projection?")
	f.reconcile()
	cfg := f.config()
	unavailable := errors.New("waiting projection unavailable")
	cfg.WaitingPairs = func(context.Context, store.Queryer, []string, time.Time) ([]WaitingPair, error) {
		return nil, unavailable
	}
	_, err := NewSender(cfg).sendDue(f.ctx, f.waiting)
	if !errors.Is(err, unavailable) {
		t.Fatalf("send without a current waiting projection = %v, want its read error", err)
	}
	f.requests(0)
	if n := f.number(`select count(*) from push_deliveries where sent_at is null and attempts = 0`); n != 1 {
		t.Fatalf("unchanged due deliveries = %d, want 1", n)
	}
}

func TestSenderRechecksTheCurrentAskAfterRefreshingWaitingProjection(t *testing.T) {
	t.Parallel()
	f := newSenderTest(t)
	f.device(canonical, 0)
	id := f.ask("Answered after the waiting projection?")
	f.reconcile()
	cfg := f.config()
	read := cfg.WaitingPairs
	answered := false
	cfg.WaitingPairs = func(ctx context.Context, q store.Queryer, logins []string, now time.Time) ([]WaitingPair, error) {
		pairs, err := read(ctx, q, logins, now)
		if err == nil && !answered {
			answered = true
			f.answer(id)
		}
		return pairs, err
	}
	f.sender = NewSender(cfg)
	f.send()
	f.requests(0)
}

func TestSenderDefersWhenSecondWaitingProjectEndsBeforeFinalCheck(t *testing.T) {
	t.Parallel()
	f := newSenderTest(t)
	const owner = "owner@example.test"
	f.exec(`insert into people (email, last_request_at) values ($1, $2)`, owner, f.clock.Now())
	f.exec(`update people set member_kind = 'restricted' where email = $1`, subscriberLogin)
	f.exec(`insert into projects (key, name, owner, visibility, default_assignee)
		values ('HUSH', 'Private notes', $1, 'private', $2)`, owner, subscriberLogin)
	f.exec(`insert into project_access (project_key, principal_kind, principal, added_by)
		values ('PUSH', 'person', $2, jsonb_build_object('kind', 'user', 'id', $1::text)),
		       ('HUSH', 'person', $2, jsonb_build_object('kind', 'user', 'id', $1::text))`, owner, subscriberLogin)
	f.exec(`insert into issues (key, project_key, number, title, created_by, rank)
		values ('HUSH-1', 'HUSH', 1, 'Private release plan', jsonb_build_object('kind', 'user', 'id', $1::text), 'U')`, owner)
	subscriberDevice := f.device(canonical, 0)
	ownerDevice := f.newSubscription(canonical, 0)
	ownerDevice.Login = owner
	f.put(ownerDevice)
	const surviving = "70000000-0000-4000-8000-000000000001"
	const revoked = "70000000-0000-4000-8000-000000000002"
	const ownerPublic = "70000000-0000-4000-8000-000000000003"
	const ownerPrivate = "70000000-0000-4000-8000-000000000004"
	f.exec(`insert into asks (id, issue_key, author, question, asked_of)
		values ($1, $5, '{"kind":"user","id":"author"}', 'Surviving public question?', $6),
		       ($2, 'HUSH-1', '{"kind":"user","id":"author"}', 'Revoked private question?', $6),
		       ($3, $5, '{"kind":"user","id":"author"}', 'Owner public question?', $7),
		       ($4, 'HUSH-1', '{"kind":"user","id":"author"}', 'Owner private question?', $7)`,
		surviving, revoked, ownerPublic, ownerPrivate, issueKey, subscriberLogin, owner)
	f.reconcile()
	cfg := f.config()
	read := cfg.WaitingPairs
	revokedAccess := false
	cfg.WaitingPairs = func(ctx context.Context, q store.Queryer, logins []string, now time.Time) ([]WaitingPair, error) {
		pairs, err := read(ctx, q, logins, now)
		if err == nil && !revokedAccess && len(logins) == 1 && logins[0] == subscriberLogin {
			revokedAccess = true
			if _, execErr := f.db.Exec(ctx, `delete from project_access
				where project_key = 'HUSH' and principal_kind = 'person' and principal = $1`, subscriberLogin); execErr != nil {
				return nil, execErr
			}
		}
		return pairs, err
	}
	f.sender = NewSender(cfg)
	f.send()
	if !revokedAccess {
		t.Fatal("preparation read for the restricted recipient did not run")
	}
	var subscriberSent, ownerSent []webpushtest.Request
	for _, req := range f.service.Requests() {
		checkTest(t, req.Err)
		switch req.Endpoint {
		case subscriberDevice.Endpoint:
			subscriberSent = append(subscriberSent, req)
		case ownerDevice.Endpoint:
			ownerSent = append(ownerSent, req)
		default:
			t.Fatalf("push reached unexpected endpoint %q", req.Endpoint)
		}
	}
	if len(subscriberSent) != 0 {
		t.Fatalf("restricted recipient received %d stale pushes after second project ended, want 0", len(subscriberSent))
	}
	if len(ownerSent) != 2 {
		t.Fatalf("authorized owner received %d pushes, want 2", len(ownerSent))
	}
	for _, req := range ownerSent {
		m := readNotification(t, req)
		if !slices.Equal(m.Notification.Data.Waiting, []string{ownerPublic, ownerPrivate}) ||
			!m.Notification.Data.Complete || m.AppBadge == nil || *m.AppBadge != 2 {
			t.Fatalf("authorized owner push = %+v, want both waiting IDs and badge 2", m)
		}
	}
	if n := f.number(`select count(*) from push_deliveries where login = $1 and sent_at is null and attempts = 0`, subscriberLogin); n != 2 {
		t.Fatalf("deferred subscriber deliveries = %d, want 2", n)
	}
	f.clock.Advance(2 * time.Second)
	f.send()
	subscriberSent = nil
	for _, req := range f.service.Requests() {
		if req.Endpoint == subscriberDevice.Endpoint {
			subscriberSent = append(subscriberSent, req)
		}
	}
	if len(subscriberSent) != 1 {
		t.Fatalf("restricted recipient received %d pushes on next try, want 1", len(subscriberSent))
	}
	m := readNotification(t, subscriberSent[0])
	if m.Notification.Data.AskID != surviving || !slices.Equal(m.Notification.Data.Waiting, []string{surviving}) ||
		!m.Notification.Data.Complete || m.AppBadge == nil || *m.AppBadge != 1 {
		t.Fatalf("next-try push = %+v, want only surviving ask %s with badge 1", m, surviving)
	}
	if strings.Contains(string(subscriberSent[0].Plaintext), revoked) || strings.Contains(string(subscriberSent[0].Plaintext), "HUSH") {
		t.Fatalf("next-try push disclosed revoked project data: %s", subscriberSent[0].Plaintext)
	}
	if n := f.number(`select count(*) from push_deliveries where ask_id = $1 and login = $2 and sent_at is not null`, revoked, subscriberLogin); n != 0 {
		t.Fatalf("sent revoked ask deliveries = %d, want 0", n)
	}
}

func TestSenderKeepsDeliveryWhenWaitReturnsBeforeComparison(t *testing.T) {
	t.Parallel()
	f := newSenderTest(t)
	f.device(canonical, 0)
	f.pass()
	f.ask("Can you check this again?")
	cfg := f.config()
	read := cfg.WaitingPairs
	calls := 0
	cfg.WaitingPairs = func(ctx context.Context, q store.Queryer, logins []string, now time.Time) ([]WaitingPair, error) {
		calls++
		if calls == 3 {
			return nil, nil
		}
		return read(ctx, q, logins, now)
	}
	f.sender = NewSender(cfg)
	f.pass()
	f.requests(0)
	if n := f.number(`select count(*) from push_deliveries where attempts = 0 and sent_at is null`); n != 1 {
		t.Fatalf("found %d unsent deliveries with no attempts, want 1", n)
	}
	f.clock.Advance(2 * time.Second)
	f.pass()
	f.requests(1)
}

func TestSlowMembershipCheckDoesNotHoldAnotherRecipientsFirstPush(t *testing.T) {
	t.Parallel()
	f := newSenderTest(t)
	f.device(canonical, 0)
	const other = "other@example.test"
	f.exec(`insert into people (email, last_request_at) values ($1, $2)`, other, f.clock.Now())
	device := f.newSubscription(canonical, 0)
	device.Login = other
	f.put(device)
	const first = "70000000-0000-0000-0000-000000000001"
	const second = "70000000-0000-0000-0000-000000000002"
	f.exec(`insert into asks (id, issue_key, author, question, asked_of)
		values ($1, $3, '{"kind":"user","id":"author"}', 'First?', $4),
		($2, $3, '{"kind":"user","id":"author"}', 'Second?', $5)`, first, second, issueKey, subscriberLogin, other)
	cfg := f.config()
	var checked []string
	cfg.ConfirmMembership = func(ctx context.Context, login string) error {
		checked = append(checked, login)
		if login == subscriberLogin {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-f.clock.After(12 * time.Second):
				return ErrMembershipUnavailable
			}
		}
		return nil
	}
	f.sender = NewSender(cfg)
	f.reconcile()
	start := f.clock.Now()
	sent := make(chan error, 1)
	go func() {
		_, err := f.sender.sendDue(f.ctx, f.waiting)
		sent <- err
	}()
	armed := f.clock.AwaitArmedAt(t, "the slow membership check's own wait", start.Add(12*time.Second))
	f.clock.Set(armed[0])
	checkTest(t, testwait.Receive(t, "the sender's pass", sent))
	if elapsed := f.clock.Now().Sub(start); elapsed >= 10*time.Second {
		t.Fatalf("first push to the other recipient took %s, want less than 10s", elapsed)
	}
	if !slices.Equal(checked, []string{subscriberLogin, other}) {
		t.Fatalf("membership check order = %v", checked)
	}
	got := readNotification(t, f.requests(1)[0]).Notification.Data.AskID
	if got != second {
		t.Fatalf("pushed ask %s, want %s", got, second)
	}
}

func (f *senderTest) start(cfg Config) func() {
	f.t.Helper()
	ctx, cancel := context.WithCancel(f.ctx)
	done := make(chan struct{})
	go func() { NewSender(cfg).Run(ctx); close(done) }()
	stop := func() {
		f.t.Helper()
		cancel()
		testwait.Receive(f.t, "sender stopped", done)
	}
	f.t.Cleanup(stop)
	return stop
}

func (f *senderTest) hub() (*pglisten.Hub, func()) {
	f.t.Helper()
	hub := &pglisten.Hub{Dial: f.db.Listener}
	ctx, cancel := context.WithCancel(f.ctx)
	ready, done := make(chan struct{}, 1), make(chan struct{})
	hub.OnConnected(func() {
		select {
		case ready <- struct{}{}:
		default:
		}
	})
	f.t.Cleanup(func() { cancel(); testwait.Receive(f.t, "listener stopped", done) })
	return hub, func() {
		go func() { hub.Run(ctx); close(done) }()
		testwait.Receive(f.t, "PostgreSQL LISTEN ready", ready)
	}
}

func TestTwoServersSendOnePush(t *testing.T) {
	t.Parallel()
	f := newSenderTest(t)
	f.device(canonical, 0)
	f.pass()
	f.ask("One holder?")
	release := make(chan struct{})
	beforeSend := make(chan struct{}, 1)
	first := f.config()
	read := first.WaitingPairs
	calls := 0
	first.WaitingPairs = func(ctx context.Context, q store.Queryer, logins []string, now time.Time) ([]WaitingPair, error) {
		calls++
		if calls == 3 {
			beforeSend <- struct{}{}
			select {
			case <-release:
				return read(ctx, q, logins, now)
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return read(ctx, q, logins, now)
	}
	f.start(first)
	testwait.Receive(t, "first sender reached the pre-send check", beforeSend)
	cfg := f.config()
	start := f.clock.Now()
	f.start(cfg)
	f.clock.AwaitArmedAt(t, "second server waits on the held name", start.Add(6*time.Second))
	f.requests(0)
	close(release)
	f.clock.AwaitArmedAt(t, "first server finished its send", start.Add(time.Minute))
	f.requests(1)
}

func TestTheNextHolderSendsTheDueDeliveries(t *testing.T) {
	t.Parallel()
	f := newSenderTest(t)
	f.device(canonical, 0)
	f.pass()
	hub, listen := f.hub()
	cfg := f.config()
	cfg.Released = hub.Wake(duty.HoldReleasedChannel)
	listen()
	beforeSend := make(chan struct{}, 1)
	first := f.config()
	read := first.WaitingPairs
	calls := 0
	first.WaitingPairs = func(ctx context.Context, q store.Queryer, logins []string, now time.Time) ([]WaitingPair, error) {
		calls++
		if calls == 3 {
			beforeSend <- struct{}{}
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return read(ctx, q, logins, now)
	}
	f.ask("Still due when the holder stops?")
	heldCtx, held := context.WithCancel(f.ctx)
	firstDone := make(chan struct{})
	go func() { NewSender(first).Run(heldCtx); close(firstDone) }()
	t.Cleanup(func() {
		held()
		testwait.Receive(t, "first sender stopped", firstDone)
	})
	testwait.Receive(t, "first sender reached the pre-send check", beforeSend)
	f.start(cfg)
	f.clock.AwaitArmedAt(t, "next server is standing by", f.clock.Now().Add(6*time.Second))
	f.requests(0)
	held()
	testwait.Until(t, "next holder sends the stored delivery", func() (int, bool) {
		n := len(f.service.Requests())
		return n, n > 0
	})
	f.requests(1)
}

func TestSenderMeetsItsDelayUnderLoad(t *testing.T) {
	t.Parallel()
	f := newSenderTest(t)
	f.device(canonical, 0)
	f.pass()
	hub, listen := f.hub()
	cfg := f.config()
	cfg.Events = hub.Wake(api.EventsChannel)
	type receipt struct {
		ask string
		at  time.Time
	}
	receipts := make(chan receipt, 200)
	baseTransport := f.service.Client().Transport
	cfg.Client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		response, err := baseTransport.RoundTrip(r)
		if err == nil && response.StatusCode == http.StatusCreated {
			bytes, _ := base64.RawURLEncoding.DecodeString(r.Header.Get("Topic"))
			id, _ := uuid.FromBytes(bytes)
			receipts <- receipt{id.String(), f.clock.Now()}
		}
		return response, err
	})}
	listen()
	start := f.clock.Now()
	f.start(cfg)
	f.clock.AwaitArmedAt(t, "first periodic compare", start.Add(time.Minute))

	commits := make(map[string]time.Time, 100)
	arrived := make(map[string]time.Time, len(commits))
	settle := func() {
		f.clock.AwaitArmed(t, "the sender waits for its next compare", 1)
		for len(receipts) > 0 {
			received := <-receipts
			arrived[received.ask] = received.at
		}
	}
	for i := range 600 {
		settle()
		f.clock.Advance(100 * time.Millisecond)
		if i%6 == 0 {
			id := uuid.NewString()
			f.exec(`with opened as (
				insert into asks (id, issue_key, author, question)
				values ($1, $2, '{"kind":"user","id":"author"}', 'New ask under load?')
				returning id
			)
			insert into events (issue_key, seq, type, actor, payload, notify)
			select $2, $3, 'ask.opened', '{"kind":"user","id":"author"}', jsonb_build_object('id', id), false from opened`, id, issueKey, i+601)
			commits[id] = f.clock.Now()
		}
		f.exec(`insert into events (issue_key, seq, type, actor, payload, notify) values ($1, $2, 'issue.updated', '{"kind":"user","id":"author"}', '{}', false)`, issueKey, i+1)
	}
	for settle(); len(arrived) < len(commits) && f.clock.Now().Before(start.Add(70*time.Second)); settle() {
		f.clock.Advance(100 * time.Millisecond)
	}
	within := 0
	for id, at := range commits {
		if got, ok := arrived[id]; ok && got.Sub(at) <= 10*time.Second {
			within++
		}
	}
	seen := len(f.service.Requests())
	t.Logf("%d of %d waits sent within 10s of their commit on the fake clock (event pacing; real processing time is not counted); service got %d pushes", within, len(commits), seen)
	if within != 100 || len(commits) != 100 || seen != 100 {
		t.Fail()
	}
}

type receivedMessage struct {
	Mutable      bool `json:"mutable"`
	WebPush      int  `json:"web_push"`
	AppBadge     *int `json:"app_badge"`
	Notification struct {
		Title, Body, Navigate, Tag string
		Mutable                    bool
		Data                       struct {
			AskID    string `json:"ask_id"`
			Waiting  []string
			Complete bool
			AsOf     string `json:"as_of"`
			FoundAt  string `json:"found_at"`
			Navigate string
		}
	}
}

func readNotification(t *testing.T, r webpushtest.Request) receivedMessage {
	t.Helper()
	checkTest(t, r.Err)
	var m receivedMessage
	checkTest(t, json.Unmarshal(r.Plaintext, &m))
	return m
}

func TestThePushShowsTheIssueAndTheQuestion(t *testing.T) {
	t.Parallel()
	f := newSenderTest(t)
	f.device(former, 0)
	f.pass()
	id := f.ask("Read **the plan** at <new-name>?")
	f.pass()
	firstPush := f.requests(1)[0]
	var envelope map[string]json.RawMessage
	checkTest(t, json.Unmarshal(firstPush.Plaintext, &envelope))
	if len(envelope) != 4 || envelope["web_push"] == nil || envelope["mutable"] == nil ||
		envelope["notification"] == nil || envelope["app_badge"] == nil {
		t.Fatal("push must contain only the declarative envelope fields")
	}
	m := readNotification(t, firstPush)
	data := m.Notification.Data
	if m.Notification.Title != "PUSH-1: Release plan" || m.Notification.Body != "Read the plan at <new-name>?" || m.Notification.Navigate != canonical+"/issues/PUSH-1/asks/"+id || m.WebPush != 8030 || !m.Mutable || !m.Notification.Mutable || m.AppBadge == nil || *m.AppBadge != 1 ||
		data.AskID != id || data.Navigate != m.Notification.Navigate || !data.Complete || !slices.Equal(data.Waiting, []string{id}) {
		t.Fatalf("unexpected issue push: %+v", m)
	}
	if _, err := time.Parse(time.RFC3339Nano, data.FoundAt); err != nil {
		t.Fatal("notification has no wait start time")
	}
	if stamp, err := time.Parse("2006-01-02T15:04:05.000Z", data.AsOf); err != nil || stamp.IsZero() {
		t.Fatalf("notification's data has no UTC snapshot stamp in milliseconds: %q", data.AsOf)
	}

	doc := uuid.NewString()
	f.exec(`insert into artifacts (id, project_key, slug, name, kind, created_by) values ($1, 'PUSH', 'runbook', 'Runbook', 'doc', '{"kind":"user","id":"author"}')`, doc)
	docAsk := uuid.NewString()
	f.exec(`insert into asks (id, artifact_id, author, question) values ($1, $2, '{"kind":"user","id":"author"}', 'Run the check?')`, docAsk, doc)
	f.pass()
	m = readNotification(t, f.requests(2)[1])
	if m.Notification.Title != "PUSH: Runbook" || m.Notification.Body != "Run the check?" || m.Notification.Navigate != canonical+"/projects/PUSH/documents/runbook?ask="+docAsk {
		t.Fatalf("unexpected project document push: %+v", m)
	}

	f.exec(`update issues set title = $1 where key = $2`, strings.Repeat("🌳", 1000), issueKey)
	for range 47 {
		f.ask("Waiting?")
	}
	longAsk := f.ask("**" + strings.Repeat("🌳", 300) + "**")
	f.pass()
	for _, r := range f.requests(50)[2:] {
		m = readNotification(t, r)
		if len(r.Plaintext) > 3993 || utf8.RuneCountInString(m.Notification.Title) != 200 || m.AppBadge == nil || *m.AppBadge != 50 || !m.Notification.Data.Complete || len(m.Notification.Data.Waiting) != 50 {
			t.Fatalf("50 asks: got %d bytes, title %d runes, badge %v, %d ids", len(r.Plaintext), utf8.RuneCountInString(m.Notification.Title), m.AppBadge, len(m.Notification.Data.Waiting))
		}
		if m.Notification.Data.AskID == longAsk {
			if m.Notification.Body != strings.Repeat("🌳", 120) {
				t.Fatalf("long question gave body %q", m.Notification.Body)
			}
		} else if m.Notification.Body != "Waiting?" {
			t.Fatalf("short question body = %q", m.Notification.Body)
		}
	}
	f.exec(`update issues set title = 'Release plan' where key = $1`, issueKey)
	f.ask("Fifty-one short waits?")
	f.pass()
	m = readNotification(t, f.requests(51)[50])
	if m.Notification.Data.Complete || m.AppBadge == nil || *m.AppBadge != 51 || len(m.Notification.Data.Waiting) != 50 {
		t.Fatalf("unexpected capped list: %+v", m.Notification.Data)
	}
	f.exec(`update issues set title = $1 where key = $2`, strings.Repeat("&", 1000), issueKey)
	f.ask(strings.Repeat("&", 300))
	f.pass()
	m = readNotification(t, f.requests(52)[51])
	if m.Notification.Data.Complete || m.AppBadge == nil || *m.AppBadge != 52 || len(m.Notification.Data.Waiting) >= 50 || len(f.requests(52)[51].Plaintext) > 3993 {
		t.Fatalf("unexpected truncated list: %+v", m.Notification.Data)
	}

	const session = "ses_push_conversation"
	file, conversationAsk := uuid.NewString(), uuid.NewString()
	f.exec(`insert into artifacts (id, session_id, slug, name, kind, created_by) values ($1, $2, 'notes-png', 'notes.png', 'image', jsonb_build_object('kind', 'session', 'id', $2::text))`, file, session)
	f.exec(`insert into asks (id, artifact_id, author, question, asked_of) values ($1, $2, jsonb_build_object('kind', 'session', 'id', $3::text), 'Review the notes?', $4)`, conversationAsk, file, session, subscriberLogin)
	f.pass()
	m = readNotification(t, f.requests(53)[52])
	if m.Notification.Title != "Agent: notes.png" || m.Notification.Body != "Review the notes?" || m.Notification.Navigate != canonical+"/?item="+conversationAsk {
		t.Fatalf("unexpected conversation file push: %+v", m)
	}
}

func TestSenderKeepsADeviceAtItsServedOrigin(t *testing.T) {
	t.Parallel()
	f := newSenderTest(t)
	f.device(served, 0)
	f.pass()
	id := f.ask("Open this on the address where the device subscribed?")
	f.pass()
	m := readNotification(t, f.requests(1)[0])
	if want := served + "/issues/PUSH-1/asks/" + id; m.Notification.Navigate != want {
		t.Fatalf("notification address = %q, want %q", m.Notification.Navigate, want)
	}
}

func TestSignOutStopsPushes(t *testing.T) {
	t.Parallel()
	f := newSenderTest(t)
	sessions := peoplestore.NewPgSessionStore(f.db)
	initial, err := sessions.EnsureSession(f.ctx, subscriberLogin)
	checkTest(t, err)
	device := f.device(canonical, initial)
	f.pass()
	f.ask("Discovered before logout?")
	f.reconcile()
	f.logout(sessions, initial)
	f.send()
	f.requests(0)
	if n := f.number(`select count(*) from push_subscriptions`); n != 0 {
		t.Fatalf("subscriptions after logout = %d", n)
	}
	current, _, err := sessions.CurrentSessionGeneration(f.ctx, subscriberLogin)
	checkTest(t, err)
	device.SessionGeneration = current
	f.put(device)
	f.pass()
	f.requests(0)
	f.ask("Next wait after signing in?")
	f.pass()
	f.requests(1)
}

func (f *senderTest) logout(sessions *peoplestore.PgSessionStore, generation int64) {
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
	handler, background := routes.New(app, roles.All)
	f.t.Cleanup(func() { cancel(); testwait.Returns(f.t, "router background stopped", background.Wait) })
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(subscriberLogin, generation, signing, true))
	checkTest(f.t, err)
	req := httptest.NewRequest(http.MethodPost, canonical+"/auth/logout", nil)
	req.Header.Set("Origin", canonical)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.AddCookie(cookie)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	if response.Code != http.StatusOK {
		f.t.Fatalf("POST /auth/logout = %d: %s", response.Code, response.Body.String())
	}
}

func TestEndedMembershipDeletesSubscriptions(t *testing.T) {
	t.Parallel()
	f := newSenderTest(t)
	f.device(canonical, 0)
	f.device(canonical, 0)
	f.pass()
	cfg := f.config()
	cfg.ConfirmMembership = func(context.Context, string) error { return ErrMembershipEnded }
	f.sender = NewSender(cfg)
	f.ask("Membership has lapsed?")
	f.pass()
	f.requests(0)
	if n := f.number(`select count(*) from push_subscriptions`); n != 0 {
		t.Fatalf("ended membership subscriptions left = %d", n)
	}
}

func TestSenderConfirmsAMembershipBeforeItSends(t *testing.T) {
	t.Parallel()
	t.Run("failure retries; fresh confirmation applies to both devices", func(t *testing.T) {
		f := newSenderTest(t)
		f.device(canonical, 0)
		f.device(canonical, 0)
		f.pass()
		cfg := f.config()
		people := peoplestore.NewPgPeopleStore(f.db, auth.SingleSigningKey("push-fixture-signing-key"), nil)
		calls := 0
		cfg.ConfirmMembership = func(ctx context.Context, login string) error {
			calls++
			if calls == 1 {
				return ErrMembershipUnavailable
			}
			return people.SignIn(ctx, login, "fixture refresh token", "")
		}
		f.sender = NewSender(cfg)
		f.ask("Confirmation due?")
		f.pass()
		f.requests(0)
		if n := f.number(`select count(*) from push_subscriptions where last_failure_at is not null`); n != 0 {
			t.Fatalf("issuer outage marked %d devices failed, want 0", n)
		}
		if calls != 1 {
			t.Fatalf("attempted %d confirmations for two devices after issuer failure, want 1", calls)
		}
		f.clock.Advance(time.Second)
		f.send()
		f.requests(2)
		if calls != 2 {
			t.Fatalf("total confirmations = %d, want 2", calls)
		}
		f.ask("Confirmation still fresh?")
		f.pass()
		f.requests(4)
		if calls != 2 {
			t.Fatalf("fresh confirmation caused a new request to the issuer, calls = %d", calls)
		}
	})
	t.Run("without a confirmer, last request must be within 30 days", func(t *testing.T) {
		f := newSenderTest(t)
		f.device(canonical, 0)
		f.pass()
		f.clock.Advance(30*24*time.Hour + time.Second)
		f.ask("The browser session has lapsed?")
		f.pass()
		f.requests(0)
		f.exec(`update people set last_request_at = $2 where email = $1`, subscriberLogin, f.clock.Now())
		f.ask("After a new request?")
		f.pass()
		f.requests(1)
	})
}
