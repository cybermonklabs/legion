//go:build testhooks

package access_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/workloadsession"
)

// TestAPersonsActorCannotMakeItsPersonsDecision takes a person's actor through Dispatch's routes on
// its own workload token, which Dispatch answers from its own record of the session's assignment.
// The actor reads the ask, and is refused the person's own decision on it as the person's pod is,
// also where the session ran in a pod before it moved to the actor; the person's own token still
// makes the decision.
func TestAPersonsActorCannotMakeItsPersonsDecision(t *testing.T) {
	t.Parallel()
	const (
		audience = "https://dispatch.example"
		owner    = "system:serviceaccount:watch:watch"
		actorUID = "actor-1"
		session  = "ses_actor_of_the_person"
		sandbox  = "019a0000-1234-7000-8000-0000000000d1"
	)
	answer := map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil}
	for _, c := range []struct {
		name  string
		moved bool
		body  map[string]any
	}{
		{"an answer", false, answer},
		{"a decline", false, map[string]any{"state": "declined", "reason": "Not mine to say."}},
		{"an answer of a session that ran in a pod before", true, answer},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			iss := oidctest.New(t)
			key := oidctest.NewES256Key(t, "actors-key")
			iss.Publish(key)
			values := map[string]string{
				"ISSUERS":  "actors=" + iss.URL() + "=" + audience + "=/actor.example/space=/actor.example/uid",
				"ACCOUNTS": "oidc:actors:team-a=" + workloadsession.PersonPrefix + apitest.BrokerTestPerson + "=" + owner,
			}
			config, err := workloadsession.LoadConfig(func(name string) string { return values[name] }, workloadsession.Settings{
				Issuers: "ISSUERS", Accounts: "ACCOUNTS", Owner: workloadsession.KubernetesOwner, OwnerForm: workloadsession.KubernetesOwnerForm,
			})
			if err != nil {
				t.Fatalf("read the workload settings: %v", err)
			}
			assignments := &workloadsession.Store{Table: "session_assignments"}
			rig := testserver.NewBrokerTokenRig(t, func(options *ciphertoken.Options) {
				options.Sessions = workloadsession.New(config, assignments, testwait.BoundArm(t), nil)
			})
			assignments.DB = rig.Database.Pool
			caller := testserver.NewBrokerCaller(t)
			rig.Broker.Says("person-token", apitest.PersonScopedTokenAnswer(caller.Jkt))
			if c.moved {
				apitest.SeedExec(t, rig.Database, "the session's move to a pod", `
					insert into session_moves (session_id, person, source_machine, sandbox_uid, expires_at, consumed_at, generation)
					values ($1, $2, 'box', $3, now(), now(), now())`, session, model.CanonicalLogin(apitest.BrokerTestPerson), sandbox)
			}
			if _, _, err := assignments.Register(t.Context(), owner, workloadsession.Assignment{
				Session: session, Principal: workloadsession.PersonPrefix + apitest.BrokerTestPerson, Runtime: workloadsession.RuntimeActor,
				Issuer: iss.URL(), Account: "team-a", WorkloadUID: actorUID, Thumbprint: caller.Jkt, Generation: 1,
			}); err != nil {
				t.Fatalf("register the actor: %v", err)
			}
			claims := iss.Claims("actor/team-a/one", audience)
			claims["actor.example"] = map[string]any{"space": "team-a", "uid": actorUID}
			token := iss.Mint(t, key, claims)
			actor := func(method, path string, body any) *http.Request {
				request := caller.Presenting(t, method, path, token, body)
				request.Header.Set(ciphertoken.WorkloadSessionHeader, session)
				return request
			}
			issue := apitest.CreateInteractionIssue(t, rig.Handler, "BRK", "A decision of the person's", "A spec")
			ask := testserver.OpenAskAs(t, rig.Handler, issue.Key, "session-asking", "Which option?")
			path := "/api/v2/asks/" + ask
			if read := rig.Serve(actor(http.MethodGet, path, nil)); read.Code != http.StatusOK {
				t.Fatalf("the actor reads the ask = %d %s; want 200", read.Code, read.Body.String())
			}
			stateOf := func() string {
				var state string
				if err := rig.Database.Pool.QueryRow(context.Background(), `select state from asks where id = $1`, ask).Scan(&state); err != nil {
					t.Fatalf("read the ask's state: %v", err)
				}
				return state
			}
			before := stateOf()
			denied := rig.Serve(actor(http.MethodPut, path+"/state", c.body))
			if denied.Code != http.StatusForbidden || apitest.DecodeBody[apitest.RefusalAnswer](t, denied).Code != apicode.PersonPodToken.V1Name() {
				t.Fatalf("%s under the actor's workload token = %d %s; want 403 %s", c.name, denied.Code, denied.Body.String(), apicode.PersonPodToken.V1Name())
			}
			if after := stateOf(); after != before {
				t.Fatalf("the ask after the actor's refused %s is %q, want it as it was, %q", c.name, after, before)
			}
			if allowed := rig.Serve(caller.Presenting(t, http.MethodPut, path+"/state", "person-token", c.body)); allowed.Code != http.StatusOK {
				t.Fatalf("%s under the person's own token = %d %s; want 200", c.name, allowed.Code, allowed.Body.String())
			}
		})
	}
}
