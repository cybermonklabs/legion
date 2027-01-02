//go:build testhooks

package access_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/workloadsession"
)

// TestAProjectsActorGetsAKeptAnswerOnlyIfItWroteIt takes the actors of two projects and a person's
// session through Dispatch's routes, each on its own token, where a private project hides rows
// from all of them. Every actor of a project keys its requests by the project's principal
// (wirekit.RequestKeyLogin), so a second actor of the project that repeats the first one's key finds
// its kept answer, and is refused it (usecases.RefuseOtherWriter), as the agents of one person are:
// the answer of a question that names no project cannot be judged by what the second actor sees. The
// writer gets its answer again. An actor of another project and the person's session key their
// requests apart, so the same key gives each a fresh answer of its own, never the kept one.
func TestAProjectsActorGetsAKeptAnswerOnlyIfItWroteIt(t *testing.T) {
	t.Parallel()
	const (
		audience = "https://dispatch.example"
		owner    = "system:serviceaccount:watch:watch"
		path     = "/api/v2/going-requests"
	)
	iss := oidctest.New(t)
	signer := oidctest.NewES256Key(t, "actors-key")
	iss.Publish(signer)
	values := map[string]string{
		"ISSUERS": "actors=" + iss.URL() + "=" + audience + "=/actor.example/space=/actor.example/uid",
		"ACCOUNTS": "oidc:actors:team-alpha=" + workloadsession.ProjectPrefix + "ALPHA=" + owner +
			" oidc:actors:team-beta=" + workloadsession.ProjectPrefix + "BETA=" + owner,
	}
	config, err := workloadsession.LoadConfig(func(name string) string { return values[name] }, workloadsession.Settings{
		Issuers: "ISSUERS", Accounts: "ACCOUNTS", Owner: workloadsession.KubernetesOwner, OwnerForm: workloadsession.KubernetesOwnerForm,
	})
	if err != nil {
		t.Fatalf("read the workload settings: %v", err)
	}
	assignments := &workloadsession.Store{Table: "session_assignments"}
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Register: apptest.RegisterModules}, func(options *ciphertoken.Options) {
		options.Sessions = workloadsession.New(config, assignments, testwait.BoundArm(t), nil)
	})
	assignments.DB = rig.Database.Pool
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.BrokerTestPerson, "full", "")
	testserver.SeedProject(t, rig, "ALPHA", "Alpha")
	testserver.SeedProject(t, rig, "BETA", "Beta")
	testserver.SeedProject(t, rig, "HIDDEN", "Hidden")
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, "HIDDEN")

	type sender func(t *testing.T, key string) *httptest.ResponseRecorder
	question := map[string]any{"words": "What of HIDDEN and the others?"}
	actor := func(project, account, uid, session string) sender {
		caller := testserver.NewBrokerCaller(t)
		if _, _, err := assignments.Register(t.Context(), owner, workloadsession.Assignment{
			Session: session, Principal: workloadsession.ProjectPrefix + project, Runtime: workloadsession.RuntimeActor,
			Issuer: iss.URL(), Account: account, WorkloadUID: uid, Thumbprint: caller.Jkt, Generation: 1,
		}); err != nil {
			t.Fatalf("register the actor of %s as %s: %v", project, session, err)
		}
		claims := iss.Claims("actor/"+account+"/"+uid, audience)
		claims["actor.example"] = map[string]any{"space": account, "uid": uid}
		token := iss.Mint(t, signer, claims)
		return func(t *testing.T, key string) *httptest.ResponseRecorder {
			t.Helper()
			request := caller.Presenting(t, http.MethodPost, path, token, question)
			request.Header.Set(ciphertoken.WorkloadSessionHeader, session)
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
			return rig.Serve(request)
		}
	}
	writer := actor("ALPHA", "team-alpha", "actor-1", "ses_alpha_writer")
	sameProject := actor("ALPHA", "team-alpha", "actor-2", "ses_alpha_other")
	otherProject := actor("BETA", "team-beta", "actor-3", "ses_beta")
	personCaller, personToken := testserver.NewBrokerCaller(t), "token-"+uuid.NewString()
	says := apitest.PersonScopedTokenAnswer(personCaller.Jkt)
	says.Session = "ses-" + uuid.NewString()
	rig.Broker.Says(personToken, says)
	person := func(t *testing.T, key string) *httptest.ResponseRecorder {
		t.Helper()
		request := personCaller.Presenting(t, http.MethodPost, path, personToken, question)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return rig.Serve(request)
	}

	key := uuid.NewString()
	first := writer(t, key)
	if first.Code != http.StatusCreated || apitest.Replayed(first) {
		t.Fatalf("the actor's question = %d %s; want 201 from a first write", first.Code, first.Body.String())
	}
	var asked struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &asked); err != nil || asked.ID == "" {
		t.Fatalf("the first answer names no id (%v): %s; every check below compares against it", err, first.Body.String())
	}
	if again := writer(t, key); !apitest.Replayed(again) || again.Code != http.StatusCreated || again.Body.String() != first.Body.String() {
		t.Errorf("the writer repeats its key = %d %s; want its kept answer %s", again.Code, again.Body.String(), first.Body.String())
	}
	refused := sameProject(t, key)
	if body := refused.Body.String(); !strings.Contains(body, contracts.IdempotencyAnswerNotKept) || strings.Contains(body, asked.ID) {
		t.Errorf("another actor of the project repeats the writer's key = %d %s; want %s, without the kept answer %s",
			refused.Code, body, contracts.IdempotencyAnswerNotKept, asked.ID)
	}
	for _, other := range []struct {
		name string
		send sender
	}{
		{"an actor of another project", otherProject},
		{"a person's session", person},
	} {
		answer := other.send(t, key)
		if body := answer.Body.String(); answer.Code != http.StatusCreated || apitest.Replayed(answer) || strings.Contains(body, asked.ID) {
			t.Errorf("%s sends the writer's key = %d %s; want a fresh 201 of its own, not the kept answer %s", other.name, answer.Code, body, asked.ID)
		}
	}
}
