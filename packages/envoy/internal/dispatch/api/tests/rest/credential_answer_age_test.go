//go:build testhooks

package rest_test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/roundtrip"
)

// An answer about a write's credential is as old as its question, however long the request takes
// between the two. Here the request's admission waits for the lock under which a session's first
// request records the session, and the clock goes on by apitest.RevokedWithin meanwhile. The write
// then asks again, and its answer is that of the credential's next request.
//
// Control: with the time taken once the admission has ended, the write is judged by the first answer.
func TestAnAnswerAboutAWritesCredentialIsAsOldAsItsQuestion(t *testing.T) {
	t.Parallel()
	const token, text = "a-token-with-a-slow-admission", "Sent as its session's first request."
	const sandbox, another = "019a0000-1234-7000-8000-000000000005", "019a0000-1234-7000-8000-000000000006"
	for _, row := range []struct {
		name    string
		current string
		stored  int64
	}{
		{name: "the session stays in its Sandbox", current: sandbox, stored: 1},
		{name: "the session is assigned to another Sandbox", current: another},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Now())
			rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Clock: fake, Tracer: apitest.RequestTracer{}}, func(options *ciphertoken.Options) { options.Now = fake.Now })
			caller := testserver.NewBrokerCaller(t)
			pod := apitest.PersonScopedTokenAnswer(caller.Jkt)
			pod.PersonPod, pod.SandboxUID = true, sandbox
			rig.Broker.Says(token, pod)
			issue := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "A slow admission").Issue
			write := func() *http.Request {
				request := caller.Presenting(t, http.MethodPost, "/api/v2/issues/"+issue+"/comments", token, map[string]any{"body": text})
				request.Header.Set(contracts.IdempotencyKeyHeader, "a-write-with-a-slow-admission")
				return request
			}
			hold := &lockstep.Hold{Name: "the lock of the session's record", Step: "record"}
			lockstep.Begin(t, rig.Database, hold)
			if err := storetest.LetSitIdle(context.Background(), hold.Tx); err != nil {
				t.Fatal(err)
			}
			if err := access.LockSessionTieForTest(context.Background(), hold.Tx, apitest.BrokerTestSession, "nobody@example.com"); err != nil {
				t.Fatalf("hold %s: %v", hold.Name, err)
			}
			answer := apitest.StartBehind(t, rig.Handler, write(), hold)
			apitest.SeedExec(t, rig.Database, "the session's Sandbox", `
				insert into session_moves (session_id, person, source_machine, sandbox_uid, expires_at, consumed_at, generation)
				values ($1, $2, 'box', $3, now(), now(), now())`, apitest.BrokerTestSession, apitest.BrokerTestPerson, row.current)
			fake.Advance(apitest.RevokedWithin)
			hold.Release()
			late := testwait.Receive(t, "the comment to be answered", answer)
			if row.stored == 0 {
				requireAnsweredAsANewRequest(t, late, rig.Serve(write()), http.StatusUnauthorized, "BROKER_TOKEN_NOT_A_SESSION")
			} else if late.Code != http.StatusCreated {
				t.Errorf("the comment was answered %d %s, want 201", late.Code, late.Body)
			}
			if stored := apitest.CountRows(t, rig.Database, `select count(*) from comments where body = $1`, text); stored != row.stored {
				t.Errorf("%d comments are stored, want %d", stored, row.stored)
			}
		})
	}
}

type clockStep struct {
	at string
	by time.Duration
}

type clockSteps struct {
	clock *clocktest.Fake
	mu    sync.Mutex
	left  []clockStep
}

func (c *clockSteps) begin(steps []clockStep) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.left = steps
}

func (c *clockSteps) unreached() []clockStep {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.left
}

func (c *clockSteps) reach(sql string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.left) == 0 || !strings.Contains(sql, c.left[0].at) {
		return
	}
	c.clock.StepWall(c.left[0].by)
	c.left = c.left[1:]
}

func (c *clockSteps) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	c.reach(data.SQL)
	return ctx
}

func (c *clockSteps) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *clockSteps) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (c *clockSteps) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	c.reach(data.SQL)
}

func (c *clockSteps) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// Each place whose answer a later step of the same write is judged by keeps the time before its
// question. Here every question takes a while, and the credential ends right after the answer that a
// row names. The write goes on until that answer is too old, asks once more and stores nothing. The
// same write under a credential that lives is stored. No row takes the question at a commit: once
// that commit has stored the write, nothing asks again.
//
// Controls: a place that takes the time once it has its answer lets that row's write be stored.
func TestEachPlaceThatAsksAboutAWritesCredentialKeepsTheTimeBeforeIt(t *testing.T) {
	t.Parallel()
	const token, text = "a-token-that-ends-after-an-answer", "Sent while its credential is asked about."
	const takes, stale = 800 * time.Millisecond, 2 * time.Second
	for _, row := range []struct {
		name    string
		signIn  bool
		answers int
		steps   []clockStep
		code    string
	}{
		{name: "the admission of a sign-in", signIn: true, answers: 1,
			steps: []clockStep{{"insert into request_keys", takes}}, code: "NO_IDENTITY"},
		{name: "the admission of a broker token", answers: 1,
			steps: []clockStep{{"insert into comments", takes}}, code: "BROKER_TOKEN_NOT_ACTIVE"},
		{name: "the question before a broker token's first transaction", answers: 2,
			steps: []clockStep{{"insert into request_keys", stale}, {"insert into comments", takes}}, code: "BROKER_TOKEN_NOT_ACTIVE"},
	} {
		for _, ends := range []bool{true, false} {
			name := row.name + ", which lives"
			if ends {
				name = row.name + ", which ends"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				fake := clocktest.New(time.Now())
				steps := &clockSteps{clock: fake}
				asked, end := 0, func() {}
				asking := func() {
					fake.Advance(takes)
					if asked++; ends && asked > row.answers {
						end()
					}
				}
				rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Clock: fake, Tracer: steps}, func(options *ciphertoken.Options) {
					options.Now, options.HTTP = fake.Now, &http.Client{Transport: roundtrip.Func(func(r *http.Request) (*http.Response, error) {
						asking()
						return http.DefaultTransport.RoundTrip(r)
					})}
				})
				issue := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "A slow question").Issue
				path, body := "/api/v2/issues/"+issue+"/comments", map[string]any{"body": text}
				caller := testserver.NewBrokerCaller(t)
				if row.signIn {
					signIn := &endableSignIn{Identity: api.ServerDepsForTest(rig.Served).Identity, asking: asking}
					api.ServerDepsForTest(rig.Served).Identity = signIn
					end = func() { signIn.ended.Store(true) }
				} else {
					live := apitest.PersonScopedTokenAnswer(caller.Jkt)
					live.ValidFor = new(int64(1))
					rig.Broker.Says(token, live)
					end = func() { rig.Broker.Says(token, ciphertoken.Introspection{}) }
				}
				write := func() *http.Request {
					request := caller.Presenting(t, http.MethodPost, path, token, body)
					if row.signIn {
						request = apitest.NewDispatchRequest(t, http.MethodPost, path, body, apitest.BrokerTestPerson)
					}
					request.Header.Set(contracts.IdempotencyKeyHeader, "a-write-with-a-slow-question")
					return request
				}
				steps.begin(row.steps)
				late := rig.Serve(write())
				if left := steps.unreached(); len(left) != 0 {
					t.Errorf("the write ended before the statements %v", left)
				}
				if asked != row.answers+1 {
					t.Errorf("the write asked about its credential %d times, want %d", asked, row.answers+1)
				}
				want := int64(1)
				if ends {
					want = 0
					requireAnsweredAsANewRequest(t, late, rig.Serve(write()), http.StatusUnauthorized, row.code)
				} else if late.Code != http.StatusCreated {
					t.Errorf("the write was answered %d %s, want 201", late.Code, late.Body)
				}
				if stored := apitest.CountRows(t, rig.Database, `select count(*) from comments where body = $1`, text); stored != want {
					t.Errorf("%d comments are stored, want %d", stored, want)
				}
			})
		}
	}
}
