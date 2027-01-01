//go:build testhooks

package delivery_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/usecases"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	dispatchenvoy "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/modeltest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/reviewer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

type restampAtFirstRead struct {
	table   string
	restamp func(ctx context.Context) (int64, error)
	armed   atomic.Bool
	done    chan struct{}
	rows    int64
	err     error
}

func newRestampAtFirstRead(table string) *restampAtFirstRead {
	return &restampAtFirstRead{table: table, done: make(chan struct{})}
}

func (r *restampAtFirstRead) Arm(restamp func(ctx context.Context) (int64, error)) {
	r.restamp = restamp
	r.armed.Store(true)
}

func (r *restampAtFirstRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, r.table) && r.armed.CompareAndSwap(true, false) {
		r.rows, r.err = r.restamp(context.Background())
		close(r.done)
	}
	return ctx
}

func (r *restampAtFirstRead) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *restampAtFirstRead) disarm() bool { return !r.armed.CompareAndSwap(true, false) }

func (r *restampAtFirstRead) requireRestamped(t *testing.T, what string, want int64) {
	t.Helper()
	if !r.disarm() {
		t.Fatalf("%s ran no statement naming %s, so the rows it read kept the ages they had before it", what, r.table)
	}
	testwait.Receive(t, "the restamp of "+r.table+" at the first read of "+what+" to return", r.done)
	if r.err != nil {
		t.Fatalf("date the rows of %s from the database's now() at the first read of %s: %v", r.table, what, r.err)
	}
	if r.rows != want {
		t.Fatalf("the first read of %s by %s dated %d rows from the database's now(), want %d", r.table, what, r.rows, want)
	}
}

type holdingListener struct {
	*apitest.BroadcastListener
	url     string
	started chan string
	release func()
	mu      sync.Mutex
	held    map[string]int
}

func newHoldingListener(t *testing.T) *holdingListener {
	t.Helper()
	release, releaseOnce := apitest.HeldUntilReleased(t)
	listener := &holdingListener{started: make(chan string, 16), release: releaseOnce, held: map[string]int{}}
	server, sends := apitest.NewBroadcastListener(t, apitest.AgentSessions, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/send" {
			return false
		}
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read a send: %v", err)
		}
		r.Body = io.NopCloser(bytes.NewReader(data))
		var request struct {
			IdempotencyKey string `json:"idempotency_key"`
		}
		if err := json.Unmarshal(data, &request); err != nil {
			t.Errorf("decode a send: %v", err)
		}
		listener.mu.Lock()
		first := listener.held[request.IdempotencyKey] == 0
		listener.held[request.IdempotencyKey]++
		listener.mu.Unlock()
		if !first {
			return false
		}
		listener.started <- request.IdempotencyKey
		select {
		case <-release:
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		return true
	})
	listener.BroadcastListener, listener.url = sends, server.URL
	return listener
}

func (l *holdingListener) Answered(key string) int {
	count := 0
	for _, sent := range apitest.KeysOf(l.BroadcastListener) {
		if sent == key {
			count++
		}
	}
	return count
}

type sweepRoute struct {
	path     func(issue, document string) string
	body     map[string]any
	atCommit bool
	comment  bool
}

var sweepRoutes = map[string]sweepRoute{
	"a send to one session": {
		path: func(string, string) string { return "/api/v1/agents/s1/messages" },
		body: map[string]any{"body": "Status?", "delivery": "steer"},
	},
	"the live view's model switch": {
		path: func(string, string) string { return "/api/v1/agents/s1/messages" },
		body: map[string]any{"body": "/model claude-opus", "delivery": "steer"},
	},
	"an issue message to a session": {
		path: func(issue, _ string) string { return "/api/v1/issues/" + issue + "/messages" },
		body: map[string]any{"body": "Status?", "target": "session:s1", "delivery": "steer"},
	},
	"a broadcast's recipient": {
		path:     func(string, string) string { return "/api/v1/broadcasts" },
		body:     map[string]any{"body": "Status?", "delivery": "steer", "session_ids": []string{"s1"}},
		atCommit: true,
	},
	"a comment's mention": {
		path: func(issue, _ string) string { return "/api/v1/issues/" + issue + "/comments" },
		body: map[string]any{
			"body": "@s1 look", "delivery": "steer", "mentions": []map[string]string{{"target": "session:s1"}},
		},
		atCommit: true,
		comment:  true,
	},
	"a document comment's mention": {
		path: func(_, document string) string { return "/api/v1/artifacts/" + document + "/comments" },
		body: map[string]any{
			"body": "@s1 look", "delivery": "steer", "mentions": []map[string]string{{"target": "session:s1"}},
		},
		atCommit: true,
		comment:  true,
	},
}

// INFRA-258. A delivery finishes on the server whether anyone asks again or not. For every route
// whose write delivers to a session: the write's attempt is sent by the relay, and the process
// dies inside that send - the client gave up meanwhile - leaving the attempt pending under its
// claim. A repeat under the write's key inside that claim answers the write the key made and
// sends nothing: the claim's holder may still be sending. Then, with no repeat at all, the
// delivery of this build is finished by the relay and by nothing else: the sweep of this build
// sends nothing however long the claim has lapsed (settleOwedDeliveries,
// dispatch://INFRA-7343), and the relay's own next try, once the held send has run out of the
// window the listener client gives it, sends the attempt again under the one dedupe id of that
// delivery (D2), which the listener drops if the first frame did land. One attempt, sent, with
// one receipt.
func TestTheDeliverySweepFinishesEveryDeliveringRouteOnce(t *testing.T) {
	t.Parallel()
	for name, route := range sweepRoutes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			listener := newHoldingListener(t)
			clock := clocktest.New(time.Now())
			start := clock.Now()
			table, column := "message_deliveries", "message_id"
			if route.comment {
				table, column = "comment_deliveries", "comment_id"
			}
			fresh := newRestampAtFirstRead(table)
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				EnvoyURL: listener.url, Clock: clock, Tracer: fresh, Relay: true,
			})
			(*api.ServerBroadcastResolveBudgetForTest(served)) = apitest.PastTheRun
			issue := testserver.CreateTestIssue(t, handler, "SWEEP", "Swept deliveries")
			document := testserver.CreateProjectDocument(t, handler, "SWEEP", "Runbook", "# Runbook\n\nStep one.\n").ID
			path := route.path(issue, document)
			server := httptest.NewServer(handler)
			testcleanup.Add(t, func() {
				listener.release()
				testwait.Returns(t, "the test server's requests to end once the held send was released", server.Close)
			})
			testcleanup.Add(t, func() {
				clock.SetWhen(func(_ time.Time, armed []time.Time) (time.Time, bool) {
					past := start.Add(conversations.ListenerTakeoverWindowForTest)
					if n := len(armed); n > 0 && armed[n-1].After(past) {
						past = armed[n-1]
					}
					return past, true
				})
			})

			ctx, abort := context.WithCancel(context.Background())
			defer abort()
			answered := make(chan int, 1)
			go func() {
				data, err := json.Marshal(route.body)
				if err != nil {
					t.Error(err)
				}
				request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+path, bytes.NewReader(data))
				if err != nil {
					t.Error(err)
				}
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set("X-Dispatch-User", "alice")
				request.Header.Set(contracts.IdempotencyKeyHeader, "swept")
				response, err := http.DefaultClient.Do(request)
				if err != nil {
					answered <- 0
					return
				}
				_ = response.Body.Close()
				answered <- response.StatusCode
			}()
			key := testwait.Receive(t, "the write's attempt sent to the listener", listener.started)
			owner, _, _ := strings.Cut(key, ":")
			if route.atCommit {
				if status := testwait.Receive(t, "the write's answer at its commit", answered); status != http.StatusCreated {
					t.Fatalf("the broadcast answered %d, want 201 at its commit", status)
				}
			} else {
				abort()
				if status := testwait.Receive(t, "the aborted write's client to give up", answered); status != 0 {
					t.Fatalf("the aborted write answered %d, want the client's own giving up", status)
				}
				if _, err := database.Pool.Exec(context.Background(),
					`update request_keys set leased_at = now() - interval '2 minutes' where idempotency_key = 'swept'`); err != nil {
					t.Fatal(err)
				}
			}

			fresh.Arm(func(ctx context.Context) (int64, error) {
				tag, err := database.Pool.Exec(ctx, `update `+table+` set claimed_at = now()
					where `+column+` = $1 and claimed_at is not null`, owner)
				return tag.RowsAffected(), err
			})
			repeat := apitest.KeyedRequest(t, handler, http.MethodPost, path, route.body, "alice", "swept")
			if fresh.disarm() {
				fresh.requireRestamped(t, "the repeat inside the claim", 1)
			}
			if repeat.Code != http.StatusCreated || !apitest.Replayed(repeat) {
				t.Fatalf("a repeat inside the claim: status=%d body=%s, want the made write replayed", repeat.Code, repeat.Body.String())
			}
			if sent := listener.Answered(key); sent != 0 {
				t.Fatalf("a repeat inside the claim sent %d frames, want none", sent)
			}

			if _, err := database.Pool.Exec(context.Background(), `update `+table+`
				set claimed_at = now() - interval '2 minutes', created_at = now() - interval '2 minutes'
				where `+column+` = $1`, owner); err != nil {
				t.Fatalf("lapse the attempt's claim: %v", err)
			}
			for pass := range 2 {
				if err := api.ServerSettleOwedDeliveriesForTest(served, context.Background()); err != nil {
					t.Fatalf("sweep pass %d: %v", pass+1, err)
				}
				if sent := listener.Answered(key); sent != 0 {
					t.Fatalf("after sweep pass %d the listener answered %d sends under %s, want none: this build's "+
						"sweep sends nothing", pass+1, sent, key)
				}
			}

			window := start.Add(dispatchenvoy.CallWindow)
			clock.AwaitArmedAt(t, "the window of the send the stand-in holds", window)
			clock.Set(window)
			settledRow := testwait.Until(t, "the relay's next try of the intent to settle the attempt (attempts, state, receipts)",
				func() (string, bool) {
					var attempts, receipts int
					var state string
					if err := database.Pool.QueryRow(context.Background(),
						`select count(*), coalesce(min(state), '') from `+table+` where `+column+` = $1`, owner).Scan(&attempts, &state); err != nil {
						t.Fatal(err)
					}
					receiptType, receiptField := "message.delivery", "message_id"
					if route.comment {
						receiptType, receiptField = "comment.delivery", "comment_id"
					}
					if err := database.Pool.QueryRow(context.Background(),
						`select count(*) from events where type = $1 and payload ->> $2 = $3`, receiptType, receiptField, owner,
					).Scan(&receipts); err != nil {
						t.Fatal(err)
					}
					return fmt.Sprintf("%s holds %d attempts, the first %q, with %d receipts", owner, attempts, state, receipts),
						attempts == 1 && state == "sent" && receipts == 1
				})
			if sent := listener.Answered(key); sent != 1 {
				t.Fatalf("the listener answered %d sends under %s, want the relay's one next try (%s)", sent, key, settledRow)
			}
		})
	}
}

// A comment's mentions are sent after the comment's response, on the server's lifetime rather
// than on the request (the outbox's relay, relay_intent.go): a client that is answered and drops its
// connection while a mention is still being sent leaves that send to finish, and its attempt
// settles as what the listener answered rather than as cut off or pending.
func TestACommentsMentionFinishesWhenItsClientGivesUp(t *testing.T) {
	t.Parallel()
	for name, path := range map[string]func(issue, document string) string{
		"an issue comment":   sweepRoutes["a comment's mention"].path,
		"a document comment": sweepRoutes["a document comment's mention"].path,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sending, proceed := make(chan struct{}), make(chan struct{})
			letProceed := sync.OnceFunc(func() { close(proceed) })
			var once sync.Once
			listener, sends := apitest.NewBroadcastListener(t, apitest.AgentSessions, func(_ http.ResponseWriter, r *http.Request) bool {
				if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send" {
					once.Do(func() {
						close(sending)
						<-proceed
					})
				}
				return false
			})
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				EnvoyURL: listener.URL, Clock: clocktest.Held(), Relay: true,
			})
			issue := testserver.CreateTestIssue(t, handler, "GONE", "Clients that give up")
			document := testserver.CreateProjectDocument(t, handler, "GONE", "Runbook", "# Runbook\n\nStep one.\n").ID
			server := httptest.NewServer(handler)
			testcleanup.Add(t, func() {
				letProceed()
				testwait.Returns(t, "the test server's requests to end once the held send was let go", server.Close)
			})
			data, err := json.Marshal(sweepRoutes["a comment's mention"].body)
			if err != nil {
				t.Fatal(err)
			}
			ctx, abort := context.WithCancel(context.Background())
			request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+path(issue, document), bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("X-Dispatch-User", "alice")
			gaveUp := make(chan error, 1)
			go func() {
				response, err := http.DefaultClient.Do(request)
				if err == nil {
					_ = response.Body.Close()
				}
				gaveUp <- err
			}()
			if err := testwait.Receive(t, "the comment's answer to its client", gaveUp); err != nil {
				t.Fatalf("the comment was not answered before its mention's send: %v", err)
			}
			testwait.Receive(t, "the relay's send of the mention to reach the listener", sending)
			abort()
			letProceed()
			state := testwait.Until(t, "the mention's attempt to settle sent (its state)", func() (string, bool) {
				var state string
				if err := database.Pool.QueryRow(context.Background(),
					`select coalesce(min(state), '') from comment_deliveries`).Scan(&state); err != nil {
					t.Fatal(err)
				}
				return state, state == "sent"
			})
			testwait.Returns(t, "the test server's requests to end once the mention's attempt settled", server.Close)
			testwait.Returns(t, "the server's detached work to end once the mention's attempt settled", api.ServerDetachedForTest(served).Wait)
			if state != "sent" || len(apitest.KeysOf(sends)) != 1 {
				t.Fatalf("the mention's attempt is %q after %d sends, want it sent once though the client gave up", state, len(apitest.KeysOf(sends)))
			}
		})
	}
}

// Only what a dead process owed is sent again: an attempt its live sender still holds, one a
// later retry overtook, one opened inside the last minute that its writer has not claimed yet, and
// one past the window a repeat is recognised in are each left alone. The live claim (10 seconds
// old), the overtaking retry's claim (1 second old) and the unclaimed attempt's opening (now) are
// dated from the database's now() at the pass's first read of the attempts (restampAtFirstRead),
// so the pass reads them at those ages however long a loaded machine took to bring the row there:
// seeded at those ages, they would have aged since, and past model.DeliveryClaimLapse the pass
// would read them as owed.
//
// The sweep itself sends nothing in this build: it settles what nothing can send, and the one
// attempt that is owed is adopted by the outbox's intent pass and sent by the relay beside the
// server, which is what the wait below is for (dispatch://INFRA-7343). That outbox starts once the
// attempts stand: it adopts when it takes its hold, and then once a minute, when the live claim
// would have lapsed too.
func TestTheDeliverySweepLeavesWhatIsNotOwed(t *testing.T) {
	t.Parallel()
	listener, sends := apitest.NewBroadcastListener(t, apitest.AgentSessions)
	at := newRestampAtFirstRead("message_deliveries")
	_, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Clock: clocktest.Held(), Tracer: at})
	author, err := json.Marshal(model.Actor{Kind: "user", ID: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	message := func(attempts ...string) string {
		t.Helper()
		ctx := context.Background()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		var id string
		if err := tx.QueryRow(ctx, `
			insert into messages (author, body, target) values ($1, 'Status?', 'session:s1') returning id::text
		`, author).Scan(&id); err != nil {
			t.Fatal(err)
		}
		for number, shape := range attempts {
			var err error
			if shape == "-" {
				_, err = tx.Exec(ctx, `
					insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
					values ($1, $2, 'steer', 's1', 'pending', $3)
				`, id, number+1, author)
			} else {
				_, err = tx.Exec(ctx, `
					insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
					values ($1, $2, 'steer', 's1', 'pending', now() - $3::interval, now() - $4::interval, $5)
				`, id, number+1, strings.Split(shape, "/")[0], strings.Split(shape, "/")[1], author)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		return id
	}
	live := message("10 seconds/2 minutes")
	overtaken := message("5 minutes/6 minutes", "1 second/1 minute")
	unclaimed := message("-")
	old := message("5 days/5 days")
	owed := message("5 minutes/5 minutes")
	at.Arm(func(ctx context.Context) (int64, error) {
		tag, err := database.Pool.Exec(ctx, `
			update message_deliveries d set claimed_at = case
					when d.message_id = $1 then now() - interval '10 seconds'
					when d.message_id = $2 then now() - interval '1 second'
					else d.claimed_at end,
				created_at = case
					when d.message_id = $1 then now() - interval '2 minutes'
					when d.message_id = $2 then now() - interval '1 minute'
					else now() end
			where (d.message_id = $1 and d.attempt = 1) or (d.message_id = $2 and d.attempt = 2) or (d.message_id = $3 and d.attempt = 1)
		`, live, overtaken, unclaimed)
		return tag.RowsAffected(), err
	})
	if err := api.ServerSettleOwedDeliveriesForTest(served, context.Background()); err != nil {
		t.Fatal(err)
	}
	testserver.RelayBesideOnce(t, database)
	want := []string{owed + ":steer"}
	keys := testwait.Until(t, "the relay to send the one attempt a dead process owed", func() ([]string, bool) {
		sent := apitest.KeysOf(sends)
		return sent, len(sent) > 0
	})
	at.requireRestamped(t, "the relay's intent pass", 3)
	if !apitest.EqualStrings(keys, want) {
		t.Fatalf("the sends were %v, want only the owed %s (live %s, overtaken %s, unclaimed %s, old %s)",
			keys, owed, live, overtaken, unclaimed, old)
	}
}

// The delivery resume loop runs the sweep: started as cmd/dispatch starts it, with the server's
// settle pass, it sends the side question a dead process left owed without anybody asking. It
// sends no delivery attempt: the outbox's relay sends those (dispatch://INFRA-7343).
func TestTheDeliveryResumeLoopSendsAnOwedSideQuestion(t *testing.T) {
	t.Parallel()
	listener, sends := apitest.NewBroadcastListener(t, apitest.AgentSessions)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Clock: clocktest.Held()})
	testserver.CreateTestIssue(t, handler, "LOOP", "An owed side question")
	document := testserver.CreateProjectDocument(t, handler, "LOOP", "Glossary", "# Glossary\n\nA word.\n").ID
	id := testserver.SweepRig{T: t, Database: database}.StrandSideQuestions(document, 1, "30 seconds")[0]
	start := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	ticks := clocktest.New(start)
	leases := apitest.SweepLeases(t, database)
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		conversations.RunDeliveryResumeOnForTest(ctx, ticks, usecases.MaintenanceSweepInterval, leases, api.ServerSettleOwedDeliveriesFuncForTest(served))
	}()
	first := start.Add(usecases.MaintenanceSweepInterval)
	ticks.AwaitArmedAt(t, "the delivery resume loop's first tick", first)
	ticks.Set(first)
	testwait.Until(t, "the delivery resume loop's send of the owed side question (the keys the listener was sent)", func() ([]string, bool) {
		keys := apitest.KeysOf(sends)
		return keys, len(keys) > 0
	})
	stop()
	testwait.Receive(t, "the delivery resume loop's return once its context ended", done)
	testwait.Returns(t, "the server's detached work, the sweep's sends among it, to end once the delivery resume loop stopped", api.ServerDetachedForTest(served).Wait)
	if keys := apitest.KeysOf(sends); !apitest.EqualStrings(keys, []string{"definition:" + id}) {
		t.Fatalf("the loop sent %v, want the owed side question of %s", keys, id)
	}
}

// INFRA-258, INFRA-448. The sweep never sticks on an attempt nothing can send. A closed issue is
// no longer one of those: every sender takes a delivery there (lockIssue,
// lockedCommentAllowingClosed), so the attempts a dead process left on a closed issue - a
// message's and a comment mention's - are sent like any other, each under its own attempt number.
// What nothing can send is a mention attempt whose comment no longer holds its mention, settled
// failed with that cause and the receipt its row owes instead of being picked again on every
// pass, and one whose document is no longer a project's, which the pass reads with its own cause
// (undeliverableDocumentGone) and keeps out of what it settles. However many of either there are,
// they never crowd what can be sent: a batch's worth and one more of each cause. A second pass
// changes nothing.
//
// The sweep itself sends nothing in this build: what a dead process owed is adopted by the
// outbox's intent pass and sent by the relay beside the server (dispatch://INFRA-7343), so every
// attempt a dead process left is seeded as that older build left it - with no delivery intent of
// its own - and the sends are waited for rather than read off the pass.
func TestTheDeliverySweepSettlesWhatItCannotSend(t *testing.T) {
	t.Parallel()
	listener, sends := apitest.NewBroadcastListener(t, apitest.AgentSessions)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		EnvoyURL: listener.URL, Clock: clocktest.Held(),
	})
	(*api.ServerSweepBatchForTest(served)) = 3
	rig := testserver.SweepRig{T: t, Database: database}
	closed := testserver.CreateTestIssue(t, handler, "STUCK", "Closed under its deliveries")
	open := testserver.CreateTestIssue(t, handler, "OPEN", "Still open")
	document := testserver.CreateProjectDocument(t, handler, "OPEN", "Project runbook", "# Runbook\n\nStep one.\n").ID
	unsendable := api.ServerSweepBatchSizeForTest(served) + 1

	goneMentions := rig.StrandMentions(open, unsendable, "10 minutes", false)
	documentMentions := rig.StrandDocumentMentions(document, unsendable, "9 minutes")
	rig.Exec(`update artifacts set issue_key = $2 where id = $1::uuid`, document, open)
	closedMessage := apitest.CreateIssueMessage(t, handler, closed, map[string]any{
		"body": "Status?", "target": "session:s1", "delivery": "steer",
	}, "alice").ID
	closedKeyed := rig.StrandKeyedSends(closed, 1, "5 minutes")[0]
	posted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+closed+"/comments",
		sweepRoutes["a comment's mention"].body, "alice")
	if posted.Code != http.StatusCreated {
		t.Fatalf("post the closed issue's comment: status=%d body=%s", posted.Code, posted.Body.String())
	}
	closedMention := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, posted).ID
	testserver.SettledCommentDeliveries(t, database, closedMention)
	if state := testserver.AwaitAttemptSettled(t, database, closedMessage, "", 1); state != "sent" {
		t.Fatalf("the closed issue's message settled %s, want it sent before the test strands it", state)
	}
	rig.Exec(`
		update comment_deliveries set state = 'pending', envelope_id = null,
		       claimed_at = now() - interval '5 minutes', created_at = now() - interval '5 minutes'
		where comment_id = $1
	`, closedMention)
	rig.Exec(`
		update message_deliveries set state = 'pending', envelope_id = null,
		       claimed_at = now() - interval '5 minutes', created_at = now() - interval '5 minutes'
		where message_id = $1
	`, closedMessage)
	apitest.StrandIntentsOf(t, database, closedMention, closedMessage)
	apitest.ChangeIssue(t, handler, closed, map[string]string{"status": "done"}, "alice")
	if len(goneMentions) != unsendable || len(documentMentions) != unsendable {
		t.Fatalf("seeded %d mention-gone and %d document-gone attempts, want %d of each",
			len(goneMentions), len(documentMentions), unsendable)
	}

	mentionKey, messageKey := closedMention+":session:s1:steer", closedMessage+":steer"
	want := []string{mentionKey, mentionKey, messageKey, messageKey}
	slices.Sort(want)
	settledCounts := func() map[string]int {
		return map[string]int{
			"the closed issue's message attempts sent": rig.Count(`
				select count(*) from message_deliveries
				where message_id = any($1::uuid[]) and attempt = 1 and state = 'sent'`,
				[]string{closedMessage, closedKeyed}),
			"the closed issue's mention attempts sent": rig.Count(`
				select count(*) from comment_deliveries where comment_id = $1 and attempt = 1 and state = 'sent'`,
				closedMention),
			"mention-gone attempts failed": rig.Count(`
				select count(*) from comment_deliveries
				where comment_id = any($1::uuid[]) and state = 'failed' and error = $2`,
				goneMentions, conversations.UndeliverableMentionGoneForTest),
			"mention-gone receipts": rig.Count(`
				select count(*) from events where type = 'comment.delivery'
				  and payload ->> 'comment_id' = any($1::text[]) and payload ->> 'error' = $2`,
				goneMentions, conversations.UndeliverableMentionGoneForTest),
			"document-gone attempts settled": rig.Count(`
				select count(*) from comment_deliveries where comment_id = any($1::uuid[]) and state <> 'pending'`,
				documentMentions),
			"attempts left pending": rig.Count(`
				select count(*) from comment_deliveries where state = 'pending'`) + rig.Count(`
				select count(*) from message_deliveries where state = 'pending'`),
		}
	}
	wantSettled := map[string]int{
		"the closed issue's message attempts sent": 1,
		"the closed issue's mention attempts sent": 1,
		"mention-gone attempts failed":             unsendable,
		"mention-gone receipts":                    unsendable,
		"document-gone attempts settled":           0,
		"attempts left pending":                    unsendable,
	}
	for pass := range 2 {
		if err := api.ServerSettleOwedDeliveriesForTest(served, context.Background()); err != nil {
			t.Fatalf("sweep pass %d: %v", pass+1, err)
		}
		reading := testwait.Until(t, "the relay to send the attempts the dead process owed on the closed issue",
			func() (string, bool) {
				sent := apitest.KeysOf(sends)
				slices.Sort(sent)
				return fmt.Sprintf("sent %v; the closed issue's delivery intents %v", sent,
					intentShapes(t, database, closedMessage, closedMention)), slices.Equal(sent, want)
			})
		keys := apitest.KeysOf(sends)
		slices.Sort(keys)
		if !slices.Equal(keys, want) {
			t.Fatalf("after sweep pass %d the listener was sent %v, want the comment's first send and the closed issue's two attempts %v (%s)",
				pass+1, keys, want, reading)
		}
		// A recorded send does not mean the relay's settlement has committed.
		testserver.AwaitIntentsSettled(t, database, closedMessage, closedMention)
		if got := settledCounts(); !maps.Equal(got, wantSettled) {
			t.Fatalf("after sweep pass %d: %v, want %v", pass+1, got, wantSettled)
		}
	}
	undeliverable, full, err := api.ServerUndeliverableDeliveriesForTest(served, context.Background())
	if err != nil {
		t.Fatalf("read what the pass cannot send: %v", err)
	}
	causes := map[string]int{}
	for _, attempt := range undeliverable {
		causes[conversations.UndeliverableAttemptCauseForTest(&attempt)]++
	}
	if !full || !maps.Equal(causes, map[string]int{conversations.UndeliverableDocumentGoneForTest: api.ServerSweepBatchSizeForTest(served)}) {
		t.Fatalf("the pass reads %v with a full batch=%v, want %d attempts, each %q; the document's attempts are %v",
			causes, full, api.ServerSweepBatchSizeForTest(served), conversations.UndeliverableDocumentGoneForTest,
			rig.Count(`select count(*) from comment_deliveries where comment_id = any($1::uuid[]) and state = 'pending'`,
				documentMentions))
	}
}

func letSettlementsQueueAtOnce(process *store.Store) {
	limits := process.Pool.TurnLimits()
	limits.GiveWay = 0
	process.Pool.SetTurnLimitsForTest(limits)
}

// Two processes can settle one attempt from the same read. Both settles and, between them, the
// lapse of the first one's claim queue on the comment's owner lock, and PostgreSQL grants a queued
// lock in order. So the second settle runs after the first committed and after its claim lapsed,
// having read whatever it reads before the lock while the attempt was still pending: only the
// pending condition of its update refuses it. Without the lapse the claim alone would.
func TestTheSweepSettlesAnUndeliverableMentionOnce(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	rig := testserver.SweepRig{T: t, Database: database}
	issue := testserver.CreateTestIssue(t, handler, "ONCE", "A mention that is gone")
	gone := rig.StrandMentions(issue, 1, "10 minutes", false)
	ctx := context.Background()
	owed, _, err := api.ServerUndeliverableDeliveriesForTest(served, ctx)
	if err != nil || len(owed) != 1 {
		t.Fatalf("the pass reads %v (%v), want the one attempt whose mention is gone", owed, err)
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := store.LockOwner(ctx, holder, store.IssueOwner(issue)); err != nil {
		t.Fatalf("hold the comment's owner lock: %v", err)
	}
	other := api.NewServerForTest(core.ServerFieldsForTest{Deps: served.Deps})
	other.Deps.Store = storetest.Reopened(t, database, func(*pgxpool.Config) {})
	settleIn := func(process *api.ServerForTest) func() (bool, error) {
		letSettlementsQueueAtOnce(process.Deps.Store)
		return func() (bool, error) { return api.ServerSettleUndeliverableMentionForTest(process, ctx, owed[0]) }
	}
	lapse := func() (bool, error) {
		return true, pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if err := store.LockOwner(ctx, tx, store.IssueOwner(issue)); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `update comment_deliveries set claimed_at = now() - interval '10 minutes' where comment_id = any($1::uuid[])`, gone)
			return err
		})
	}
	type answer struct {
		done bool
		err  error
	}
	steps := []struct {
		name string
		run  func() (bool, error)
		want bool
	}{{"the first settle", settleIn(served), true}, {"the lapse of its claim", lapse, true}, {"the second settle", settleIn(other), false}}
	answers := make([]chan answer, len(steps))
	for i, step := range steps {
		answers[i] = make(chan answer, 1)
		go func() {
			done, err := step.run()
			answers[i] <- answer{done, err}
		}()
		storetest.WaitForLockWaiters(t, holder, i+1)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the owner lock: %v", err)
	}
	for i, step := range steps {
		if got := testwait.Receive(t, step.name+" to answer", answers[i]); got.err != nil || got.done != step.want {
			t.Errorf("%s = %v (%v), want %v", step.name, got.done, got.err, step.want)
		}
	}
	if receipts := rig.Count(`select count(*) from events where type = 'comment.delivery' and payload->>'comment_id' = any($1::text[])`, gone); receipts != 1 {
		t.Errorf("the attempt has %d receipts after two settles, want 1", receipts)
	}
}

// The sweep settles a mention attempt nothing can send under the comment's owner lock, taken
// before the attempt's update (settleUndeliverableMention), so a writer of the comment that holds
// that lock - an edit that puts the mention back - is waited for, and the settle waits for it
// holding no transaction id. The test holds the lock and requires exactly that, then lets the
// settle through and requires the attempt settled failed.
func TestTheSweepSettlesAnUndeliverableMentionBehindItsOwnersLockHoldingNoTransactionID(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	rig := testserver.SweepRig{T: t, Database: database}
	issue := testserver.CreateTestIssue(t, handler, "STUCK", "A mention that is gone")
	gone := rig.StrandMentions(issue, 1, "10 minutes", false)
	ctx := context.Background()
	owed, _, err := api.ServerUndeliverableDeliveriesForTest(served, ctx)
	if err != nil || len(owed) != 1 {
		t.Fatalf("the pass reads %v (%v), want the one attempt whose mention is gone", owed, err)
	}

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := store.LockOwner(ctx, holder, store.IssueOwner(issue)); err != nil {
		t.Fatalf("hold the comment's owner lock: %v", err)
	}
	letSettlementsQueueAtOnce(database)
	type settle struct {
		settled bool
		err     error
	}
	settled := make(chan settle, 1)
	go func() {
		ok, err := api.ServerSettleUndeliverableMentionForTest(served, ctx, owed[0])
		settled <- settle{settled: ok, err: err}
	}()
	if early, answered, holdingXid := storetest.AwaitOwnerLockWaiter(t, database, "the sweep's settle", settled); answered {
		t.Fatalf("the settle answered (%v, %v) while this test held the comment's owner lock", early.settled, early.err)
	} else if holdingXid != 0 {
		t.Fatalf("the settle waits for the comment's owner lock with a transaction id already open: it failed the " +
			"attempt before it took that lock, under a writer holding the comment's owner")
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the owner lock: %v", err)
	}
	if got := testwait.Receive(t, "the settle's answer once the owner lock was released", settled); got.err != nil || !got.settled {
		t.Fatalf("the settle once the lock was released = %v (%v), want the attempt settled", got.settled, got.err)
	}
	if failed := rig.Count(`select count(*) from comment_deliveries where comment_id = any($1::uuid[]) and state = 'failed'`, gone); failed != 1 {
		t.Fatalf("%d attempts of the stranded mention are failed, want its one", failed)
	}
}

// A mention attempt a later attempt overtook, and that no sender ever settled, is settled
// superseded by the delivery sweep: the attempt that overtook it delivered the comment, so the
// rule that decides what stands (model.MentionAttemptStandsSQL) leaves nothing to send, and
// without the sweep's settle pass the attempt would stay pending for good. The sweep settles it
// failed with possiblySentSupersededText, gives its claim back, appends the attempt's one
// comment.delivery receipt stating that outcome and sends nothing. That pass
// (settleSupersededMentions) is one of the two this issue keeps running in production
// (server.go, SettleDeliveries).
//
// The overtaken attempt is left as the build before the delivery intents left it
// (asAnOlderBuildsAttempt): pending, claim-free and with no intent of its own, which is what the
// sweep takes. The Retry's own attempt is sent by this build's relay (relaySeededIntents), as
// every attempt of this build is (dispatch://INFRA-7343).
func TestTheSweepSettlesAnOvertakenAttemptNoSenderSettled(t *testing.T) {
	t.Parallel()
	listener, state := apitest.NewMentionListener(t)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		EnvoyURL: listener.URL,
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "An overtaken attempt", "before")
	comment := apitest.PostMentionOfS1(t, handler, issue.Key, "the overtaken one")
	retry := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment+"/deliveries",
		map[string]any{"delivery": "steer"}, "alice")
	if retry.Code != http.StatusCreated {
		t.Fatalf("retry the mention: status=%d body=%s", retry.Code, retry.Body.String())
	}
	apitest.AsAnOlderBuildsAttempt(t, database, comment, 1, 0)
	testserver.RelaySeededIntents(t, served, database, comment)
	sent := testserver.WaitForCommentDeliveries(t, database, comment, "the Retry's attempt sent",
		func(attempts []model.CommentDelivery) bool {
			return len(attempts) == 2 && attempts[1].State == "sent"
		})
	if sent[0].State != "pending" {
		t.Fatalf("the attempt the Retry overtook = %#v, want it still pending: the Retry settled nothing of it", sent[0])
	}

	if err := api.ServerSettleOwedDeliveriesForTest(served, context.Background()); err != nil {
		t.Fatalf("resume the owed deliveries: %v", err)
	}
	settled := testserver.WaitForCommentDeliveries(t, database, comment, "both attempts settled",
		func(attempts []model.CommentDelivery) bool {
			return len(attempts) == 2 && attempts[0].State != "pending" && attempts[1].State != "pending"
		})
	if settled[0].State != "failed" || settled[0].Error == nil || *settled[0].Error != conversations.PossiblySentSupersededTextForTest {
		t.Fatalf("the attempt the Retry overtook = %#v, want the sweep to have settled it superseded: "+
			"the attempt that overtook it delivered the comment", settled[0])
	}
	if !apitest.UnclaimedSettled(t, database, comment, "session:s1", 1) {
		t.Fatal("the attempt the sweep superseded kept a claim")
	}
	if receipts, row := apitest.CommentDeliveryReceipts(t, database, comment, "session:s1", 1),
		apitest.CommentAttemptRow(t, database, comment, "session:s1", 1); receipts != row {
		t.Fatalf("the comment.delivery receipts of the attempt the sweep superseded = %q, want the one receipt %q its settle appended",
			receipts, row)
	}
	if sends := state.BodiesTo("s1"); len(sends) != 1 {
		t.Fatalf("the listener took %v of the comment, want the Retry's send alone: a superseded attempt "+
			"is settled, never sent", sends)
	}
}

func startResumeSweep(t *testing.T, ticks *clocktest.Fake, interval time.Duration, leases duty.Leases, settle func(context.Context) error) <-chan error {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	finished := make(chan struct{})
	testcleanup.Add(t, func() {
		stop()
		testwait.Receive(t, "the single resume pass to release its lease", finished)
	})
	answer := make(chan error, 1)
	first := ticks.Now().Add(interval)
	go func() {
		defer close(finished)
		var err error
		conversations.RunDeliveryResumeOnForTest(ctx, ticks, interval, leases, func(ctx context.Context) error {
			defer stop()
			err = settle(ctx)
			return err
		})
		answer <- err
	}()
	ticks.AwaitArmedAt(t, "the resume loop's first tick", first)
	ticks.Set(first)
	return answer
}

func strandedSideQuestionsOn(t *testing.T, handler http.Handler, rig testserver.SweepRig, project string, count int, ago string) []string {
	t.Helper()
	testserver.CreateTestIssue(t, handler, project, "Owed side questions")
	document := testserver.CreateProjectDocument(t, handler, project, "Glossary", "# Glossary\n\nA word.\n").ID
	return rig.StrandSideQuestions(document, count, ago)
}

func TestTheDeliveryResumeRunsUnderALeaseOfItsOwn(t *testing.T) {
	t.Parallel()
	listener, _, started, release := stallingSweepListener(t)
	defer release()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		EnvoyURL: listener.URL, Clock: clocktest.Held(),
	})
	rig := testserver.SweepRig{T: t, Database: database}
	strandedSideQuestionsOn(t, handler, rig, "RESUME", graph.DeliverySweepWorkersForTest+1, "30 seconds")
	ticks := clocktest.New(time.Now())
	deliveryDone := startResumeSweep(t, ticks, usecases.MaintenanceSweepInterval, apitest.SweepLeases(t, database), api.ServerSettleOwedDeliveriesFuncForTest(served))
	for range graph.DeliverySweepWorkersForTest {
		testwait.Receive(t, "each resume worker's send to stall", started)
	}

	ctx := context.Background()
	held, err := duty.LeaseHeld(ctx, database.Pool, conversations.DeliveryResumeLease)
	if err != nil || !held {
		t.Fatalf("delivery-resume is held during the send = %t, %v; want true", held, err)
	}
	second := storetest.SecondProcess(t, database)
	maintenanceLeases := apitest.SweepLeases(t, second)
	ticks.Advance(time.Second)
	next := ticks.Now().Add(usecases.MaintenanceSweepInterval)
	apitest.RunSweep(t, func(ctx context.Context) {
		usecases.RunMaintenanceSweepOnForTest(ctx, ticks, second.Pool, usecases.MaintenanceSweepInterval, maintenanceLeases)
	})
	for range 2 {
		rig.Exec(apitest.SeedExpiredSweepKeys, 1)
		ticks.AwaitArmedAt(t, "the other runner's maintenance tick", next)
		ticks.Set(next)
		testwait.Until(t, "maintenance to delete the key while the resume's send is held", func() (int, bool) {
			left := rig.Count(`select count(*) from request_keys where idempotency_key = 'sweep-1'`)
			return left, left == 0
		})
		next = next.Add(usecases.MaintenanceSweepInterval)
	}
	release()
	if err := testwait.Receive(t, "the delivery resume to finish", deliveryDone); err != nil {
		t.Fatal(err)
	}
	if left := rig.Count(`select count(*) from definitions where question_owed`); left != 1 {
		t.Errorf("owed side questions after the stalled pass crosses its cutoff: %d, want the unstarted one", left)
	}
}

type resumeSweepTraceKey struct{}

func TestAResumePassStartsNoRoundReadOrSendAfterItsCutoff(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, after       string
		mentions, settled int
	}{
		{name: "before a read", after: "from definitions"},
		{name: "inside a settle round", after: "commit", mentions: 100, settled: 40},
		{name: "between settle rounds", after: "commit", mentions: 101, settled: 100},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ticks := clocktest.New(time.Now())
			var crossed bool
			var seen int
			var late []string
			trace := &apitest.SweepQueryTrace{
				Match: func(ctx context.Context, sql string) bool {
					return ctx.Value(resumeSweepTraceKey{}) == true && sql != "rollback"
				},
				Start: func(sql string) {
					if crossed {
						late = append(late, sql)
					}
				},
				End: func(sql string, data pgx.TraceQueryEndData) {
					matched := sql == test.after || (test.settled == 0 && strings.Contains(sql, test.after))
					if !crossed && data.Err == nil && matched {
						seen++
						if seen == max(1, test.settled) {
							crossed = true
							ticks.Advance(usecases.MaintenanceSweepInterval)
						}
					}
				},
			}
			listener, sends := apitest.NewBroadcastListener(t, apitest.AgentSessions)
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				EnvoyURL: listener.URL, Clock: clocktest.Held(), Tracer: trace,
			})
			rig := testserver.SweepRig{T: t, Database: database}
			issue := testserver.CreateTestIssue(t, handler, "CUT", "Resume cutoff")
			if test.mentions > 0 {
				rig.StrandMentions(issue, test.mentions, "10 minutes", false)
			} else {
				document := testserver.CreateProjectDocument(t, handler, "CUT", "Glossary", "# Glossary\n\nA word.\n").ID
				rig.StrandSideQuestions(document, 1, "30 seconds")
			}
			done := startResumeSweep(t, ticks, usecases.MaintenanceSweepInterval, apitest.SweepLeases(t, database), func(ctx context.Context) error {
				return api.ServerSettleOwedDeliveriesForTest(served, context.WithValue(ctx, resumeSweepTraceKey{}, true))
			})
			if err := testwait.Receive(t, "the pass to leave the remaining attempts owed", done); err != nil {
				t.Fatal(err)
			}
			if !crossed || len(late) != 0 {
				t.Errorf("cutoff crossed=%t; %d statements started after it", crossed, len(late))
				if len(late) != 0 {
					t.Logf("first late statement: %s", late[0])
				}
			}
			if pending := rig.Count(`select count(*) from comment_deliveries where state = 'pending'`); pending != test.mentions-test.settled {
				t.Errorf("pending mention attempts: %d, want %d", pending, test.mentions-test.settled)
			}
			if keys := apitest.KeysOf(sends); len(keys) != 0 {
				t.Errorf("listener received %v, want no sends", keys)
			}
		})
	}
	t.Run("in the feed loop", func(t *testing.T) {
		t.Parallel()
		listener, sends, started, release := stallingSweepListener(t)
		defer release()
		handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
			EnvoyURL: listener.URL, Clock: clocktest.Held(),
		})
		rig := testserver.SweepRig{T: t, Database: database}
		strandedSideQuestionsOn(t, handler, rig, "FEED", conversationkit.DeliverySweepBatchForTest, "30 seconds")
		ticks := clocktest.New(time.Now())
		done := startResumeSweep(t, ticks, usecases.MaintenanceSweepInterval, apitest.SweepLeases(t, database), api.ServerSettleOwedDeliveriesFuncForTest(served))
		for range graph.DeliverySweepWorkersForTest {
			testwait.Receive(t, "each worker to be busy with an owed send", started)
		}
		ticks.Advance(usecases.MaintenanceSweepInterval)
		release()
		if err := testwait.Receive(t, "the pass to finish its started sends", done); err != nil {
			t.Fatal(err)
		}
		if keys := apitest.KeysOf(sends); len(keys) != graph.DeliverySweepWorkersForTest {
			t.Errorf("listener received %d sends, want %d", len(keys), graph.DeliverySweepWorkersForTest)
		}
	})
	t.Run("in the resume of stopped Defines", func(t *testing.T) {
		t.Parallel()
		for _, test := range []struct{ name, after string }{
			{name: "before their read", after: "select id::text from definitions"},
			{name: "between their read and a resume", after: "select id::text, person from definitions"},
		} {
			t.Run(test.name, func(t *testing.T) {
				t.Parallel()
				ticks := clocktest.New(time.Now())
				var crossed bool
				var late []string
				trace := &apitest.SweepQueryTrace{
					Match: func(ctx context.Context, sql string) bool {
						return ctx.Value(resumeSweepTraceKey{}) == true && sql != "rollback"
					},
					Start: func(sql string) {
						if crossed {
							late = append(late, sql)
						}
					},
					End: func(sql string, data pgx.TraceQueryEndData) {
						if !crossed && data.Err == nil && strings.Contains(sql, test.after) {
							crossed = true
							ticks.Advance(usecases.MaintenanceSweepInterval)
						}
					},
				}
				listener, _ := apitest.NewBroadcastListener(t, apitest.AgentSessions)
				handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
					EnvoyURL: listener.URL, Clock: clocktest.Held(), Tracer: trace,
					RewriteDefine: requestkit.NewRewriteDefine(core.RewriteDefineConfig{Model: apitest.StandInModel(modeltest.New(t).URL), Rules: reviewer.DefaultRules}),
				})
				rig := testserver.SweepRig{T: t, Database: database}
				testserver.CreateTestIssue(t, handler, "STOP", "Stopped Defines at the cutoff")
				document := testserver.CreateProjectDocument(t, handler, "STOP", "Glossary", "# Glossary\n\nA word.\n").ID
				stopped := rig.StrandStoppedDefine(document)
				run := rig.DefineRun(stopped)
				pass := context.WithValue(context.Background(), core.SweepCutoffKeyForTest{},
					*core.NewSweepCutoffForTest(core.SweepCutoffFieldsForTest{Clock: ticks, At: ticks.Now().Add(usecases.MaintenanceSweepInterval)}))
				if err := api.ServerSettleOwedDeliveriesForTest(served, context.WithValue(pass, resumeSweepTraceKey{}, true)); err != nil {
					t.Fatal(err)
				}
				if !crossed || len(late) != 0 {
					t.Errorf("cutoff crossed=%t; %d statements started after it", crossed, len(late))
					if len(late) != 0 {
						t.Logf("first late statement: %s", late[0])
					}
				}
				if resumed := rig.DefineRun(stopped); resumed != run {
					t.Errorf("the stopped Define went from %s to %s; want it left for a later pass, the cutoff having come %s",
						run, resumed, test.name)
				}
			})
		}
	})
}

// TestAResumePassNamesEachSweepThatItsEndCutsOff ends a resume pass after one statement, or in the
// claim of a stopped Define. The log names once each sweep that still has work then, and each that
// the pass has not begun. A stop of the process names none.
//
//nolint:paralleltest // it swaps the default logger (apitest.CaptureLog, logtest.SetDefault).
func TestAResumePassNamesEachSweepThatItsEndCutsOff(t *testing.T) {
	strandQuestion := func(rig testserver.SweepRig, _, document string) { rig.StrandSideQuestions(document, 1, "30 seconds") }
	strandDefine := func(rig testserver.SweepRig, _, document string) { rig.StrandStoppedDefine(document) }
	strandMentions := func(rig testserver.SweepRig, issue, _ string) { rig.StrandMentions(issue, 2, "10 minutes", false) }
	for _, test := range []struct {
		name, after     string
		claim, shutdown bool
		strand          func(rig testserver.SweepRig, issue, document string)
		want            []string
	}{
		{name: "before the read of the owed side questions", after: "update definitions set", strand: strandQuestion,
			want: []string{"owed side questions", "stopped Defines", "undeliverable mentions", "superseded mentions"}},
		{name: "before the send of the owed side questions", after: "select id::text from definitions", strand: strandQuestion,
			want: []string{"stopped Defines", "undeliverable mentions", "superseded mentions", "owed side questions"}},
		{name: "between the read of the stopped Defines and a resume", after: "select id::text, person from definitions", strand: strandDefine,
			want: []string{"stopped Defines", "undeliverable mentions", "superseded mentions"}},
		{name: "in the claim of the last stopped Define", after: "select id::text, person from definitions", claim: true, strand: strandDefine,
			want: []string{"stopped Defines", "undeliverable mentions", "superseded mentions"}},
		{name: "between two undeliverable mentions", after: "commit", strand: strandMentions,
			want: []string{"undeliverable mentions", "superseded mentions"}},
		{name: "between two undeliverable mentions at a shutdown", after: "commit", shutdown: true, strand: strandMentions},
		{name: "between two superseded mentions", after: "commit", strand: func(rig testserver.SweepRig, issue, _ string) {
			rig.Exec(`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
				select id::uuid, 'session:s1', 2, 'steer', 's1', 'sent' from unnest($1::text[]) id`,
				rig.StrandMentions(issue, 2, "10 minutes", true))
		}, want: []string{"superseded mentions"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			ticks := clocktest.New(time.Now())
			process, shutDown := context.WithCancel(t.Context())
			defer shutDown()
			var claiming, ended atomic.Bool
			end := func() {
				switch {
				case !ended.CompareAndSwap(false, true):
				case test.shutdown:
					shutDown()
				default:
					ticks.Advance(usecases.MaintenanceSweepInterval)
				}
			}
			trace := acquireTrace{
				SweepQueryTrace: &apitest.SweepQueryTrace{
					Match: func(ctx context.Context, sql string) bool {
						return ctx.Value(resumeSweepTraceKey{}) == true && strings.HasPrefix(sql, test.after)
					},
					End: func(string, pgx.TraceQueryEndData) {
						if test.claim {
							claiming.Store(true)
						} else {
							end()
						}
					},
				},
				acquire: func(ctx context.Context) {
					if claiming.Load() && ctx.Value(resumeSweepTraceKey{}) == nil {
						end()
					}
				},
			}
			listener, _ := apitest.NewBroadcastListener(t, apitest.AgentSessions)
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				EnvoyURL: listener.URL, Clock: clocktest.Held(), Tracer: trace,
				RewriteDefine: requestkit.NewRewriteDefine(core.RewriteDefineConfig{Model: apitest.StandInModel(modeltest.New(t).URL), Rules: reviewer.DefaultRules}),
			})
			issue := testserver.CreateTestIssue(t, handler, "CUT", "Resume cutoff")
			document := testserver.CreateProjectDocument(t, handler, "CUT", "Glossary", "# Glossary\n\nA word.\n").ID
			test.strand(testserver.SweepRig{T: t, Database: database}, issue, document)
			pass, stop := core.WithSweepCutoffForTest(process, ticks, usecases.MaintenanceSweepInterval)
			defer stop()
			logged := apitest.CaptureLog(t)
			if err := api.ServerSettleOwedDeliveriesForTest(served, context.WithValue(pass, resumeSweepTraceKey{}, true)); err != nil {
				t.Fatalf("the stopped pass answered %v, want no failure", err)
			}
			if !ended.Load() {
				t.Fatalf("control: the pass never came to its end after a statement that starts with %q", test.after)
			}
			if named := apitest.SweepsCutOff(t, logged); !slices.Equal(named, test.want) {
				t.Errorf("the log names the cut-off sweeps %q, want %q:\n%s", named, test.want, logged)
			}
		})
	}
}

type settlementLockTrace struct {
	t      *testing.T
	wall   clock.Clock
	result chan error
}

type attemptUpdateKey struct{}

func (tr *settlementLockTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if core.SweepCutoffClockOfForTest(core.SweepCutoffFromForTest(ctx)) != tr.wall || !strings.Contains(data.SQL, "update comment_deliveries") {
		return ctx
	}
	if _, err := conn.Exec(ctx, `set local statement_timeout = 0`); err != nil {
		tr.t.Errorf("isolate the attempt's lock timeout: %v", err)
	}
	return context.WithValue(ctx, attemptUpdateKey{}, true)
}

func (tr *settlementLockTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if ctx.Value(attemptUpdateKey{}) != true {
		return
	}
	select {
	case tr.result <- data.Err:
	default:
		tr.t.Error("the cutoff pass updated the attempt more than once")
	}
}

func TestASettlementWaitingOnItsAttemptsRowAcrossTheCutoffRollsBack(t *testing.T) {
	t.Parallel()
	for _, superseded := range []bool{false, true} {
		name := "undeliverable"
		if superseded {
			name = "superseded"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			wall := clock.Real()
			lockResult := make(chan error, 1)
			trace := &settlementLockTrace{t: t, wall: wall, result: lockResult}
			listener, _ := apitest.NewBroadcastListener(t, apitest.AgentSessions)
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				EnvoyURL: listener.URL, Clock: clocktest.Held(), Tracer: trace,
			})
			rig := testserver.SweepRig{T: t, Database: database}
			issue := testserver.CreateTestIssue(t, handler, "LOCK", "Attempt held at the cutoff")
			id := rig.StrandMentions(issue, 1, "10 minutes", superseded)[0]
			if superseded {
				rig.Exec(`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
					values ($1, 'session:s1', 2, 'steer', 's1', 'sent')`, id)
			}
			ctx := context.Background()
			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(ctx) }()
			if _, err := holder.Exec(ctx, `select from comment_deliveries where comment_id = $1 and attempt = 1 for update`, id); err != nil {
				t.Fatal(err)
			}
			ticks := clocktest.New(time.Now())
			leases := apitest.SweepLeases(t, database)
			var cutoff core.SweepCutoffForTest
			done := startResumeSweep(t, ticks, usecases.MaintenanceSweepInterval, leases, func(ctx context.Context) error {
				ctx, stop := context.WithTimeout(ctx, 5*time.Second)
				defer stop()
				cutoff = *core.NewSweepCutoffForTest(core.SweepCutoffFieldsForTest{Clock: wall, At: wall.Now().Add(time.Second)})
				return api.ServerSettleOwedDeliveriesForTest(served, context.WithValue(ctx, core.SweepCutoffKeyForTest{}, cutoff))
			})
			storetest.WaitForLockWaiters(t, holder, 1)
			if err := testwait.Receive(t, "the interrupted settlement to roll back", done); err != nil {
				t.Fatal(err)
			}
			select {
			case err = <-lockResult:
			default:
				t.Fatal("pgx did not trace Postgres' answer to the blocked update")
			}
			if state := store.ReadSQLState(err); !state.Is(pgerrcode.LockNotAvailable) || !strings.Contains(state.PgError().Message, "due to lock timeout") {
				t.Fatalf("the update returned %v, want Postgres lock_timeout (%s)", err, pgerrcode.LockNotAvailable)
			}
			if err := wall.Sleep(ctx, core.SweepCutoffAtForTest(&cutoff).Sub(wall.Now())); err != nil {
				t.Fatal(err)
			}
			if pending := rig.Count(`select count(*) from comment_deliveries where comment_id = $1 and attempt = 1 and state = 'pending'`, id); pending != 1 {
				t.Fatalf("pending attempts after the cutoff: %d, want 1", pending)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			done = startResumeSweep(t, ticks, usecases.MaintenanceSweepInterval, leases, api.ServerSettleOwedDeliveriesFuncForTest(served))
			if err := testwait.Receive(t, "the next pass to settle the attempt", done); err != nil {
				t.Fatal(err)
			}
			if failed := rig.Count(`select count(*) from comment_deliveries where comment_id = $1 and attempt = 1 and state = 'failed'`, id); failed != 1 {
				t.Errorf("failed attempts after the next pass: %d, want 1", failed)
			}
		})
	}
}

func TestTheCutoffOfASweepEndsASettlementsWaitForItsTurn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		hold func(t *testing.T, database *store.Store, issue string) (release func())
		wait func(t *testing.T, database *store.Store, done <-chan error) (error, bool)
	}{
		{"in memory, behind a write of its own process",
			func(t *testing.T, database *store.Store, issue string) func() {
				return storetest.HoldInTurn(t, database, store.IssueOwner(issue))
			},
			func(t *testing.T, database *store.Store, done <-chan error) (error, bool) {
				return storetest.AwaitWriterInMemory(t, database, "the sweep's settlement", done)
			}},
		{"in Postgres, behind a write of another process",
			func(t *testing.T, database *store.Store, issue string) func() {
				return apitest.HoldIssueElsewhere(t, database, issue).Release
			},
			func(t *testing.T, database *store.Store, done <-chan error) (error, bool) {
				err, early, _ := storetest.AwaitOwnerLockWaiter(t, database, "the sweep's settlement", done)
				return err, early
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener, _ := apitest.NewBroadcastListener(t, apitest.AgentSessions)
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Clock: clocktest.Held()})
			rig := testserver.SweepRig{T: t, Database: database}
			issue := testserver.CreateTestIssue(t, handler, "TURN", "Owner held at the cutoff")
			apitest.AwaitNoSettlementOwed(t, database)
			id := rig.StrandMentions(issue, 1, "10 minutes", false)[0]
			letSettlementsQueueAtOnce(database)
			release := row.hold(t, database, issue)
			attempts := func(state string) int {
				return rig.Count(`select count(*) from comment_deliveries where comment_id = $1 and attempt = 1 and state = '`+state+`'`, id)
			}
			ticks := clocktest.New(time.Now())
			leases := apitest.SweepLeases(t, database)
			done := startResumeSweep(t, ticks, usecases.MaintenanceSweepInterval, leases, api.ServerSettleOwedDeliveriesFuncForTest(served))
			if err, early := row.wait(t, database, done); early {
				t.Fatalf("the pass returned while the issue was busy: %v", err)
			}
			ticks.Advance(usecases.MaintenanceSweepInterval)
			if err := testwait.Receive(t, "the pass to end at its cutoff while the issue is busy", done); err != nil {
				t.Fatalf("the pass ended at its cutoff with %v, want no error", err)
			}
			if waiting := database.Pool.WritersInMemoryForTest(); waiting != 0 {
				t.Errorf("%d writers wait in memory after the cutoff, want none", waiting)
			}
			testwait.Until(t, "no backend to wait for the issue after the cutoff", func() (int, bool) {
				waiting, _ := storetest.OwnerLockWaiters(t, database)
				return waiting, waiting == 0
			})
			if pending := attempts("pending"); pending != 1 {
				t.Fatalf("pending attempts after the cutoff: %d, want 1", pending)
			}
			release()
			done = startResumeSweep(t, ticks, usecases.MaintenanceSweepInterval, leases, api.ServerSettleOwedDeliveriesFuncForTest(served))
			if err := testwait.Receive(t, "the next pass to settle the attempt", done); err != nil {
				t.Fatal(err)
			}
			if failed := attempts("failed"); failed != 1 {
				t.Errorf("failed attempts after the next pass: %d, want 1", failed)
			}
		})
	}
}

func TestTheTwoSettlementsOfASweepLetTheWritesGoFirstForOneTime(t *testing.T) {
	t.Parallel()
	listener, _ := apitest.NewBroadcastListener(t, apitest.AgentSessions)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Clock: clocktest.Held()})
	rig := testserver.SweepRig{T: t, Database: database}
	unsendable := testserver.CreateTestIssue(t, handler, "CANNOT", "A busy issue with attempts that nothing can send")
	overtaken := testserver.CreateTestIssue(t, handler, "LATER", "A busy issue with attempts that later ones replaced")
	free := testserver.CreateTestIssue(t, handler, "FREE", "A free issue behind both")
	apitest.AwaitNoSettlementOwed(t, database)
	owed := rig.StrandMentions(unsendable, 2, "30 minutes", false)
	replaced := append(rig.StrandMentions(overtaken, 2, "20 minutes", true), rig.StrandMentions(free, 1, "10 minutes", true)...)
	rig.Exec(`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
		select id::uuid, 'session:s1', 2, 'steer', 's1', 'sent' from unnest($1::text[]) id`, replaced)
	storetest.RequireOneTimeToGiveWay(t, database, store.IssueOwner(unsendable), store.IssueOwner(overtaken), func(ctx context.Context) error {
		pass, stop := core.WithSweepCutoffForTest(poolguard.WithTransactionTracking(ctx), clock.Real(), time.Hour)
		defer stop()
		return api.ServerSettleOwedDeliveriesForTest(served, pass)
	})
	if failed := rig.Count(`select count(*) from comment_deliveries where attempt = 1 and state = 'failed'`); failed != len(owed)+len(replaced) {
		t.Errorf("%d attempts are settled after the pass, want %d", failed, len(owed)+len(replaced))
	}
}

func TestASettlementOfTheSweepWaitsForItsTurnWithoutAConnection(t *testing.T) {
	t.Parallel()
	for _, superseded := range []bool{false, true} {
		name := "undeliverable"
		if superseded {
			name = "superseded"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			listener, _ := apitest.NewBroadcastListener(t, apitest.AgentSessions)
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Clock: clocktest.Held()})
			rig := testserver.SweepRig{T: t, Database: database}
			issue := testserver.CreateTestIssue(t, handler, "TURN", "A busy issue with an attempt to settle")
			apitest.AwaitNoSettlementOwed(t, database)
			id := rig.StrandMentions(issue, 1, "10 minutes", superseded)[0]
			if superseded {
				rig.Exec(`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
					values ($1, 'session:s1', 2, 'steer', 's1', 'sent')`, id)
			}
			published, unsubscribe := served.Deps.Events.Subscribe()
			defer unsubscribe()
			storetest.RequireWaitWithoutConnection(t, database, store.IssueOwner(issue), "the sweep", func(ctx context.Context) error {
				pass, stop := core.WithSweepCutoffForTest(poolguard.WithTransactionTracking(ctx), clock.Real(), time.Hour)
				defer stop()
				return api.ServerSettleOwedDeliveriesForTest(served, pass)
			})
			if failed := rig.Count(`select count(*) from comment_deliveries where comment_id = $1 and attempt = 1 and state = 'failed'`, id); failed != 1 {
				t.Errorf("failed attempts after the pass: %d, want 1", failed)
			}
			if receipts := rig.Count(`select count(*) from events where type = 'comment.delivery' and payload->>'comment_id' = $1`, id); receipts != 1 {
				t.Errorf("the attempt has %d receipts, want 1", receipts)
			}
			if sent := len(published); sent != 1 {
				t.Errorf("the broker's subscriber holds %d events, want the receipt alone", sent)
			}
		})
	}
}

func stallingSweepListener(t *testing.T) (*httptest.Server, *apitest.BroadcastListener, <-chan struct{}, func()) {
	t.Helper()
	release, letGo := apitest.HeldUntilReleased(t)
	started := make(chan struct{}, graph.DeliverySweepWorkersForTest)
	listener, sends := apitest.NewBroadcastListener(t, apitest.AgentSessions, func(_ http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send" {
			select {
			case started <- struct{}{}:
			default:
			}
			<-release
		}
		return false
	})
	return listener, sends, started, letGo
}

func TestAResumePassSendsTheOwedSideQuestionsBeforeItSettles(t *testing.T) {
	t.Parallel()
	listener, sends, started, release := stallingSweepListener(t)
	defer release()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		EnvoyURL: listener.URL, Clock: clocktest.Held(),
	})
	rig := testserver.SweepRig{T: t, Database: database}
	issue := testserver.CreateTestIssue(t, handler, "FIRST", "Side questions before the settle rounds")
	unsendable := rig.StrandMentions(issue, 3, "10 minutes", false)
	document := testserver.CreateProjectDocument(t, handler, "FIRST", "Glossary", "# Glossary\n\nA word.\n").ID
	ids := rig.StrandSideQuestions(document, graph.DeliverySweepWorkersForTest+1, "30 seconds")
	lapsed := rig.StrandSideQuestions(document, 1, fmt.Sprintf("%d seconds", int((core.SideQuestionWaitForTest+time.Second).Seconds())))[0]
	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := store.LockOwner(ctx, holder, store.IssueOwner(issue)); err != nil {
		t.Fatal(err)
	}
	ticks := clocktest.New(time.Now())
	done := startResumeSweep(t, ticks, usecases.MaintenanceSweepInterval, apitest.SweepLeases(t, database), api.ServerSettleOwedDeliveriesFuncForTest(served))
	for range graph.DeliverySweepWorkersForTest {
		testwait.Receive(t, "each side question's send to start while the settle round waits on the owner lock", started)
	}
	testwait.Until(t, "the lapsed side question to be cleared while the mention round waits on the owner lock", func() (int, bool) {
		cleared := rig.Count(`select count(*) from definitions
			where id = $1::uuid and not question_owed and writer is null and agent_question is null`, lapsed)
		return cleared, cleared == 1
	})
	if settled := rig.Count(`select count(*) from comment_deliveries where state <> 'pending'`); settled != 0 {
		t.Fatalf("settled attempts while the owner lock is held: %d, want 0", settled)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the settle rounds to settle every unsendable attempt while the sends are held", func() (int, bool) {
		left := rig.Count(`select count(*) from comment_deliveries where state = 'pending'`)
		return left, left == 0
	})
	select {
	case err := <-done:
		t.Fatalf("the pass returned %v before its sends answered", err)
	default:
	}
	release()
	if err := testwait.Receive(t, "the pass to return once its sends settle", done); err != nil {
		t.Fatal(err)
	}
	want := make([]string, len(ids))
	for i, id := range ids {
		want[i] = "definition:" + id
	}
	slices.Sort(want)
	if keys := apitest.KeysOf(sends); !slices.Equal(keys, want) {
		t.Errorf("listener receipt keys: %v, want each side question once: %v", keys, want)
	}
	if failed := rig.Count(`select count(*) from comment_deliveries where state = 'failed' and comment_id = any($1::uuid[])`, unsendable); failed != len(unsendable) {
		t.Errorf("failed unsendable attempts: %d, want %d", failed, len(unsendable))
	}
}

// A failed read of the stopped Defines a pass would resume costs the pass nothing else: the pass
// logs it and still clears the side question whose wait ended, sends the owed one and settles the
// mention attempt nothing can send. The read fails on a column of definitions that only it reads
// (heartbeat_at), renamed in this test's own database.
//
// Negative control: the resume of stopped Defines run first and its error returned.
func TestAFailedReadOfTheStoppedDefinesLeavesTheRestOfTheResumePass(t *testing.T) {
	t.Parallel()
	readFailure := make(chan error, 1)
	trace := &apitest.SweepQueryTrace{
		Match: func(_ context.Context, sql string) bool {
			return strings.Contains(sql, "select id::text, person from definitions")
		},
		End: func(_ string, data pgx.TraceQueryEndData) {
			select {
			case readFailure <- data.Err:
			default:
			}
		},
	}
	listener, sends := apitest.NewBroadcastListener(t, apitest.AgentSessions)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		EnvoyURL: listener.URL, Clock: clocktest.Held(), Tracer: trace,
		RewriteDefine: requestkit.NewRewriteDefine(core.RewriteDefineConfig{Model: apitest.StandInModel(modeltest.New(t).URL), Rules: reviewer.DefaultRules}),
	})
	rig := testserver.SweepRig{T: t, Database: database}
	issue := testserver.CreateTestIssue(t, handler, "UNREAD", "A failed read of the stopped Defines")
	unsendable := rig.StrandMentions(issue, 1, "10 minutes", false)[0]
	document := testserver.CreateProjectDocument(t, handler, "UNREAD", "Glossary", "# Glossary\n\nA word.\n").ID
	owed := rig.StrandSideQuestions(document, 1, "30 seconds")[0]
	lapsed := rig.StrandSideQuestions(document, 1, fmt.Sprintf("%d seconds", int((core.SideQuestionWaitForTest+time.Second).Seconds())))[0]
	rig.Exec(`alter table definitions rename column heartbeat_at to heartbeat_at_renamed`)

	if err := api.ServerSettleOwedDeliveriesForTest(served, context.Background()); err != nil {
		t.Fatalf("the pass returned %v; want the failed read of the stopped Defines logged, not the pass's failure", err)
	}
	select {
	case err := <-readFailure:
		if !store.ReadSQLState(err).Is(pgerrcode.UndefinedColumn) {
			t.Fatalf("the read of the stopped Defines answered %v; want %s for its renamed column", err, pgerrcode.UndefinedColumn)
		}
	default:
		t.Fatal("the pass never read the stopped Defines, so the failure this test makes never came")
	}
	if cleared := rig.Count(`select count(*) from definitions
		where id = $1::uuid and not question_owed and writer is null and agent_question is null`, lapsed); cleared != 1 {
		t.Errorf("the side question whose wait ended is cleared: %d, want 1", cleared)
	}
	if keys := apitest.KeysOf(sends); !slices.Equal(keys, []string{"definition:" + owed}) {
		t.Errorf("listener receipt keys: %v, want the owed side question's alone: definition:%s", keys, owed)
	}
	if failed := rig.Count(`select count(*) from comment_deliveries where state = 'failed' and comment_id = $1::uuid`, unsendable); failed != 1 {
		t.Errorf("failed unsendable attempts: %d, want 1", failed)
	}
}

func TestASendHandedOutBeforeTheCutoffFinishesAndThePassWaitsForIt(t *testing.T) {
	t.Parallel()
	listener, sends, started, release := stallingSweepListener(t)
	defer release()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		EnvoyURL: listener.URL, Clock: clocktest.Held(),
	})
	rig := testserver.SweepRig{T: t, Database: database}
	strandedSideQuestionsOn(t, handler, rig, "SEND", graph.DeliverySweepWorkersForTest+1, "30 seconds")
	ticks := clocktest.New(time.Now())
	done := startResumeSweep(t, ticks, usecases.MaintenanceSweepInterval, apitest.SweepLeases(t, database), api.ServerSettleOwedDeliveriesFuncForTest(served))
	for range graph.DeliverySweepWorkersForTest {
		testwait.Receive(t, "the listener to receive each worker's send before the cutoff", started)
	}
	ticks.Advance(usecases.MaintenanceSweepInterval)
	if held, err := duty.LeaseHeld(context.Background(), database.Pool, conversations.DeliveryResumeLease); err != nil || !held {
		t.Fatalf("resume lease while the send is still stalled after the cutoff = %t, %v; want true", held, err)
	}
	select {
	case err := <-done:
		t.Fatalf("the pass returned %v before the send answered", err)
	default:
	}
	release()
	if err := testwait.Receive(t, "the pass to return once the send settles", done); err != nil {
		t.Fatal(err)
	}
	if keys := apitest.KeysOf(sends); len(keys) != graph.DeliverySweepWorkersForTest {
		t.Errorf("listener receipt keys: %v, want one for each of the %d sends started before cutoff", keys, graph.DeliverySweepWorkersForTest)
	}
	if sent := rig.Count(`select count(*) from definitions where not question_owed`); sent != graph.DeliverySweepWorkersForTest {
		t.Errorf("the pass returned with %d side questions settled sent, want %d", sent, graph.DeliverySweepWorkersForTest)
	}
}

//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestASentSideQuestionWhoseRecordFailsAfterItsPassEndedIsLogged(t *testing.T) {
	listener, sends, started, release := stallingSweepListener(t)
	defer release()
	handler, database, _, registered := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		EnvoyURL: listener.URL, Clock: clocktest.Held(),
	})
	rig := testserver.SweepRig{T: t, Database: database}
	strandedSideQuestionsOn(t, handler, rig, "RECORD", 1, "30 seconds")
	ticks := clocktest.New(time.Now())
	lifetime, end := ticks.WithDeadline(t.Context(), ticks.Now().Add(2*usecases.MaintenanceSweepInterval))
	defer end()
	served := testserver.DirectServer(*api.ServerDepsForTest(registered))
	*api.ServerLifetimeForTest(served) = lifetime
	logged := apitest.CaptureLog(t)
	done := startResumeSweep(t, ticks, usecases.MaintenanceSweepInterval, apitest.SweepLeases(t, database), api.ServerSettleOwedDeliveriesFuncForTest(served))
	testwait.Receive(t, "the listener to receive the side question before the cutoff", started)
	ticks.Advance(usecases.MaintenanceSweepInterval)
	release()
	if err := testwait.Receive(t, "the pass to end", done); err != nil {
		t.Fatal(err)
	}
	if keys, claimed := apitest.KeysOf(sends), rig.Count(`select count(*) from definitions where side_question_claimed_at is not null`); len(keys) != 1 || claimed != 1 {
		t.Fatalf("the listener received %v and %d claims stay, want one side question sent and its record failed", keys, claimed)
	}
	if !strings.Contains(logged.String(), "dispatch: resume an owed side question") {
		t.Errorf("no line says that the record of the sent side question failed:\n%s", logged)
	}
}

func TestOwedSideQuestionsAStoppedResumePassLeavesAreSentOnceByTheNext(t *testing.T) {
	t.Parallel()
	listener, sends, started, release := stallingSweepListener(t)
	defer release()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		EnvoyURL: listener.URL, Clock: clocktest.Held(),
	})
	rig := testserver.SweepRig{T: t, Database: database}
	ids := strandedSideQuestionsOn(t, handler, rig, "OWED", 12, "30 seconds")
	ticks := clocktest.New(time.Now())
	leases := apitest.SweepLeases(t, database)
	done := startResumeSweep(t, ticks, usecases.MaintenanceSweepInterval, leases, api.ServerSettleOwedDeliveriesFuncForTest(served))
	for range graph.DeliverySweepWorkersForTest {
		testwait.Receive(t, "the first pass to hand out one send per worker", started)
	}
	ticks.Advance(usecases.MaintenanceSweepInterval)
	release()
	if err := testwait.Receive(t, "the first pass to finish", done); err != nil {
		t.Fatal(err)
	}
	if left := rig.Count(`select count(*) from definitions where question_owed`); left != len(ids)-graph.DeliverySweepWorkersForTest {
		t.Errorf("owed side questions after the first pass: %d, want %d", left, len(ids)-graph.DeliverySweepWorkersForTest)
	}
	done = startResumeSweep(t, ticks, usecases.MaintenanceSweepInterval, leases, api.ServerSettleOwedDeliveriesFuncForTest(served))
	if err := testwait.Receive(t, "the next pass to send what is left", done); err != nil {
		t.Fatal(err)
	}
	want := make([]string, len(ids))
	for i, id := range ids {
		want[i] = "definition:" + id
	}
	slices.Sort(want)
	if keys := apitest.KeysOf(sends); !slices.Equal(keys, want) {
		t.Errorf("listener receipt keys: %v, want each key once: %v", keys, want)
	}
	if owed := rig.Count(`select count(*) from definitions where question_owed`); owed != 0 {
		t.Errorf("side questions still owed across both passes: %d, want 0", owed)
	}
}

type acquireTrace struct {
	*apitest.SweepQueryTrace
	acquire func(context.Context)
}

func (tr acquireTrace) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	tr.acquire(ctx)
	return ctx
}

func (acquireTrace) TraceAcquireEnd(context.Context, *pgxpool.Pool, pgxpool.TraceAcquireEndData) {}

//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestAnOwedSideQuestionWhosePassEndsBeforeItsSendIsSentOnceByTheNext(t *testing.T) {
	for _, test := range []struct {
		name    string
		claimed int
	}{
		{name: "in the claim's wait for a connection"},
		{name: "between the claim and the send", claimed: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			ticks := clocktest.New(time.Now())
			var read, crossed atomic.Bool
			waiting := make(chan struct{}, graph.DeliverySweepWorkersForTest+1)
			full, letGo := apitest.HeldUntilReleased(t)
			trace := acquireTrace{
				SweepQueryTrace: &apitest.SweepQueryTrace{
					Match: func(ctx context.Context, _ string) bool { return ctx.Value(resumeSweepTraceKey{}) == true },
					End: func(sql string, data pgx.TraceQueryEndData) {
						switch {
						case data.Err != nil:
						case strings.HasPrefix(sql, "select id::text from definitions"):
							read.Store(true)
						case test.claimed > 0 && strings.Contains(sql, "side_question_claimed_at = clock_timestamp()") && crossed.CompareAndSwap(false, true):
							ticks.Advance(usecases.MaintenanceSweepInterval)
						}
					},
				},
				acquire: func(ctx context.Context) {
					if test.claimed == 0 && read.Load() && !crossed.Load() && ctx.Value(resumeSweepTraceKey{}) == true {
						waiting <- struct{}{}
						<-full
					}
				},
			}
			listener, sends := apitest.NewBroadcastListener(t, apitest.AgentSessions)
			handler, database, _, registered := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				EnvoyURL: listener.URL, Clock: clocktest.Held(),
			})
			rig := testserver.SweepRig{T: t, Database: database}
			ids := strandedSideQuestionsOn(t, handler, rig, "ENDED", graph.DeliverySweepWorkersForTest, "30 seconds")
			deps := *api.ServerDepsForTest(registered)
			deps.Store = storetest.Reopened(t, database, func(config *pgxpool.Config) {
				config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
				config.ConnConfig.Tracer = trace
			})
			served := testserver.DirectServer(deps)
			leases := apitest.SweepLeases(t, database)
			settle := func(ctx context.Context) error {
				return api.ServerSettleOwedDeliveriesForTest(served, context.WithValue(ctx, resumeSweepTraceKey{}, true))
			}
			logged := apitest.CaptureLog(t)
			done := startResumeSweep(t, ticks, usecases.MaintenanceSweepInterval, leases, settle)
			if test.claimed == 0 {
				for range cap(waiting) {
					testwait.Receive(t, "each worker's claim and the read of the unsendable mentions to want a connection", waiting)
				}
				held, err := deps.Store.Pool.Acquire(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer held.Release()
				crossed.Store(true)
				letGo()
				ticks.Advance(usecases.MaintenanceSweepInterval)
				held.Release()
			}
			if err := testwait.Receive(t, "the pass to end", done); err != nil {
				t.Fatal(err)
			}
			if keys := apitest.KeysOf(sends); !crossed.Load() || len(keys) != 0 {
				t.Errorf("cutoff crossed=%t; the listener received %v after it, want no send", crossed.Load(), keys)
			}
			if owed, claimed := rig.Count(`select count(*) from definitions where question_owed`),
				rig.Count(`select count(*) from definitions where side_question_claimed_at is not null`); owed != len(ids)-test.claimed || claimed != test.claimed {
				t.Errorf("after the pass %d side questions are owed and %d claimed, want %d and %d", owed, claimed, len(ids)-test.claimed, test.claimed)
			}
			if strings.Contains(logged.String(), "dispatch: resume an owed side question") {
				t.Errorf("the pass logged its own end as a failure:\n%s", logged)
			}
			if named := apitest.SweepsCutOff(t, logged); !slices.Contains(named, "owed side questions") {
				t.Errorf("the log names the cut-off sweeps %q, want the owed side questions among them", named)
			}

			rig.Exec(`update definitions set side_question_claimed_at = side_question_claimed_at - interval '10 seconds'`)
			done = startResumeSweep(t, ticks, usecases.MaintenanceSweepInterval, leases, settle)
			if err := testwait.Receive(t, "the next pass to send what the ended one left", done); err != nil {
				t.Fatal(err)
			}
			want := make([]string, len(ids))
			for i, id := range ids {
				want[i] = "definition:" + id
			}
			slices.Sort(want)
			if keys := apitest.KeysOf(sends); !slices.Equal(keys, want) {
				t.Errorf("the listener received %v from the next pass, want each side question once: %v", keys, want)
			}
		})
	}
}
