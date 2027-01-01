//go:build testhooks

package rest_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
