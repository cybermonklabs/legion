//go:build testhooks

package routes_test

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/agentstream"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// History refuses the read-only credential the general drive traces. Trace a person-scoped
// request too, so the successful path that receives the host's page cannot write to Postgres.
// The server's identity cache runs on a clock each version's request moves past the entry the
// request before it kept (identity.IdentityCacheTTL), so each looks its token up, as the drive's
// personal pairs do (startPersonalPair).
// If this test fails because it is brittle, delete it.
func TestAgentStreamHistoryWritesNothingToPostgres(t *testing.T) {
	t.Parallel()
	const page = `{"v":1,"kind":"history","session_id":"` + apitest.PlannerSessionID + `","frames":[{"kind":"message","seq":1}],"earlier":"older"}`
	source := agentstream.NewMemory()
	source.SetHistory(apitest.PlannerSessionID, "cursor", agentstream.Frame(page))
	world := &testserver.DriveWorld{Raw: storetest.Open(t), Tracer: &apitest.PoolStatements{}, Entries: clocktest.New(time.Now())}
	world.Rig = testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Store: world.Raw, Tracer: world.Tracer, AgentStream: source, IdentityCache: identity.NewCache(world.Entries)})
	(*api.ServerReadWorkersForTest(world.Rig.Served)) = &duty.Work{}
	world.Tracer.WaitWork = world.WaitReadWork
	viewer := testserver.PersonalSend("a person-scoped token", testserver.PersonalTokenHolding(t, world.Raw, model.ScopePerson))
	world.Tracer.Settle(t, "before requesting history")

	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			target := "/api/" + version + apitest.AgentHistoryPath + "?before=cursor"
			world.Entries.Advance(identity.IdentityCacheTTL)
			var answer *httptest.ResponseRecorder
			statements := world.Tracer.Window(t, target, 0, func() {
				answer = world.Rig.Serve(viewer.Request(t, target))
			})
			apitest.RequireHistoryPage(t, answer, page)
			if !apitest.HoldsStatement(statements, apitest.AgentTokenLookup) {
				t.Fatalf("the window did not trace the request's credential lookup:\n%s", apitest.StatementList(statements))
			}
			for _, statement := range statements {
				if statement.Readable && (len(statement.Writes) == 0 ||
					len(statement.Writes) == 1 && apitest.LastUsedUpdate.MatchString(statement.Sql)) {
					continue
				}
				t.Errorf("the history request ran a statement that was not a read or the credential's last-use update: %s", statement.Sql)
			}
		})
	}
}
