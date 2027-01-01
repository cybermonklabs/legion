//go:build testhooks

package rest_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type brokerAskedAtAnInstall struct {
	install   func()
	down      bool
	watched   atomic.Bool
	questions atomic.Int32
}

func (b *brokerAskedAtAnInstall) RoundTrip(r *http.Request) (*http.Response, error) {
	if b.watched.Load() && b.questions.Add(1) == 1 {
		b.install()
		if b.down {
			return nil, errors.New("the broker is down")
		}
	}
	return http.DefaultTransport.RoundTrip(r)
}

// TestAWriteWhoseCredentialIsRefusedDuringAnInstallRunsOnce catches a write that an install of the
// block schema repeats after its credential was refused: the repeat of an outage is stored once the
// broker answers again, although the refusal has dropped the answer that the write's key would keep.
// The refusal comes before the write's transaction takes a connection, or before its commit.
//
// Control: without the end of a write at such a refusal, each outage is answered as stored, and
// each ended token is asked about twice.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAWriteWhoseCredentialIsRefusedDuringAnInstallRunsOnce(t *testing.T) {
	const token = "a-token-refused-during-an-install"
	comment, title := lockedComment, lockedTitle
	type hold func(t *testing.T, rig *testserver.BrokerTokenRig, issue string) (release func(), waits func() bool)
	inItsProcess := func(t *testing.T, rig *testserver.BrokerTokenRig, issue string) (func(), func() bool) {
		tx, err := rig.Database.Pool.BeginInTurn(testwait.Context(t), func(ctx context.Context, tx pgx.Tx) error {
			return store.LockOwner(ctx, tx, store.IssueOwner(issue))
		})
		if err != nil {
			t.Fatalf("hold the issue in the write's own process: %v", err)
		}
		release := sync.OnceFunc(func() { _ = tx.Rollback(context.Background()) })
		testcleanup.Add(t, release)
		before := rig.Database.Pool.WritersInMemoryForTest()
		return release, func() bool { return rig.Database.Pool.WritersInMemoryForTest() > before }
	}
	elsewhere := func(t *testing.T, rig *testserver.BrokerTokenRig, issue string) (func(), func() bool) {
		held := apitest.HoldIssueElsewhere(t, rig.Database, issue)
		return held.Release, func() bool { return apitest.LockWaiters(t, rig.Database) > 0 }
	}
	for _, row := range []struct {
		name   string
		write  lockedWrite
		method string
		path   func(issue string) string
		body   map[string]any
		hold   hold
	}{
		{"a comment refused before its transaction", comment, http.MethodPost, func(issue string) string { return "/api/v2/issues/" + issue + "/comments" }, map[string]any{"body": lockedText}, inItsProcess},
		{"a comment refused before its commit", comment, http.MethodPost, func(issue string) string { return "/api/v2/issues/" + issue + "/comments" }, map[string]any{"body": lockedText}, elsewhere},
		{"a title refused before its commit", title, http.MethodPatch, func(issue string) string { return "/api/v2/issues/" + issue }, map[string]any{"title": lockedText}, elsewhere},
	} {
		for _, down := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, the broker down: %t", row.name, down), func(t *testing.T) {
				apitest.UseServedBlockSchema(t)
				fake := clocktest.New(time.Now())
				installed := apitest.SchemaWithAttribute(t, "check", "when", apitest.HideFromMarkdown)
				broker := &brokerAskedAtAnInstall{down: down, install: func() {
					if err := pmdoc.Install(installed); err != nil {
						t.Errorf("install a block schema while the broker is asked: %v", err)
					}
				}}
				rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Clock: fake}, func(options *ciphertoken.Options) {
					options.Now, options.HTTP = fake.Now, &http.Client{Transport: broker}
				})
				caller := testserver.NewBrokerCaller(t)
				rig.Broker.Says(token, apitest.PersonScopedTokenAnswer(caller.Jkt))
				issue := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Behind a lock").Issue
				write := func() *http.Request {
					request := caller.Presenting(t, row.method, row.path(issue), token, row.body)
					request.Header.Set(contracts.IdempotencyKeyHeader, "a-write-refused-during-an-install")
					return request
				}
				release, waits := row.hold(t, rig, issue)
				answer := apitest.StartResultRequest(rig.Handler, write())
				testwait.Eventually(t, "the write to wait for the lock", waits)
				if !down {
					rig.Broker.Says(token, ciphertoken.Introspection{Active: false})
				}
				broker.watched.Store(true)
				fake.Advance(apitest.RevokedWithin)
				release()
				late := testwait.Receive(t, "the write to be answered", answer)
				broker.watched.Store(false)
				if asked := broker.questions.Load(); asked != 1 {
					t.Errorf("the write asked the broker %d times, want once", asked)
				}
				if stored := apitest.CountRows(t, rig.Database, row.write.stored); stored != 0 {
					t.Errorf("the refused write is stored %d times, want none", stored)
				}
				again := rig.Serve(write())
				if !down {
					requireAnsweredAsANewRequest(t, late, again, http.StatusUnauthorized, "BROKER_TOKEN_NOT_ACTIVE")
					return
				}
				if late.Code != http.StatusServiceUnavailable || apitest.ResponseCode(t, late) != "BROKER_UNAVAILABLE" {
					t.Errorf("the write was answered %d %s, want 503 BROKER_UNAVAILABLE", late.Code, late.Body)
				}
				if stored := apitest.CountRows(t, rig.Database, row.write.stored); again.Code != row.write.status || stored != 1 {
					t.Errorf("the resend under the write's key was answered %d %s with %d stored, want %d and one", again.Code, again.Body, stored, row.write.status)
				}
			})
		}
	}
}
