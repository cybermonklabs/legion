//go:build testhooks

package routes_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// Each hook but the forget waits for an acknowledgement from every process that holds a test-hook
// lock, and reads the locks again at each tick of its poll, so a process that stops during the call
// stops being awaited. A poll that takes longer than its interval makes clock.Ticker.Next give the
// next tick on another channel (clock/ticker.go). The call must read the ticker's channel again
// after each Next, or it polls no more and waits for the stopped process until its timeout.
//
// A silent process holds a test-hook lock and never acknowledges. The call's first poll still sees
// its lock; the second poll is the first to see it gone, so only a call that polls again answers 200.
// The poll runs on a fake clock. In the slow row, the first poll takes three intervals of it; in the
// other row it takes none, and the test moves the clock to the second tick.
func TestEveryPolledHookPollsAgainAfterItsFirstPoll(t *testing.T) {
	t.Parallel()
	for _, hook := range []string{core.HookDisconnectSockets, core.HookRotateSockets, core.HookQuiesceDocuments} {
		for _, slow := range []bool{false, true} {
			t.Run(hook+"/slow="+strconv.FormatBool(slow), func(t *testing.T) {
				t.Parallel()
				requireAPollAfterTheFirst(t, hook, slow)
			})
		}
	}
}

func requireAPollAfterTheFirst(t *testing.T, hook string, slow bool) {
	t.Helper()
	const silentKey = 2_000_000_000
	poll := core.TestHookPollForTest
	fake := clocktest.New(time.Now())
	gate := storetest.NewStatementGate()
	_, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{TestHooks: true, Clock: fake, Tracer: gate})
	ctx := testwait.Context(t)
	silent, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = silent.Exec(context.Background(), `select pg_advisory_unlock_all()`)
		silent.Release()
	})
	var held bool
	if err := silent.QueryRow(ctx, `select pg_try_advisory_lock($1, $2)`, core.TestHookLockNamespaceForTest, silentKey).Scan(&held); err != nil || !held {
		t.Fatalf("the silent process takes its test-hook lock: held = %t, err = %v", held, err)
	}
	testwait.Eventually(t, "the server's listener and the silent process to hold their test-hook locks", func() bool {
		keys, err := core.TestHookFanoutHeldKeysForTest(served.Hooks.Fanout, ctx)
		return err == nil && len(keys) == 2
	})

	isPoll := func(query pgx.TraceQueryStartData) bool {
		return strings.Contains(query.SQL, "from pg_locks")
	}
	var polledAgain atomic.Bool
	gate.Arm(func(query pgx.TraceQueryStartData) bool {
		return query.SQL == `select pg_notify($1, $2)` && query.Args[0] == core.TestHooksChannel
	}, func(context.Context, *pgx.Conn) {
		gate.Arm(isPoll, func(context.Context, *pgx.Conn) {
			if slow {
				fake.Advance(3 * poll)
			}
			gate.Arm(isPoll, func(ctx context.Context, _ *pgx.Conn) {
				polledAgain.Store(true)
				var released bool
				if err := silent.QueryRow(ctx, `select pg_advisory_unlock($1, $2)`, core.TestHookLockNamespaceForTest, silentKey).Scan(&released); err != nil || !released {
					t.Errorf("the silent process stops: released = %t, err = %v", released, err)
				}
			})
		})
	})

	start := fake.Now()
	call, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		served.Server.RunTestHookEverywhere(response, apitest.NewDispatchRequest(t, http.MethodPost, "/", nil, "alice").WithContext(call), core.TestHookCall{Hook: hook})
		answered <- response
	}()
	fake.AwaitArmedAt(t, "the call's first poll", start.Add(poll))
	fake.Advance(poll)
	if !slow {
		fake.AwaitArmedAt(t, "the call's second poll", start.Add(2*poll))
		fake.Advance(poll)
	}
	response := testwait.Receive(t, "the hook's answer", answered)
	if !polledAgain.Load() {
		t.Errorf("the %s call read the test-hook locks once and never again (slow first poll: %t)", hook, slow)
	}
	if response.Code != http.StatusOK {
		t.Fatalf("with the silent process gone at the second poll, the %s call answered %d %s (slow first poll: %t)",
			hook, response.Code, response.Body, slow)
	}
}
