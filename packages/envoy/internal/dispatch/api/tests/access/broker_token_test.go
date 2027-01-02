//go:build testhooks

package access_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/cipherfake"
	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestJudgeServiceGatePrecedesGenericReadAndWhoami(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	judge := apitest.ReadOnlyToken(caller.Jkt)
	judge.Service = "dispatch-judge"
	rig.Broker.Says("judge-reader", judge)
	rig.Broker.Says("ordinary-reader", apitest.ReadOnlyToken(caller.Jkt))
	for _, tc := range []struct {
		method, path string
	}{
		{http.MethodGet, "/api/v2/me"},
		{http.MethodGet, "/api/v1/issues"},
		{http.MethodGet, "/api/v1/issues/BRK-1/artifacts/other/text"},
		{http.MethodPatch, "/api/v1/issues/BRK-1"},
		{http.MethodHead, "/api/v1/issues/BRK-1"},
		{http.MethodGet, "/ws/live"},
	} {
		response := rig.Serve(caller.Presenting(t, tc.method, tc.path, "judge-reader", nil))
		if response.Code != http.StatusUnauthorized {
			t.Errorf("%s %s answered %d; want 401", tc.method, tc.path, response.Code)
		}
	}
	if response := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/me", "ordinary-reader", nil)); response.Code != http.StatusOK {
		t.Fatalf("ordinary reader's whoami answered %d; want 200", response.Code)
	}
}

// TestALiveBrokerTokenWithASoundProofIsAccepted: the two checks together admit the caller, and
// GET /api/v2/me reports the session the token proved, the person it acts for and the project it may
// write.
func TestALiveBrokerTokenWithASoundProofIsAccepted(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-the-broker-issued"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))

	response := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/me", token, nil))
	if response.Code != http.StatusOK {
		t.Fatalf("whoami under a broker token: status=%d body=%s", response.Code, response.Body.String())
	}
	answer := apitest.DecodeBody[apitest.MeAnswer](t, response)
	if answer.Kind != "agent" || answer.Session == nil || *answer.Session != apitest.BrokerTestSession {
		t.Fatalf("whoami = %+v, want the session the token names", answer)
	}
	if answer.Person == nil || *answer.Person != apitest.BrokerTestPerson {
		t.Fatalf("whoami person = %v, want %q", answer.Person, apitest.BrokerTestPerson)
	}
	if answer.Project == nil || *answer.Project != apitest.BrokerTestProject {
		t.Fatalf("whoami project = %v, want %q", answer.Project, apitest.BrokerTestProject)
	}
	if answer.Service != nil {
		t.Fatalf("whoami service = %v, want null: no service-account token authenticated this", *answer.Service)
	}
}

// TestAPersonScopedBrokerTokenCarriesNoProject: a dev box session's token names no single
// project, so the caller carries none at all rather than an empty one, and
// GET /api/v2/me answers its project scope, person.
func TestAPersonScopedBrokerTokenCarriesNoProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-dev-box-session-token"
	rig.Broker.Says(token, apitest.PersonScopedTokenAnswer(caller.Jkt))

	response := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/me", token, nil))
	if response.Code != http.StatusOK {
		t.Fatalf("whoami under a person-scoped token: status=%d body=%s", response.Code, response.Body.String())
	}
	decided := apitest.DecodeBody[apitest.MeAnswer](t, response)
	if decided.Project != nil {
		t.Fatalf("whoami project = %q, want null for a person-scoped token", *decided.Project)
	}
	if decided.Session == nil || *decided.Session != apitest.BrokerTestSession {
		t.Fatalf("whoami = %+v, want the session the token names", decided)
	}
	if decided.ProjectScope == nil || *decided.ProjectScope != cipheroauth.ProjectScopePerson {
		t.Fatalf("whoami project_scope = %v, want %q: %s", decided.ProjectScope, cipheroauth.ProjectScopePerson, response.Body.String())
	}
}

// TestABrokerTokenWritesAsTheSessionItProves: the body's actor does not decide the session, which
// the token carries. An absent one and a matching one are both taken, a matching one's origin is
// kept because nothing else carries it, and the write is recorded as the token's session with the
// person and project the token named. The project the writes go into is made by a person: a
// token scoped to one project may not create another (project_scope.go).
func TestABrokerTokenWritesAsTheSessionItProves(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-that-writes"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))

	created := rig.AsPerson(t, http.MethodPost, "/api/v2/projects", map[string]any{
		"key": apitest.BrokerTestProject, "name": "Broker",
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create the project as a person: status=%d body=%s", created.Code, created.Body.String())
	}

	issue := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/issues", token, map[string]any{
		"project": apitest.BrokerTestProject,
		"title":   "Written by the token's session",
		"spec":    "# Spec",
		"actor": map[string]any{
			"kind":   "session",
			"id":     apitest.BrokerTestSession,
			"origin": map[string]string{"cwd": "/workspace", "host": "example-host-one", "pane": "%7"},
		},
	}))
	if issue.Code != http.StatusCreated {
		t.Fatalf("create an issue with the matching actor: status=%d body=%s", issue.Code, issue.Body.String())
	}
	key := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, issue).Key

	noActor := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/issues/"+key+"/comments", token, map[string]any{
		"body": "Written with no actor in the body.",
	}))
	if noActor.Code != http.StatusCreated {
		t.Fatalf("comment with no actor in the body: status=%d body=%s", noActor.Code, noActor.Body.String())
	}

	listed := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, "/api/v1/issues/"+key+"/events", nil, "", ""), apitest.BrokerTestPerson))
	if listed.Code != http.StatusOK {
		t.Fatalf("read the issue's events: status=%d body=%s", listed.Code, listed.Body.String())
	}
	log := apitest.DecodeBody[[]struct {
		Type  string `json:"type"`
		Actor struct {
			Kind    string  `json:"kind"`
			ID      string  `json:"id"`
			Owner   *string `json:"owner"`
			Project *string `json:"project"`
			Origin  *struct {
				Cwd  string `json:"cwd"`
				Host string `json:"host"`
				Pane string `json:"pane"`
			} `json:"origin"`
		} `json:"actor"`
	}](t, listed)
	if len(log) == 0 {
		t.Fatalf("the issue has no events: %s", listed.Body.String())
	}
	actor := log[0].Actor
	if actor.Kind != "session" || actor.ID != apitest.BrokerTestSession {
		t.Fatalf("the write's actor = %s:%s, want the session the token proved", actor.Kind, actor.ID)
	}
	if actor.Owner == nil || *actor.Owner != apitest.BrokerTestPerson {
		t.Fatalf("the write's owner = %v, want %q", actor.Owner, apitest.BrokerTestPerson)
	}
	if actor.Project == nil || *actor.Project != apitest.BrokerTestProject {
		t.Fatalf("the write's project = %v, want %q", actor.Project, apitest.BrokerTestProject)
	}
	if actor.Origin == nil || actor.Origin.Cwd != "/workspace" || actor.Origin.Host != "example-host-one" || actor.Origin.Pane != "%7" {
		t.Fatalf("the write's origin = %+v, want the body's cwd, host and pane kept", actor.Origin)
	}
}

// TestABrokerPersonIsStoredCanonicalOnASessionsRow: the broker answers the person of a
// BROKER_EXCHANGE_ACCOUNTS or BROKER_EXCHANGE_WORKFLOWS entry as the entry writes it, and
// Dispatch reads that person in its canonical form where it first reads the broker's answer
// (ciphertoken's introspect, fold.Login), so a row a session writes under the token names its
// owner as every other row and read of Dispatch names that person. The broker here answers a
// person in mixed case with white space around it, the session comments under the token with no
// actor in the body, and the comment's stored author names the canonical login as its owner.
func TestABrokerPersonIsStoredCanonicalOnASessionsRow(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-whose-person-the-broker-spells-as-configured"
	const want = "dana@example.com"
	says := apitest.LiveNamedToken(caller.Jkt)
	says.Person = " Dana@Example.COM "
	rig.Broker.Says(token, says)
	if created := rig.AsPerson(t, http.MethodPost, "/api/v2/projects", map[string]any{
		"key": apitest.BrokerTestProject, "name": "Broker",
	}); created.Code != http.StatusCreated {
		t.Fatalf("create the project as a person: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": apitest.BrokerTestProject, "title": "Commented on under a broker token", "spec": "# Spec",
	})
	if issue.Code != http.StatusCreated {
		t.Fatalf("create the issue as a person: status=%d body=%s", issue.Code, issue.Body.String())
	}
	key := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, issue).Key

	commented := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/issues/"+key+"/comments", token, map[string]any{
		"body": "Written by the session the broker proved.",
	}))
	if commented.Code != http.StatusCreated {
		t.Fatalf("comment under the broker's token: status=%d body=%s", commented.Code, commented.Body.String())
	}
	commentID := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, commented).ID

	author := apitest.StoredAuthor(t, rig.Database, commentID)
	apitest.RequireSessionProven(t, "the comment's author", author, true)
	stored := "none"
	if author.Owner != nil {
		stored = fmt.Sprintf("%q", *author.Owner)
	}
	if author.Owner == nil || *author.Owner != want {
		t.Fatalf("the session-authored row stores owner %s, want the canonical login %q: Dispatch takes the broker's person as it reads it", stored, want)
	}
}

// TestAWriteIsProvenOnlyWhereTheCredentialProvedItsSession: each credential below writes an
// issue with a spec, a comment on it and an edit of the spec as one and the same session, and a
// reader tells them apart by the stored actor's proven mark alone. A broker-issued token proved
// the session, so the comment's author, the author of both versions - the spec's first, which
// the issue's create writes, and the edit's, which the document service writes - and the actor
// of both events carry proven: true. The shared agent token, a personal token and a pod's
// service-account token prove no session, so the session their body names is recorded as it
// always was and carries no mark, though it is the very session the broker's token proves.
//
// Each of those three also writes once with a forged body: its actor says proven: true, with an
// act whose session_proven is true. Both are declared fields of model.Actor, so the server's
// strict decode takes the body (every write below must answer its success code) and the mark
// reaches the handler as the caller's own word. The write is still recorded with no mark on the
// comment's author, either version's author or either event's actor: a server that copied the
// body's actor, or its mark, into what it records fails every one of those assertions.
func TestAWriteIsProvenOnlyWhereTheCredentialProvedItsSession(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Oidc: issuer.Verifier(t)})
	caller := testserver.NewBrokerCaller(t)
	const brokerToken = "a-token-whose-session-is-proven"
	rig.Broker.Says(brokerToken, apitest.LiveNamedToken(caller.Jkt))
	if created := rig.AsPerson(t, http.MethodPost, "/api/v2/projects", map[string]any{
		"key": apitest.BrokerTestProject, "name": "Broker",
	}); created.Code != http.StatusCreated {
		t.Fatalf("create the project as a person: status=%d body=%s", created.Code, created.Body.String())
	}
	minted := rig.AsPerson(t, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{"name": "laptop"})
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint a personal token: status=%d body=%s", minted.Code, minted.Body.String())
	}
	personal := apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token
	service := issuer.MintMethod(t, apitest.ServiceTokenAudience)
	bearer := func(token string) func(*testing.T, string, string, map[string]any) *httptest.ResponseRecorder {
		return func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
			return rig.Serve(apitest.BrokerRequest(t, method, path, body, "Bearer "+token, ""))
		}
	}

	claimed := map[string]any{"kind": "session", "id": apitest.BrokerTestSession}
	forged := map[string]any{
		"kind": "session", "id": apitest.BrokerTestSession, "proven": true,
		"act": map[string]any{"session": apitest.BrokerTestSession, "session_proven": true},
	}
	for _, credential := range []struct {
		name                 string
		title, first, second string
		actor                map[string]any
		proven               bool
		send                 func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder
	}{
		{"a broker-issued token", "Harbor lighthouse inventory", "Seagulls circle the pier.", "Ferries dock at dawn.", nil, true,
			func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
				return rig.Serve(caller.Presenting(t, method, path, brokerToken, body))
			}},
		{"the shared agent token", "Orchard pruning calendar", "Apples ripen in autumn.", "Pears follow in winter.", claimed, false, bearer("agent-token")},
		{"a personal token", "Volcanic basalt survey", "Lava cools into columns.", "Ash settles downhill.", claimed, false, bearer(personal)},
		{"a service-account token", "Violin rehearsal notes", "Strings need fresh rosin.", "Bows rest overnight.", claimed, false, bearer(service)},
		{"the shared agent token with a body that says proven", "Glacier melt telemetry", "Ice retreats each July.", "Meltwater feeds rivers.", forged, false, bearer("agent-token")},
		{"a personal token with a body that says proven", "Bakery sourdough starter", "Flour ferments slowly.", "Loaves rise by noon.", forged, false, bearer(personal)},
		{"a service-account token with a body that says proven", "Comet orbit sketch", "Tails point sunward.", "Perihelion arrives soon.", forged, false, bearer(service)},
	} {
		t.Run(credential.name, func(t *testing.T) {
			write := func(method, path string, body map[string]any) *httptest.ResponseRecorder {
				if credential.actor != nil {
					body["actor"] = credential.actor
				}
				return credential.send(t, method, path, body)
			}
			issue := write(http.MethodPost, "/api/v1/issues", map[string]any{
				"project": apitest.BrokerTestProject, "title": credential.title, "spec": credential.first,
			})
			if issue.Code != http.StatusCreated {
				t.Fatalf("create the issue: status=%d body=%s", issue.Code, issue.Body.String())
			}
			created := apitest.DecodeBody[struct {
				Key               string `json:"key"`
				PrimaryArtifactID string `json:"primary_artifact_id"`
			}](t, issue)
			comment := write(http.MethodPost, "/api/v1/issues/"+created.Key+"/comments", map[string]any{"body": "A comment."})
			if comment.Code != http.StatusCreated {
				t.Fatalf("comment: status=%d body=%s", comment.Code, comment.Body.String())
			}
			commentID := apitest.DecodeBody[struct {
				ID string `json:"id"`
			}](t, comment).ID
			edited := write(http.MethodPost, "/api/v2/artifacts/"+created.PrimaryArtifactID+"/edits", map[string]any{
				"ops": []map[string]string{{"op": "replace", "find": credential.first, "with": credential.second}},
			})
			if edited.Code != http.StatusOK {
				t.Fatalf("edit the spec: status=%d body=%s", edited.Code, edited.Body.String())
			}
			apitest.WaitForArtifactVersion(t, rig.Handler, created.PrimaryArtifactID, 2)

			read := rig.AsPerson(t, http.MethodGet, "/api/v1/comments/"+commentID, nil)
			if read.Code != http.StatusOK {
				t.Fatalf("read the comment: status=%d body=%s", read.Code, read.Body.String())
			}
			apitest.RequireSessionProven(t, "the comment's author", apitest.DecodeBody[struct {
				Comment commentAuthor `json:"comment"`
			}](t, read).Comment.Author, credential.proven)
			for _, number := range []string{"1", "2"} {
				version := rig.AsPerson(t, http.MethodGet, "/api/v2/artifacts/"+created.PrimaryArtifactID+"/versions/"+number, nil)
				if version.Code != http.StatusOK {
					t.Fatalf("read version %s: status=%d body=%s", number, version.Code, version.Body.String())
				}
				authors := apitest.DecodeBody[struct {
					Authors []model.Actor `json:"authors"`
				}](t, version).Authors
				if len(authors) != 1 {
					t.Fatalf("version %s authors = %#v, want the writing session alone", number, authors)
				}
				apitest.RequireSessionProven(t, "version "+number+"'s author", authors[0], credential.proven)
			}
			events := rig.AsPerson(t, http.MethodGet, "/api/v1/issues/"+created.Key+"/events", nil)
			if events.Code != http.StatusOK {
				t.Fatalf("read the issue's events: status=%d body=%s", events.Code, events.Body.String())
			}
			seen := map[string]bool{}
			for _, event := range apitest.DecodeBody[[]model.Event](t, events) {
				if event.Type == "issue.created" || event.Type == "comment.created" {
					seen[event.Type] = true
					apitest.RequireSessionProven(t, "the "+event.Type+" event's actor", event.Actor, credential.proven)
				}
			}
			if !seen["issue.created"] || !seen["comment.created"] {
				t.Fatalf("the issue's events hold %v, want issue.created and comment.created", seen)
			}
		})
	}
}

// TestANamedBrokerTokenNamingTwoProjectsWritesNothing: no exchange mints a named token naming two
// projects, and Dispatch reads a named token's project only where it names one. Such an answer is
// refused before any write rather than read as a caller that names no project.
func TestANamedBrokerTokenNamingTwoProjectsWritesNothing(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-named-token-naming-two-projects"
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Projects = []string{apitest.BrokerTestProject, "OTHER"}
	rig.Broker.Says(token, answer)
	testserver.SeedProject(t, rig, "OTHER", "Other")
	written := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/issues", token, map[string]any{
		"project": "OTHER", "title": "Written under a named token naming two projects", "spec": "# Spec",
	}))
	if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, written); written.Code != http.StatusUnauthorized || refusal.Code != "BROKER_TOKEN_NOT_A_SESSION" {
		t.Fatalf("a write under a named token naming two projects: status=%d body=%s, want 401 BROKER_TOKEN_NOT_A_SESSION", written.Code, written.Body.String())
	}
}

// TestAnOlderBrokersNamedAnswerWritesNothing: while an older broker replica answers introspection
// for a named token this release stored (a rolling update, a canary, a rollback), it reads the
// token's one project from the older `project` claim the exchange also writes, and answers
// `"project":"<key>"` with no `projects`. Dispatch refuses that answer before any write, rather
// than reading a named token naming no project, which it would hold to no project at all. This is
// the reader's half and passes whatever the exchange stores; the writer's half, that the exchange
// stores that claim at all, is TestANamedTokenStoresItsProjectUnderTheOlderClaimToo
// (internal/cipher/oauth).
func TestAnOlderBrokersNamedAnswerWritesNothing(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-named-token-an-older-replica-answers-for"
	rig.Broker.SaysRaw(token, fmt.Sprintf(`{"active":true,"session":%q,"person":%q,"project_scope":"named","project":%q,"exp":%d,"client_id":%q,"jkt":%q}`,
		apitest.BrokerTestSession, apitest.BrokerTestPerson, apitest.BrokerTestProject, time.Now().Add(time.Hour).Unix(), cipheroauth.ExchangeClientID, caller.Jkt))
	testserver.SeedProject(t, rig, "OTHER", "Other")
	written := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/issues", token, map[string]any{
		"project": "OTHER", "title": "Written under an older replica's answer", "spec": "# Spec",
	}))
	if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, written); written.Code != http.StatusUnauthorized || refusal.Code != "BROKER_TOKEN_NOT_A_SESSION" {
		t.Fatalf("a write under an older replica's named answer: status=%d body=%s, want 401 BROKER_TOKEN_NOT_A_SESSION", written.Code, written.Body.String())
	}
}

// TestANamedBrokerTokenWritesAnotherProject: a token an operator's entry mapped to one project
// writes that project, and writes another project as a credential that names no project does: an
// issue made in either is made in the project its body names.
func TestANamedBrokerTokenWritesAnotherProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-named-token"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
	testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker")
	testserver.SeedProject(t, rig, "OTHER", "Other")

	own := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/issues", token, map[string]any{
		"project": apitest.BrokerTestProject, "title": "Written into its own project", "spec": "# Spec",
	}))
	if own.Code != http.StatusCreated {
		t.Fatalf("a named token's write into its own project: status=%d body=%s", own.Code, own.Body.String())
	}
	other := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/issues", token, map[string]any{
		"project": "OTHER", "title": "Written into another project", "spec": "# Spec",
	}))
	if other.Code != http.StatusCreated {
		t.Fatalf("a named token's write into another project: status=%d body=%s, want 201", other.Code, other.Body.String())
	}
	if issue := apitest.DecodeBody[model.Issue](t, other); issue.Project != "OTHER" {
		t.Fatalf("the issue written into another project is %s of project %q, want OTHER", issue.Key, issue.Project)
	}
}

// TestAPersonTokenWithProjectsLimitsNoWriteYet: a token acting as its person carries the list its
// trade asked for, and that list names no project the token writes as its own:
// GET /api/v2/me names none, and the token writes another project its person may write, exactly as a token naming no
// project does. What later reads the list is Dispatch's own project access rule.
func TestAPersonTokenWithProjectsLimitsNoWriteYet(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-person-token-naming-a-project"
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.ProjectScope, answer.Projects = cipheroauth.ProjectScopePerson, []string{apitest.BrokerTestProject}
	rig.Broker.Says(token, answer)
	testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker")
	testserver.SeedProject(t, rig, "OTHER", "Other")

	who := apitest.DecodeBody[apitest.MeAnswer](t, rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/me", token, nil)))
	if who.Project != nil {
		t.Fatalf("whoami project = %q, want null: a person token's list names no project it writes as its own", *who.Project)
	}
	other := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/issues", token, map[string]any{
		"project": "OTHER", "title": "Written into a project the list does not name", "spec": "# Spec",
	}))
	if other.Code != http.StatusCreated {
		t.Fatalf("a person token's write into a project its list does not name: status=%d body=%s, want it written as before", other.Code, other.Body.String())
	}
}

// TestABrokerTokenRefusesABodyActorNamingAnotherSession: the one thing a body actor may not do is
// name a writer that is not the credential's, and the refusal points the caller at
// GET /api/v1/whoami, so the caller can see what it should have sent: GET /api/v2/me, which
// answers the same, names the session the token carries. The refusal does not name that session
// itself.
func TestABrokerTokenRefusesABodyActorNamingAnotherSession(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-whose-body-lies"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
	own := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker")

	for name, actor := range map[string]any{
		"another session": map[string]string{"kind": "session", "id": "ses_someone_else"},
		"a person":        map[string]string{"kind": "user", "id": apitest.BrokerTestPerson},
	} {
		t.Run(name, func(t *testing.T) {
			response := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/issues/"+own.Issue+"/comments", token, map[string]any{
				"body": "Written as someone else.", "actor": actor,
			}))
			if response.Code != http.StatusForbidden {
				t.Fatalf("status=%d body=%s, want 403", response.Code, response.Body.String())
			}
			refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
			if refusal.Code != "ACTOR_SESSION_MISMATCH" || !strings.Contains(refusal.Error, "/api/v1/whoami") || strings.Contains(refusal.Error, apitest.BrokerTestSession) {
				t.Fatalf("refusal = %+v, want ACTOR_SESSION_MISMATCH pointing at whoami and not naming %s", refusal, apitest.BrokerTestSession)
			}
			who := apitest.DecodeBody[apitest.MeAnswer](t, rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/me", token, nil)))
			if who.Session == nil || *who.Session != apitest.BrokerTestSession {
				t.Fatalf("whoami session = %q, want %s, the session the refusal sends the caller to read", core.DerefForTest(who.Session), apitest.BrokerTestSession)
			}
		})
	}
}

// TestABrokerTokenProvedByAnotherKeyIsRefused: a sound proof signed by a key the token is not
// bound to is what a stolen token looks like, and it gets its own code.
func TestABrokerTokenProvedByAnotherKeyIsRefused(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	owner, thief := testserver.NewBrokerCaller(t), testserver.NewBrokerCaller(t)
	const token = "a-token-bound-to-its-owners-key"
	rig.Broker.Says(token, apitest.LiveNamedToken(owner.Jkt))

	response := rig.Serve(thief.Presenting(t, http.MethodGet, "/api/v2/me", token, nil))
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status=%d body=%s, want 401", response.Code, response.Body.String())
	}
	if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response); refusal.Code != "BROKER_TOKEN_KEY_MISMATCH" {
		t.Fatalf("refusal = %+v, want BROKER_TOKEN_KEY_MISMATCH", refusal)
	}
}

// TestBrokerTokenRefusalsEachHaveTheirOwnCode: a token the broker does not hold as live and a proof
// already spent are each refused 401 with a code of its own, and a broker that answers nothing is
// a 503 (TestABrokerTokenTheBrokerCouldNotCheckIsAnswered503WithItsRetryAfter) — a caller told its
// token was refused would discard a live one.
// A live answer that names no validity is that 503 too, as is one whose person's not-held
// deadline has passed, which holds for no time: neither refuses the token. A live answer that
// holds for no time because its token expires within the broker's margin is the token not live.
func TestBrokerTokenRefusalsEachHaveTheirOwnCode(t *testing.T) {
	t.Parallel()
	t.Run("not live", func(t *testing.T) {
		rig := testserver.NewBrokerTokenRig(t)
		caller := testserver.NewBrokerCaller(t)
		const token = "a-token-the-broker-revoked"
		rig.Broker.Says(token, ciphertoken.Introspection{Active: false})

		response := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/me", token, nil))
		refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
		if response.Code != http.StatusUnauthorized || refusal.Code != "BROKER_TOKEN_NOT_ACTIVE" {
			t.Fatalf("status=%d refusal=%+v, want 401 BROKER_TOKEN_NOT_ACTIVE", response.Code, refusal)
		}
		if strings.Contains(refusal.Error, token) {
			t.Fatalf("the refusal repeats the token: %q", refusal.Error)
		}
	})
	t.Run("a spent proof", func(t *testing.T) {
		rig := testserver.NewBrokerTokenRig(t)
		caller := testserver.NewBrokerCaller(t)
		const token = "a-token-whose-proof-is-captured"
		rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))

		presented := caller.Presenting(t, http.MethodGet, "/api/v2/me", token, nil)
		replay := apitest.BrokerRequest(t, http.MethodGet, "/api/v2/me", nil,
			presented.Header.Get("Authorization"), presented.Header.Get("DPoP"))
		if first := rig.Serve(presented); first.Code != http.StatusOK {
			t.Fatalf("the first presentation: status=%d body=%s", first.Code, first.Body.String())
		}
		response := rig.Serve(replay)
		refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
		if response.Code != http.StatusUnauthorized || refusal.Code != "BROKER_TOKEN_PROOF_INVALID" {
			t.Fatalf("status=%d refusal=%+v, want 401 BROKER_TOKEN_PROOF_INVALID", response.Code, refusal)
		}
	})
	for _, row := range []struct {
		name   string
		change func(*ciphertoken.Introspection)
		status int
		code   string
	}{
		{"an answer naming no validity", func(answer *ciphertoken.Introspection) { answer.ValidFor = nil },
			http.StatusServiceUnavailable, "BROKER_UNAVAILABLE"},
		{"an answer whose not-held deadline passed", func(answer *ciphertoken.Introspection) {
			answer.NotHeldUntil, answer.ValidFor = cipheroauth.NotHeldUntilPassed, new(int64(0))
		}, http.StatusServiceUnavailable, "BROKER_UNAVAILABLE"},
		{"an answer holding for no time before its token's expiry", func(answer *ciphertoken.Introspection) { answer.ValidFor = new(int64(0)) },
			http.StatusUnauthorized, "BROKER_TOKEN_NOT_ACTIVE"},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := testserver.NewBrokerTokenRig(t)
			caller := testserver.NewBrokerCaller(t)
			const token = "a-token-whose-answer-says-how-long-it-holds"
			answer := apitest.LiveNamedToken(caller.Jkt)
			row.change(&answer)
			rig.Broker.Says(token, answer)

			response := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/me", token, nil))
			refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
			if response.Code != row.status || refusal.Code != row.code {
				t.Fatalf("status=%d refusal=%+v, want %d %s", response.Code, refusal, row.status, row.code)
			}
		})
	}
}

const failingProofStoreMessage = "terminating connection due to administrator command"

type failingProofStore struct{}

func (failingProofStore) CheckAndSetDPoPProofUsed(context.Context, string, string, string, string, string, time.Time) (bool, error) {
	return false, fmt.Errorf("record DPoP proof: %w", &pgconn.PgError{Severity: "FATAL", Code: pgerrcode.AdminShutdown, Message: failingProofStoreMessage})
}

type blockingProofStore struct {
	entered chan struct{}
}

func (s blockingProofStore) CheckAndSetDPoPProofUsed(ctx context.Context, _, _, _, _, _ string, _ time.Time) (bool, error) {
	s.entered <- struct{}{}
	<-ctx.Done()
	return false, fmt.Errorf("record DPoP proof: %w", ctx.Err())
}

type countingProofStore struct {
	asked *atomic.Int64
}

func (s countingProofStore) CheckAndSetDPoPProofUsed(context.Context, string, string, string, string, string, time.Time) (bool, error) {
	s.asked.Add(1)
	return false, nil
}

func requireProofStoreRefusal(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
	if response.Code != http.StatusServiceUnavailable || refusal.Code != apicode.ProofStoreUnavailable.Name() {
		t.Fatalf("status=%d refusal=%+v, want 503 PROOF_STORE_UNAVAILABLE", response.Code, refusal)
	}
	if got := response.Header().Get("Retry-After"); got != "1" {
		t.Fatalf("Retry-After = %q, want 1: nothing ran, and the caller is asked to come back", got)
	}
	if strings.Contains(refusal.Error, "broker") {
		t.Fatalf("the proof store's refusal names the broker: %q", refusal.Error)
	}
}

// A proof store that cannot record a live token's proof refuses the request 503
// PROOF_STORE_UNAVAILABLE with Retry-After: 1, never as the broker's fault or as a
// refusal of the token.
func TestAProofStoreThatFailsGets503ProofStoreUnavailable(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t, func(o *ciphertoken.Options) { o.Replay = failingProofStore{} })
	caller := testserver.NewBrokerCaller(t)
	const access = "a-token-whose-proof-cannot-be-recorded"
	rig.Broker.Says(access, apitest.LiveNamedToken(caller.Jkt))

	response := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/me", access, nil))
	requireProofStoreRefusal(t, response)
	if rig.Broker.Count() != 1 {
		t.Fatalf("the broker was asked %d times, want once: its answer came before the spend", rig.Broker.Count())
	}
}

// A broker that cannot be reached is still the broker's fault, 503 BROKER_UNAVAILABLE: the proof
// store's refusal is only the residue the broker's check leaves, and the store is never asked about
// a token the broker did not answer for.
func TestABrokerThatCannotBeReachedStillGets503BrokerUnavailable(t *testing.T) {
	t.Parallel()
	refused := "http://" + testport.Refused(t)
	asked := &atomic.Int64{}
	rig := testserver.NewBrokerTokenRig(t, func(o *ciphertoken.Options) {
		o.BrokerURL = refused
		o.Replay = countingProofStore{asked: asked}
	})
	caller := testserver.NewBrokerCaller(t)

	response := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/me", "a-token-nobody-can-be-asked-about", nil))
	refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
	if response.Code != http.StatusServiceUnavailable || refusal.Code != apicode.BrokerUnavailable.Name() {
		t.Fatalf("status=%d refusal=%+v, want 503 BROKER_UNAVAILABLE", response.Code, refusal)
	}
	if asked.Load() != 0 {
		t.Fatalf("the proof store was asked %d times for a token the broker never answered for, want none", asked.Load())
	}
}

// A proof store that does not answer holds no request past its bound. A double that blocks until
// its context ends is answered PROOF_STORE_UNAVAILABLE once that context ends, and Dispatch's own
// store, whose table another transaction holds locked, is answered PROOF_STORE_UNAVAILABLE while
// the lock is still held: the spend's own bound (dpopreplay.DPoPProofs, proofSpendTimeout) ended its
// wait, since nothing else would have.
func TestAProofStoreThatHangsRefusesWithinItsBound(t *testing.T) {
	t.Parallel()
	t.Run("a double that blocks until its context ends", func(t *testing.T) {
		entered := make(chan struct{}, 1)
		rig := testserver.NewBrokerTokenRig(t, func(o *ciphertoken.Options) { o.Replay = blockingProofStore{entered: entered} })
		caller := testserver.NewBrokerCaller(t)
		const access = "a-token-whose-proof-store-hangs"
		rig.Broker.Says(access, apitest.LiveNamedToken(caller.Jkt))

		ctx, end := context.WithCancel(context.Background())
		defer end()
		request := caller.Presenting(t, http.MethodGet, "/api/v2/me", access, nil).WithContext(ctx)
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- rig.Serve(request) }()
		testwait.Receive(t, "the spend to reach the proof store", entered)
		end()
		requireProofStoreRefusal(t, testwait.Receive(t, "the answer once the spend's context ended", answered))
	})
	t.Run("Dispatch's store behind a held lock", func(t *testing.T) {
		database := storetest.Open(t)
		rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Store: database},
			func(o *ciphertoken.Options) { o.Replay = dpopreplay.NewDPoPProofs(database.Pool) })
		caller := testserver.NewBrokerCaller(t)
		const access = "a-token-whose-proof-table-is-locked"
		rig.Broker.Says(access, apitest.LiveNamedToken(caller.Jkt))

		ctx := context.Background()
		holder, err := rig.Database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the transaction that holds the proof table: %v", err)
		}
		defer func() { _ = holder.Rollback(ctx) }()
		if _, err := holder.Exec(ctx, `lock table dpop_proofs in exclusive mode`); err != nil {
			t.Fatalf("lock the proof table: %v", err)
		}
		request := caller.Presenting(t, http.MethodGet, "/api/v2/me", access, nil)
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- rig.Serve(request) }()
		response := testwait.Receive(t, "the answer while the proof table is locked", answered)
		if err := holder.Rollback(ctx); err != nil {
			t.Fatalf("let go of the proof table: %v", err)
		}
		requireProofStoreRefusal(t, response)
	})
}

// A broker token's proof is spent by one statement on the primary pool: the store's own
// connections (storetest.SentStore), which dpopreplay.DPoPProofs spends on, carry exactly one
// statement bound to each request's own proof's jti, for a GET /api/v2/me, for an issue
// create that resolves its caller twice, and for the first request's proof presented again.
//
// Control: CheckAndSetDPoPProofUsed reading its row before it inserts sends a second statement
// bound to the jti, and each request fails at its count.
func TestASpendIsOneStatementOnThePrimaryPool(t *testing.T) {
	t.Parallel()
	sent := &storetest.SentStatements{}
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Store: storetest.SentStore(t, storetest.Open(t), sent)})
	caller := testserver.NewBrokerCaller(t)
	const access = "a-token-whose-spends-are-counted"
	rig.Broker.Says(access, apitest.LiveNamedToken(caller.Jkt))
	if created := rig.AsPerson(t, http.MethodPost, "/api/v2/projects", map[string]any{"key": apitest.BrokerTestProject, "name": "Broker"}); created.Code != http.StatusCreated {
		t.Fatalf("create the project as a person: status=%d body=%s", created.Code, created.Body.String())
	}
	whoami := caller.Presenting(t, http.MethodGet, "/api/v2/me", access, nil)
	replay := apitest.BrokerRequest(t, http.MethodGet, "/api/v2/me", nil, whoami.Header.Get("Authorization"), whoami.Header.Get("DPoP"))
	create := caller.Presenting(t, http.MethodPost, "/api/v1/issues", access, map[string]any{
		"project": apitest.BrokerTestProject, "title": "Written under one spend", "spec": "# Spec",
		"actor": map[string]any{"kind": "session", "id": apitest.BrokerTestSession},
	})
	for _, request := range []struct {
		name    string
		request *http.Request
		status  int
	}{
		{name: "whoami", request: whoami, status: http.StatusOK},
		{name: "an issue create", request: create, status: http.StatusCreated},
		{name: "the whoami's proof again", request: replay, status: http.StatusUnauthorized},
	} {
		jti := proofJTI(t, request.request.Header.Get("DPoP"))
		from := len(sent.Statements())
		if response := rig.Serve(request.request); response.Code != request.status {
			t.Fatalf("%s: status=%d body=%s, want %d", request.name, response.Code, response.Body.String(), request.status)
		}
		if blind := sent.Blind(); len(blind) > 0 {
			t.Fatalf("the statement recorder could not read what the server sent: %v", blind)
		}
		spends := 0
		for _, statement := range sent.Statements()[from:] {
			if bound, _ := statement.Text(0); bound == jti {
				spends++
			}
		}
		if spends != 1 {
			t.Fatalf("%s sent %d statements bound to its proof's jti on the primary pool, want the one spend", request.name, spends)
		}
	}
}

func proofJTI(t *testing.T, proof string) string {
	t.Helper()
	parts := strings.Split(proof, ".")
	if len(parts) != 3 {
		t.Fatalf("the proof has %d parts, want a compact JWS's 3", len(parts))
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode the proof's payload: %v", err)
	}
	var claims struct {
		JTI string `json:"jti"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil || claims.JTI == "" {
		t.Fatalf("read the proof's jti: %v", err)
	}
	return claims.JTI
}

// TestABrokerTokenTheBrokerCouldNotCheckIsAnswered503WithItsRetryAfter: the broker answers an
// introspection 503 asking for a wait when it could not check Dispatch's own account token
// because the key set of that token's issuer could not be read. Dispatch answers 503
// BROKER_UNAVAILABLE asking for that wait, a wait past a minute included, so its caller does not
// send again sooner than the broker asked; a broker that answers nothing names no wait, and the
// 503 carries no Retry-After.
func TestABrokerTokenTheBrokerCouldNotCheckIsAnswered503WithItsRetryAfter(t *testing.T) {
	t.Parallel()
	const presented = "a-token-the-broker-could-not-check-its-caller-for"
	unavailable := func(t *testing.T, rig *testserver.BrokerTokenRig, retryAfter string) {
		t.Helper()
		response := rig.Serve(testserver.NewBrokerCaller(t).Presenting(t, http.MethodGet, "/api/v2/me", presented, nil))
		refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
		if response.Code != http.StatusServiceUnavailable || refusal.Code != "BROKER_UNAVAILABLE" || response.Header().Get("Retry-After") != retryAfter {
			t.Fatalf("status=%d refusal=%+v Retry-After=%q, want 503 BROKER_UNAVAILABLE with Retry-After %q",
				response.Code, refusal, response.Header().Get("Retry-After"), retryAfter)
		}
	}
	for _, asking := range []string{"5", "90"} {
		t.Run("the broker's 503 asking "+asking+" s", func(t *testing.T) {
			outage := cipherfake.KeySetOutage(asking)
			rig := testserver.NewBrokerTokenRig(t)
			rig.Broker.Answers(presented, outage.Write)
			unavailable(t, rig, asking)
		})
	}
	t.Run("the broker unreachable", func(t *testing.T) {
		refused := "http://" + testport.Refused(t)
		unavailable(t, testserver.NewBrokerTokenRig(t, func(o *ciphertoken.Options) { o.BrokerURL = refused }), "")
	})
}

// TestAMachineLoginsOwnTokenIsRefusedAndNeverFilledInFromTheBody: the broker sets a session and
// a person only from an exchange's claims, so a machine login's own access token — live, bound
// to the caller's key, issued to the agent-secrets helper — answers with neither. Dispatch
// records every write under the session its credential proved, so such a token is refused by
// name: GET /api/v2/me will not say who it is, and a write will not take the session its body names.
func TestAMachineLoginsOwnTokenIsRefusedAndNeverFilledInFromTheBody(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-machine-logins-own-access-token"
	rig.Broker.Says(token, apitest.MachineLoginToken(caller.Jkt))
	testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker")

	who := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/me", token, nil))
	refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, who)
	if who.Code != http.StatusUnauthorized || refusal.Code != "BROKER_TOKEN_NOT_A_SESSION" {
		t.Fatalf("whoami: status=%d refusal=%+v, want 401 BROKER_TOKEN_NOT_A_SESSION", who.Code, refusal)
	}
	if strings.Contains(refusal.Error, token) {
		t.Fatalf("the refusal repeats the token: %q", refusal.Error)
	}

	const chosen = "ses-chosen-by-the-body"
	written := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/issues", token, map[string]any{
		"project": apitest.BrokerTestProject, "title": "Filed by a machine login", "spec": "# Spec",
		"actor": map[string]any{"kind": "session", "id": chosen},
	}))
	refused := apitest.DecodeBody[apitest.RefusalAnswer](t, written)
	if written.Code != http.StatusUnauthorized || refused.Code != "BROKER_TOKEN_NOT_A_SESSION" {
		t.Fatalf("a write: status=%d body=%s, want 401 BROKER_TOKEN_NOT_A_SESSION", written.Code, written.Body.String())
	}
	if strings.Contains(written.Body.String(), chosen) {
		t.Fatalf("the refusal carries the session the body named: %s", written.Body.String())
	}
	issues := rig.AsPerson(t, http.MethodGet, "/api/v1/issues?project="+apitest.BrokerTestProject, nil)
	if strings.Contains(issues.Body.String(), "Filed by a machine login") {
		t.Fatalf("the refused write created an issue: %s", issues.Body.String())
	}
}

// TestABrokerTokenUnderTheBearerSchemeIsRefusedAsItAlwaysWas: RFC 9449 Section 7.2 refuses a
// DPoP-bound token presented under any other scheme, and Dispatch's bearer branches are untouched
// — such a presentation is the unknown personal token it has always been, and the broker is never
// asked about it.
func TestABrokerTokenUnderTheBearerSchemeIsRefusedAsItAlwaysWas(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-presented-the-wrong-way"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))

	response := rig.Serve(apitest.BrokerRequest(t, http.MethodGet, "/api/v2/me", nil, "Bearer "+token, ""))
	refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
	if response.Code != http.StatusUnauthorized || refusal.Code != "UNAUTHORIZED" {
		t.Fatalf("status=%d refusal=%+v, want 401 UNAUTHORIZED", response.Code, refusal)
	}
	if rig.Broker.Count() != 0 {
		t.Fatalf("the broker was asked %d times about a bearer presentation, want none", rig.Broker.Count())
	}
}

// TestADPoPPresentationWithoutABrokerIsRefusedAsItAlwaysWas: a Dispatch with no broker configured
// has no such credential kind, and the answer is what any Authorization header that is not a
// bearer has always been here.
func TestADPoPPresentationWithoutABrokerIsRefusedAsItAlwaysWas(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	caller := testserver.NewBrokerCaller(t)
	presented := caller.Presenting(t, http.MethodGet, "/api/v2/me", "a-token-nobody-here-decides", nil)

	response := httptest.NewRecorder()
	handler.ServeHTTP(response, presented)
	refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
	if response.Code != http.StatusUnauthorized || refusal.Code != "UNAUTHORIZED" || refusal.Error != "invalid bearer token" {
		t.Fatalf("status=%d refusal=%+v, want 401 UNAUTHORIZED invalid bearer token", response.Code, refusal)
	}
}

// TestTheOtherCredentialsAreUnaffectedByTheBrokerBranch: a cookie caller and a personal-token
// caller resolve exactly as they did, on a server that decides broker tokens too — the personal
// token's write still has to name its own session, since that credential proves none.
func TestTheOtherCredentialsAreUnaffectedByTheBrokerBranch(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)

	person := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, "/api/v2/me", nil, "", ""), apitest.BrokerTestPerson))
	if person.Code != http.StatusOK {
		t.Fatalf("whoami as a person: status=%d body=%s", person.Code, person.Body.String())
	}
	if answer := apitest.DecodeBody[apitest.MeAnswer](t, person); answer.Kind != "user" || answer.Person == nil || *answer.Person != apitest.BrokerTestPerson {
		t.Fatalf("whoami as a person = %+v, want the signed-in person", answer)
	}

	minted := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{"name": "laptop"}, "", ""), apitest.BrokerTestPerson))
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint a personal token: status=%d body=%s", minted.Code, minted.Body.String())
	}
	personal := apitest.DecodeBody[struct {
		Token string `json:"token"`
	}](t, minted).Token
	if personal == "" {
		t.Fatalf("the minted token is empty: %s", minted.Body.String())
	}

	agent := rig.Serve(apitest.BrokerRequest(t, http.MethodGet, "/api/v2/me", nil, "Bearer "+personal, ""))
	if agent.Code != http.StatusOK {
		t.Fatalf("whoami under a personal token: status=%d body=%s", agent.Code, agent.Body.String())
	}
	answer := apitest.DecodeBody[apitest.MeAnswer](t, agent)
	if answer.Kind != "agent" || answer.Person == nil || *answer.Person != apitest.BrokerTestPerson {
		t.Fatalf("whoami under a personal token = %+v, want the token's owner", answer)
	}
	if answer.Session != nil || answer.Project != nil {
		t.Fatalf("whoami under a personal token = %+v, want no session and no project: it proves neither", answer)
	}

	unnamed := rig.Serve(apitest.BrokerRequest(t, http.MethodPost, "/api/v2/projects", map[string]any{"key": "PRS", "name": "Personal"}, "Bearer "+personal, ""))
	refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, unnamed)
	if unnamed.Code != http.StatusBadRequest || refusal.Code != "ACTOR_KIND" {
		t.Fatalf("a personal token writing with no actor: status=%d refusal=%+v, want 400 ACTOR_KIND", unnamed.Code, refusal)
	}
}

// TestDispatchKeepsABrokerAnswerTenMinutesAtMost: once the broker stops holding a token live,
// Dispatch refuses it no later than ten minutes after the live answer it remembered, on a new
// request (GET /api/v2/me) and on an open socket's re-resolution (callerStillResolves),
// so a person the broker stops serving loses Dispatch within that bound. The broker's live answer
// expires an hour after it was given, so the token's own expiry ends nothing here. The cache reads
// the verifier's clock (ciphertoken.Options.Now), a fake the row moves to ten minutes past the
// remembered answer; a proof's acceptance stays on the real clock. Control: a cache that keeps a
// live answer past ten minutes still serves both there, and the row fails naming each.
func TestDispatchKeepsABrokerAnswerTenMinutesAtMost(t *testing.T) {
	t.Parallel()
	cacheClock := clocktest.New(time.Now())
	rig := testserver.NewBrokerTokenRig(t, func(options *ciphertoken.Options) { options.Now = cacheClock.Now })
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-the-broker-stops-holding-live"
	rig.Broker.Says(token, apitest.LiveNamedTokenAt(caller.Jkt, cacheClock.Now()))
	served := testserver.DirectServer(rig.Deps)
	remembered := cacheClock.Now()

	if who := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/me", token, nil)); who.Code != http.StatusOK {
		t.Fatalf("whoami while the broker holds the token live: status=%d body=%s", who.Code, who.Body.String())
	}
	socket := caller.Presenting(t, http.MethodGet, "/ws/live", token, nil)
	socket = socket.WithContext(context.WithValue(socket.Context(), core.BrokerSocketKeptKeyForTest{}, &core.BrokerSocketKeptForTest{}))
	if _, _, err := api.ServerOptionalActorForTest(served, socket); err != nil {
		t.Fatalf("the socket's upgrade while the broker holds the token live: %v", err)
	}
	if err := api.ServerCallerStillResolvesForTest(served, socket); err != nil {
		t.Fatalf("the open socket's caller while the broker holds the token live: %v", err)
	}

	rig.Broker.Says(token, ciphertoken.Introspection{Active: false})
	cacheClock.Set(remembered.Add(10 * time.Minute))
	who := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/me", token, nil))
	if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, who); who.Code != http.StatusUnauthorized || refusal.Code != "BROKER_TOKEN_NOT_ACTIVE" {
		t.Errorf("whoami ten minutes after the live answer, the broker no longer holding the token live: status=%d refusal=%+v, want 401 BROKER_TOKEN_NOT_ACTIVE", who.Code, refusal)
	}
	if err := api.ServerCallerStillResolvesForTest(served, socket); err == nil {
		t.Errorf("the open socket's caller still resolves ten minutes after the live answer, the broker no longer holding the token live")
	}
}

func TestABrokerTokenReadsAndWritesBeforeItsExpiryAndNotFromItOn(t *testing.T) {
	t.Parallel()
	const left = 3 * time.Second
	now := clocktest.New(time.Now())
	rig := testserver.NewBrokerTokenRig(t, func(options *ciphertoken.Options) { options.Now = now.Now })
	apitest.WantStatus(t, "create the project as a person", rig.AsPerson(t, http.MethodPost, "/api/v2/projects", map[string]any{
		"key": apitest.BrokerTestProject, "name": "Broker",
	}), http.StatusCreated)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-that-expires"
	expiry := now.Now().Add(left)
	live := apitest.LiveNamedTokenAt(caller.Jkt, now.Now())
	live.ExpiresAt, live.ValidFor = expiry.Unix(), new(int64(left/time.Second))
	rig.Broker.Says(token, live)
	read := func() *httptest.ResponseRecorder {
		return rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/me", token, nil))
	}
	write := func(title string) *httptest.ResponseRecorder {
		return rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/issues", token, map[string]any{
			"project": apitest.BrokerTestProject, "title": title, "spec": "# Spec",
		}))
	}
	apitest.WantStatus(t, "a read before the expiry", read(), http.StatusOK)
	apitest.WantStatus(t, "a write before the expiry", write("Before the expiry"), http.StatusCreated)

	rig.Broker.Says(token, ciphertoken.Introspection{Active: false})
	now.Set(expiry)
	for name, answer := range map[string]*httptest.ResponseRecorder{"read": read(), "write": write("From the expiry on")} {
		if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, answer); answer.Code != http.StatusUnauthorized || refusal.Code != "BROKER_TOKEN_NOT_ACTIVE" {
			t.Errorf("a %s at the token's expiry: status=%d refusal=%+v, want 401 BROKER_TOKEN_NOT_ACTIVE", name, answer.Code, refusal)
		}
	}
	var issues int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from issues`).Scan(&issues); err != nil {
		t.Fatal(err)
	}
	if issues != 1 {
		t.Errorf("the store holds %d issues, want the one written before the expiry", issues)
	}
}

// TestTheRateRefusalCarriesTheWaitInItsHeader: the introspection bucket's refusal tells the
// caller when to come back in Retry-After as well as in its prose, as the broker's own 429s do,
// so a client reads the wait without parsing a sentence. The bucket here holds one request, so
// the second presentation of a token the broker has not been asked about meets it. The bucket
// reads the verifier's clock (ciphertoken.Options.Now), a fake here that never moves, so it
// refills nothing between the two presentations however long the machine takes over them.
func TestTheRateRefusalCarriesTheWaitInItsHeader(t *testing.T) {
	t.Parallel()
	bucketClock := clocktest.New(time.Now())
	rig := testserver.NewBrokerTokenRig(t, func(o *ciphertoken.Options) {
		o.AddressLimit = ratelimit.Limit{Every: time.Minute, Burst: 1}
		o.Now = bucketClock.Now
	})
	caller := testserver.NewBrokerCaller(t)

	spent := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/me", "the-token-that-spends-the-bucket", nil))
	if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, spent); spent.Code != http.StatusUnauthorized || refusal.Code != "BROKER_TOKEN_NOT_ACTIVE" {
		t.Fatalf("the request that spends the bucket: status=%d refusal=%+v, want 401 BROKER_TOKEN_NOT_ACTIVE", spent.Code, refusal)
	}

	limited := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/me", "a-second-token", nil))
	refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, limited)
	if limited.Code != http.StatusTooManyRequests || refusal.Code != "BROKER_TOKEN_RATE_LIMITED" {
		t.Fatalf("status=%d refusal=%+v, want 429 BROKER_TOKEN_RATE_LIMITED", limited.Code, refusal)
	}
	if got := limited.Header().Get("Retry-After"); got != "60" {
		t.Fatalf("Retry-After = %q, want the bucket's minute as whole seconds", got)
	}
	if rig.Broker.Count() != 1 {
		t.Fatalf("the refused request reached the broker: %d introspections, want 1", rig.Broker.Count())
	}
}

// TestAServiceOnlyBrokerTokenReadsAndIsNamedByWhoami: a machine nobody has signed in on holds a
// token the broker says names a session and a service, no person and no project. It is a
// session's credential like any other — GET /api/v2/me names the session and the service, and a
// read answers — and only its writes are refused (the test below). It answers its project scope,
// person, which is what tells it from a job's token, whose service writes.
func TestAServiceOnlyBrokerTokenReadsAndIsNamedByWhoami(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-naming-no-person"
	rig.Broker.Says(token, apitest.ServiceOnlyToken(caller.Jkt))
	own := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker")

	who := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/me", token, nil))
	if who.Code != http.StatusOK {
		t.Fatalf("whoami under a service-only token: status=%d body=%s", who.Code, who.Body.String())
	}
	answer := apitest.DecodeBody[apitest.MeAnswer](t, who)
	if answer.Kind != "agent" || answer.Session == nil || *answer.Session != apitest.BrokerTestSession {
		t.Fatalf("whoami = %+v, want the session the token names", answer)
	}
	if answer.Service == nil || *answer.Service != apitest.BrokerTestService {
		t.Fatalf("whoami service = %v, want %q", answer.Service, apitest.BrokerTestService)
	}
	if answer.Person != nil {
		t.Fatalf("whoami person = %q, want null: the token names no person", *answer.Person)
	}
	if answer.Project != nil {
		t.Fatalf("whoami project = %q, want null: the token is held to no one project", *answer.Project)
	}
	if answer.ProjectScope == nil || *answer.ProjectScope != cipheroauth.ProjectScopePerson {
		t.Fatalf("whoami project_scope = %v, want %q: %s", answer.ProjectScope, cipheroauth.ProjectScopePerson, who.Body.String())
	}
	if answer.SignInRequired == nil || !*answer.SignInRequired {
		t.Fatalf("whoami answered %s, want sign_in_required true: Dispatch refuses every write of a machine nobody has signed in on", who.Body.String())
	}

	read := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v1/issues/"+own.Issue, token, nil))
	if read.Code != http.StatusOK {
		t.Fatalf("read an issue under a service-only token: status=%d body=%s", read.Code, read.Body.String())
	}
}

// TestAServiceOnlyBrokerTokenIsRefusedEveryWrite: the refusal is at the one chokepoint register
// wraps every mutating row in, so it covers every write class — a project's object, the
// deployment's own rows, a write whose project its body names, and a session's own rows — and
// the rows below are one of each. It comes before every part of the route's caller rule but the
// scopes it implies, so a route whose rule refuses the token for another session, for a bearer's
// or a browser's credential gives it the same refusal. Each refusal names the command that makes
// the write possible, and nothing lands.
func TestAServiceOnlyBrokerTokenIsRefusedEveryWrite(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-that-may-not-write"
	rig.Broker.Says(token, apitest.ServiceOnlyToken(caller.Jkt))
	own := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker")

	writes := map[string]struct {
		method, path string
		body         any
	}{
		"a comment on its own project's issue": {
			http.MethodPost, "/api/v1/issues/" + own.Issue + "/comments",
			map[string]any{"body": "Written by nobody."},
		},
		"an issue whose body names the project": {
			http.MethodPost, "/api/v1/issues",
			map[string]any{"project": apitest.BrokerTestProject, "title": "Filed by nobody", "spec": "# Spec"},
		},
		"a project of the deployment's own": {
			http.MethodPost, "/api/v2/projects",
			map[string]any{"key": "NEW", "name": "New"},
		},
		"an artifact of its own session": {
			http.MethodPost, "/api/v1/agents/" + apitest.BrokerTestSession + "/artifacts",
			map[string]any{"name": "notes.md", "content": "# Notes"},
		},
		"an artifact of another session": {
			http.MethodPost, "/api/v1/agents/ses_other_0001/artifacts",
			map[string]any{"name": "notes.md", "content": "# Notes"},
		},
		"an artifact of another session at /api/v2": {
			http.MethodPost, "/api/v2/agents/ses_other_0001/artifacts",
			map[string]any{"name": "notes.md", "content": "# Notes"},
		},
		"the unlink of a GitHub account, a browser's route": {
			http.MethodDelete, "/api/v2/me/github-account", nil,
		},
		"a reply, a bearer's route": {
			http.MethodPost, "/api/v1/comments/00000000-0000-0000-0000-000000000000/reply",
			map[string]any{"body": "Replied by nobody."},
		},
	}
	for name, write := range writes {
		t.Run(name, func(t *testing.T) {
			response := rig.Serve(caller.Presenting(t, write.method, write.path, token, write.body))
			refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
			if response.Code != http.StatusForbidden || refusal.Code != contracts.DispatchSignInRequired {
				t.Fatalf("status=%d refusal=%+v, want 403 %s", response.Code, refusal, contracts.DispatchSignInRequired)
			}
			if !strings.Contains(refusal.Error, "agent-secrets login") {
				t.Fatalf("the refusal does not name the sign-in command: %q", refusal.Error)
			}
			if !strings.Contains(refusal.Error, apitest.BrokerTestService) {
				t.Fatalf("the refusal does not name the service: %q", refusal.Error)
			}
		})
	}

	issues := rig.AsPerson(t, http.MethodGet, "/api/v1/issues?project="+apitest.BrokerTestProject, nil)
	if strings.Contains(issues.Body.String(), "Filed by nobody") {
		t.Fatalf("a refused write created an issue: %s", issues.Body.String())
	}
	projects := rig.AsPerson(t, http.MethodGet, "/api/v2/projects", nil)
	if strings.Contains(projects.Body.String(), `"NEW"`) {
		t.Fatalf("a refused write created a project: %s", projects.Body.String())
	}
}

// TestAPersonlessTokenWritesAsItsAccount: a token an account entry naming no person minted acts as
// that account. GET /api/v2/me names the session and the account as its service, and no person, no
// project and no scope; its writes land, of every class the sign-in check would refuse a
// machine's — a project's object, a write whose body names its project and a session's own
// rows — and each is recorded as the session the token proved, acting for the account and for no
// person, proven. The session check still holds it to its own session's rows: an upload into
// another session's conversation is 403 SESSION_SCOPE and stores nothing. The same writes under a
// machine's token that names a service and no person stay refused
// (TestAServiceOnlyBrokerTokenIsRefusedEveryWrite), and so does a route that needs the person
// scope, which such a token does not hold.
func TestAPersonlessTokenWritesAsItsAccount(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-of-an-account-entry-naming-no-person"
	rig.Broker.Says(token, apitest.PersonlessAccountToken(caller.Jkt))
	own := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker")

	who := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/me", token, nil))
	if who.Code != http.StatusOK {
		t.Fatalf("whoami under a personless account token: status=%d body=%s", who.Code, who.Body.String())
	}
	answer := apitest.DecodeBody[apitest.MeAnswer](t, who)
	if answer.Kind != "agent" || answer.Session == nil || *answer.Session != apitest.BrokerTestSession ||
		answer.Service == nil || *answer.Service != apitest.BrokerTestAccount || answer.Person != nil || answer.Project != nil || len(answer.Scopes) != 0 {
		t.Fatalf("whoami = %+v, want the session %s acting for the service %s, no person, no project and no scope", answer, apitest.BrokerTestSession, apitest.BrokerTestAccount)
	}
	if answer.SignInRequired == nil || *answer.SignInRequired {
		t.Fatalf("whoami answered %s, want sign_in_required false: the account's writes are recorded under it, so no sign-in is needed", who.Body.String())
	}

	comment := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/issues/"+own.Issue+"/comments", token, map[string]any{
		"body": "Written by the account.",
	}))
	if comment.Code != http.StatusCreated {
		t.Fatalf("a comment on a project's issue: status=%d body=%s", comment.Code, comment.Body.String())
	}
	issue := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/issues", token, map[string]any{
		"project": apitest.BrokerTestProject, "title": "Filed by the account", "spec": "# Spec",
	}))
	if issue.Code != http.StatusCreated {
		t.Fatalf("an issue whose body names its project: status=%d body=%s", issue.Code, issue.Body.String())
	}
	filed := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, issue).Key
	type recordedActor struct {
		Kind    string  `json:"kind"`
		ID      string  `json:"id"`
		Owner   *string `json:"owner"`
		Service *string `json:"service"`
		Project *string `json:"project"`
		Proven  bool    `json:"proven"`
	}
	requireTheAccount := func(t *testing.T, what string, actor recordedActor) {
		t.Helper()
		if actor.Kind != "session" || actor.ID != apitest.BrokerTestSession || !actor.Proven {
			t.Fatalf("%s is recorded as %s:%s (proven %t), want the session %s the token proved", what, actor.Kind, actor.ID, actor.Proven, apitest.BrokerTestSession)
		}
		if actor.Service == nil || *actor.Service != apitest.BrokerTestAccount {
			t.Fatalf("%s is recorded under the service %v, want the account %s", what, actor.Service, apitest.BrokerTestAccount)
		}
		if actor.Owner != nil || actor.Project != nil {
			t.Fatalf("%s is recorded with owner %v and project %v, want neither: the token names no person and no project", what, actor.Owner, actor.Project)
		}
	}
	upload := rig.Serve(caller.PresentingUpload(t, "/api/v1/agents/"+apitest.BrokerTestSession+"/artifacts", token,
		"shot.png", "image/png", apitest.PngBytes("the account's own conversation")))
	if upload.Code != http.StatusCreated {
		t.Fatalf("an upload into its own session's conversation: status=%d body=%s", upload.Code, upload.Body.String())
	}
	requireTheAccount(t, "the session's upload", apitest.DecodeBody[struct {
		Artifact struct {
			CreatedBy recordedActor `json:"created_by"`
		} `json:"artifact"`
	}](t, upload).Artifact.CreatedBy)

	t.Run("another session's rows are refused", func(t *testing.T) {
		const anotherSession = "01a1058e-f14f-7684-87eb-3dc885955552"
		intruding := rig.Serve(caller.PresentingUpload(t, "/api/v1/agents/"+anotherSession+"/artifacts", token,
			"shot.png", "image/png", apitest.PngBytes("another session's conversation")))
		if intruding.Code != http.StatusForbidden {
			t.Fatalf("an upload into another session's conversation: status=%d body=%s, want 403 %s", intruding.Code, intruding.Body.String(), apicode.SessionScope.V1Name())
		}
		refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, intruding)
		if refusal.Code != apicode.SessionScope.V1Name() {
			t.Fatalf("an upload into another session's conversation: refusal=%+v, want %s", refusal, apicode.SessionScope.V1Name())
		}
		if strings.Contains(refusal.Error, apitest.BrokerTestSession) || !strings.Contains(refusal.Error, anotherSession) || !strings.Contains(refusal.Error, "/api/v1/whoami") {
			t.Fatalf("refusal %q, want the addressed session %s and whoami, not the credential's session %s",
				refusal.Error, anotherSession, apitest.BrokerTestSession)
		}
		read := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet,
			"/api/v1/agents/"+anotherSession+"/artifacts/shot-png", nil, "", ""), apitest.BrokerTestPerson))
		if read.Code != http.StatusNotFound {
			t.Fatalf("the other session's conversation: status=%d body=%s, want nothing stored in it", read.Code, read.Body.String())
		}
	})

	for _, key := range []string{own.Issue, filed} {
		listed := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, "/api/v1/issues/"+key+"/events", nil, "", ""), apitest.BrokerTestPerson))
		if listed.Code != http.StatusOK {
			t.Fatalf("read %s's events: status=%d body=%s", key, listed.Code, listed.Body.String())
		}
		var written []recordedActor
		for _, event := range apitest.DecodeBody[[]struct {
			Type  string        `json:"type"`
			Actor recordedActor `json:"actor"`
		}](t, listed) {
			if event.Actor.ID == apitest.BrokerTestSession {
				written = append(written, event.Actor)
			}
		}
		if len(written) == 0 {
			t.Fatalf("%s's events name no write of the session %s: %s", key, apitest.BrokerTestSession, listed.Body.String())
		}
		for _, actor := range written {
			requireTheAccount(t, key+"'s event", actor)
		}
	}

	refused := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v2/broadcasts", token, map[string]any{
		"body": "To every session.",
	}))
	if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, refused); refused.Code != http.StatusForbidden || refusal.Code != "OAUTH_SCOPE_REQUIRED" {
		t.Fatalf("a broadcast, which needs the person scope: status=%d refusal=%+v, want 403 OAUTH_SCOPE_REQUIRED: the token holds no scope, and its writes are not refused %s", refused.Code, refusal, contracts.DispatchSignInRequired)
	}
}

// TestWhoamiSaysNoSignInForEveryCredentialThatMayWrite: GET /api/v2/me answers sign_in_required
// false for every credential the sign-in check lets write — a personal token, the deployment's shared
// token, a verified service-account token and a broker token that names a person — so a client
// reading the field tells none of them to run `agent-secrets login`. The broker tokens naming a
// service and no person are tested elsewhere: a machine's answers true, and an account's and a
// job's answer false (TestAPersonlessTokenWritesAsItsAccount, TestAJobBrokerTokenIsNamedByWhoami).
func TestWhoamiSaysNoSignInForEveryCredentialThatMayWrite(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Oidc: issuer.Verifier(t)})
	caller := testserver.NewBrokerCaller(t)
	const brokerToken = "a-token-that-names-a-person"
	rig.Broker.Says(brokerToken, apitest.PersonScopedTokenAnswer(caller.Jkt))
	for _, row := range []struct {
		name string
		call func() *httptest.ResponseRecorder
	}{
		{"a personal token", func() *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, rig.Handler, http.MethodGet, "/api/v2/me", nil, testserver.PersonalTokenHolding(t, rig.Database, model.ScopePerson))
		}},
		{"the deployment's shared token", func() *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, rig.Handler, http.MethodGet, "/api/v2/me", nil, "agent-token")
		}},
		{"a verified service-account token", func() *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, rig.Handler, http.MethodGet, "/api/v2/me", nil, issuer.MintMethod(t, apitest.ServiceTokenAudience))
		}},
		{"a broker token that names a person", func() *httptest.ResponseRecorder {
			return rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/me", brokerToken, nil))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			response := row.call()
			if response.Code != http.StatusOK {
				t.Fatalf("whoami under %s: status=%d body=%s", row.name, response.Code, response.Body.String())
			}
			answer := apitest.DecodeBody[apitest.MeAnswer](t, response)
			if answer.Kind != "agent" || answer.SignInRequired == nil || *answer.SignInRequired {
				t.Fatalf("whoami under %s answered %s, want kind agent and sign_in_required false: Dispatch lets it write", row.name, response.Body.String())
			}
		})
	}
}

// TestAServiceOnlyBrokerTokenWithNoProofIsRefused: the new caller kind changes nothing about how
// a token is presented. A DPoP-bound token sent with no proof at all is refused where it always
// was — the broker holds it live and the proof check is what turns it down — so no write
// refusal is ever reached, there being no caller to refuse, and a write under it lands nothing.
func TestAServiceOnlyBrokerTokenWithNoProofIsRefused(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-sent-without-its-proof"
	rig.Broker.Says(token, apitest.ServiceOnlyToken(caller.Jkt))
	testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker")

	response := rig.Serve(apitest.BrokerRequest(t, http.MethodGet, "/api/v2/me", nil, "DPoP "+token, ""))
	refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
	if response.Code != http.StatusUnauthorized || refusal.Code != "BROKER_TOKEN_PROOF_INVALID" {
		t.Fatalf("status=%d refusal=%+v, want 401 BROKER_TOKEN_PROOF_INVALID", response.Code, refusal)
	}

	written := rig.Serve(apitest.BrokerRequest(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": apitest.BrokerTestProject, "title": "Filed with no proof", "spec": "# Spec",
	}, "DPoP "+token, ""))
	refused := apitest.DecodeBody[apitest.RefusalAnswer](t, written)
	if written.Code != http.StatusUnauthorized || refused.Code != "BROKER_TOKEN_PROOF_INVALID" {
		t.Fatalf("a write: status=%d refusal=%+v, want 401 BROKER_TOKEN_PROOF_INVALID", written.Code, refused)
	}
	issues := rig.AsPerson(t, http.MethodGet, "/api/v1/issues?project="+apitest.BrokerTestProject, nil)
	if strings.Contains(issues.Body.String(), "Filed with no proof") {
		t.Fatalf("the unproved write created an issue: %s", issues.Body.String())
	}
}

// TestAJobBrokerTokenWritesAsItsSessionForItsService: a job's token names its identity as its
// service and no person, and its writes land in the one project its entry names: an issue, a
// comment on it and a change of its status. Each write's event names the session the token proved
// as its actor, the job's identity as the service it acted for, and no owner.
func TestAJobBrokerTokenWritesAsItsSessionForItsService(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-job-token-naming-one-project"
	rig.Broker.Says(token, apitest.LiveJobNamedToken(caller.Jkt))
	testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker")

	created := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/issues", token, map[string]any{
		"project": apitest.BrokerTestProject, "title": "Filed by a job", "spec": "# Spec",
	}))
	if created.Code != http.StatusCreated {
		t.Fatalf("a job's issue in its own project: status=%d body=%s, want 201", created.Code, created.Body.String())
	}
	key := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, created).Key
	commented := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/issues/"+key+"/comments", token, map[string]any{
		"body": "Written by a job.",
	}))
	if commented.Code != http.StatusCreated {
		t.Fatalf("a job's comment: status=%d body=%s, want 201", commented.Code, commented.Body.String())
	}
	moved := rig.Serve(caller.Presenting(t, http.MethodPatch, "/api/v1/issues/"+key, token, map[string]any{
		"status": "in_progress",
	}))
	if moved.Code != http.StatusOK {
		t.Fatalf("a job's status change: status=%d body=%s, want 200", moved.Code, moved.Body.String())
	}

	listed := rig.AsPerson(t, http.MethodGet, "/api/v1/issues/"+key+"/events", nil)
	if listed.Code != http.StatusOK {
		t.Fatalf("read the issue's events: status=%d body=%s", listed.Code, listed.Body.String())
	}
	seen := map[string]bool{}
	for _, event := range apitest.DecodeBody[[]model.Event](t, listed) {
		switch event.Type {
		case "issue.created", "comment.created", "issue.updated":
		default:
			continue
		}
		seen[event.Type] = true
		actor := event.Actor
		if actor.Kind != "session" || actor.ID != apitest.BrokerTestSession {
			t.Errorf("the %s event's actor = %s:%s, want the session the token proved", event.Type, actor.Kind, actor.ID)
		}
		if actor.Service == nil || *actor.Service != apitest.BrokerTestJob {
			t.Errorf("the %s event's service = %v, want %q", event.Type, actor.Service, apitest.BrokerTestJob)
		}
		if actor.Owner != nil {
			t.Errorf("the %s event's owner = %q, want none: the token names no person", event.Type, *actor.Owner)
		}
	}
	if !seen["issue.created"] || !seen["comment.created"] || !seen["issue.updated"] {
		t.Fatalf("the issue's events hold %v, want issue.created, comment.created and issue.updated", seen)
	}
}

// TestAJobBrokerTokenWritesEveryClass: the write rule that refuses a machine nobody signed in on
// lets a job's token through at the same chokepoint, so a job's public token writes every class
// TestAServiceOnlyBrokerTokenIsRefusedEveryWrite is refused: a project's object, a write whose
// project its body names, the deployment's own rows, and its own session's rows.
func TestAJobBrokerTokenWritesEveryClass(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-job-token-naming-public"
	rig.Broker.Says(token, apitest.LiveJobPublicToken(caller.Jkt))
	own := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker")

	writes := map[string]func(t *testing.T) *http.Request{
		"a comment on a project's issue": func(t *testing.T) *http.Request {
			return caller.Presenting(t, http.MethodPost, "/api/v1/issues/"+own.Issue+"/comments", token,
				map[string]any{"body": "Written by a job."})
		},
		"an issue whose body names the project": func(t *testing.T) *http.Request {
			return caller.Presenting(t, http.MethodPost, "/api/v1/issues", token,
				map[string]any{"project": apitest.BrokerTestProject, "title": "Filed by a job", "spec": "# Spec"})
		},
		"a project of the deployment's own": func(t *testing.T) *http.Request {
			return caller.Presenting(t, http.MethodPost, "/api/v2/projects", token,
				map[string]any{"key": "JOB", "name": "Job", "default_assignee": apitest.BrokerTestPerson})
		},
		"a file in its own session's conversation": func(t *testing.T) *http.Request {
			return caller.PresentingUpload(t, "/api/v1/agents/"+apitest.BrokerTestSession+"/artifacts", token,
				"shot.png", "image/png", apitest.PngBytes("a job's conversation"))
		},
	}
	for name, request := range writes {
		t.Run(name, func(t *testing.T) {
			response := rig.Serve(request(t))
			if response.Code < 200 || response.Code > 299 {
				t.Fatalf("status=%d body=%s, want 2xx", response.Code, response.Body.String())
			}
		})
	}
}

// TestAJobsNamedTokenIsJudgedAsAPersonsNamedTokenForTheSameProject: a job's token whose entry
// names one project is judged by the rule that judges a person's named token for that project.
// Each write below (one whose body names another project, one to another project's object, and
// the deployment's own project create) is sent under the job's token and under a person's named
// token for the same project, and the job's answer has the status and the refusal code of the
// person's. That answer is 201 for the issue made in the other project and for the comment on
// the other project's issue, since a token that names one project writes a public project's
// objects as a credential that names none does, and 403 PROJECT_SCOPE_DEPLOYMENT for the project
// create. A person reads each write back: the job's write lands where the
// answer is 201, and lands nothing where it is a refusal. The job's writes into its own project
// are TestAJobBrokerTokenWritesAsItsSessionForItsService's.
func TestAJobsNamedTokenIsJudgedAsAPersonsNamedTokenForTheSameProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const jobToken, personToken = "a-job-token-held-to-one-project", "a-persons-named-token-for-the-same-project"
	rig.Broker.Says(jobToken, apitest.LiveJobNamedToken(caller.Jkt))
	rig.Broker.Says(personToken, apitest.LiveNamedToken(caller.Jkt))
	testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker")
	other := testserver.SeedProject(t, rig, "OTHER", "Other")

	for name, write := range map[string]struct {
		method, path  string
		job, person   any
		read, written string
		status        int
		code          string
	}{
		"an issue whose body names another project": {
			method: http.MethodPost, path: "/api/v1/issues",
			job:    map[string]any{"project": "OTHER", "title": "Filed by a job elsewhere", "spec": "# Spec"},
			person: map[string]any{"project": "OTHER", "title": "Filed by a person elsewhere", "spec": "# Spec"},
			read:   "/api/v1/issues?project=OTHER", written: "Filed by a job elsewhere",
			status: http.StatusCreated,
		},
		"a comment on another project's issue": {
			method: http.MethodPost, path: "/api/v1/issues/" + other.Issue + "/comments",
			job:    map[string]any{"body": "Written by a job elsewhere."},
			person: map[string]any{"body": "Written by a person elsewhere."},
			read:   "/api/v1/issues/" + other.Issue + "/comments", written: "Written by a job elsewhere.",
			status: http.StatusCreated,
		},
		"a project of the deployment's own": {
			method: http.MethodPost, path: "/api/v2/projects",
			job:    map[string]any{"key": "JOB", "name": "Job", "default_assignee": apitest.BrokerTestPerson},
			person: map[string]any{"key": "PERSON", "name": "Person", "default_assignee": apitest.BrokerTestPerson},
			read:   "/api/v2/projects", written: `"JOB"`,
			status: http.StatusForbidden, code: apicode.ProjectScopeDeployment.Name(),
		},
	} {
		t.Run(name, func(t *testing.T) {
			persons := rig.Serve(caller.Presenting(t, write.method, write.path, personToken, write.person))
			jobs := rig.Serve(caller.Presenting(t, write.method, write.path, jobToken, write.job))
			personCode := apitest.DecodeBody[apitest.RefusalAnswer](t, persons).Code
			if persons.Code != write.status || personCode != write.code {
				t.Fatalf("the person's named token for the same project: status=%d code=%q body=%s, want status=%d code=%q",
					persons.Code, personCode, persons.Body.String(), write.status, write.code)
			}
			if apitest.DecodeBody[apitest.RefusalAnswer](t, jobs).Code != personCode || jobs.Code != persons.Code {
				t.Fatalf("the job's token: status=%d body=%s, want the answer of the person's named token for the same project: status=%d body=%s",
					jobs.Code, jobs.Body.String(), persons.Code, persons.Body.String())
			}
			read := rig.AsPerson(t, http.MethodGet, write.read, nil)
			if read.Code != http.StatusOK {
				t.Fatalf("read %s back: status=%d body=%s", write.read, read.Code, read.Body.String())
			}
			if landed, want := strings.Contains(read.Body.String(), write.written), write.status < http.StatusBadRequest; landed != want {
				t.Fatalf("the job's write landed: %t, want %t: %s", landed, want, read.Body.String())
			}
		})
	}
}

// TestAJobsPublicTokenWritesEveryProjectAndTheDeployment: a job's token whose entry names public
// writes wherever a token that names no project may, projects its list does not name included,
// and its writes that belong to the deployment follow that rule too: the project check lets them
// through.
func TestAJobsPublicTokenWritesEveryProjectAndTheDeployment(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-job-token-writing-every-project"
	rig.Broker.Says(token, apitest.LiveJobPublicToken(caller.Jkt, "PRIV"))
	testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker")
	testserver.SeedProject(t, rig, "OTHER", "Other")

	for _, project := range []string{apitest.BrokerTestProject, "OTHER"} {
		written := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/issues", token, map[string]any{
			"project": project, "title": "Filed by a public job", "spec": "# Spec",
		}))
		if written.Code != http.StatusCreated {
			t.Fatalf("a public job's issue in %s: status=%d body=%s, want 201", project, written.Code, written.Body.String())
		}
		if key := apitest.DecodeBody[struct {
			Key string `json:"key"`
		}](t, written).Key; !strings.HasPrefix(key, project+"-") {
			t.Fatalf("a public job's issue in %s was filed as %q", project, key)
		}
	}
	created := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v2/projects", token, map[string]any{
		"key": "JOB", "name": "Job", "default_assignee": apitest.BrokerTestPerson,
	}))
	if created.Code != http.StatusCreated {
		t.Fatalf("a public job's project: status=%d body=%s, want 201", created.Code, created.Body.String())
	}
}

// TestAJobBrokerTokenIsNamedByWhoami: whoami names a job's token by the session it proved and the
// identity its entry lists as its service, with no owner and no OAuth scope; the project is the
// one a named token's entry names, and none for a public token, which no one project limits; and
// the project scope is the token's own, named or public, and sign_in_required is false, which is
// what tells a job's token, whose service writes, from a machine's, which is refused every write.
// GET /api/v2/me, whoami's successor, answers the same facts, the project scope among them.
func TestAJobBrokerTokenIsNamedByWhoami(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	for _, row := range []struct {
		name, token string
		answer      ciphertoken.Introspection
		project     *string
		scope       string
	}{
		{"a job's named token", "a-job-named-token-asking-who-it-is", apitest.LiveJobNamedToken(caller.Jkt), new(apitest.BrokerTestProject), cipheroauth.ProjectScopeNamed},
		{"a job's public token", "a-job-public-token-asking-who-it-is", apitest.LiveJobPublicToken(caller.Jkt, "PRIV"), nil, cipheroauth.ProjectScopePublic},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig.Broker.Says(row.token, row.answer)
			response := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v1/whoami", row.token, nil))
			if response.Code != http.StatusOK {
				t.Fatalf("whoami: status=%d body=%s", response.Code, response.Body.String())
			}
			answer := apitest.DecodeBody[apitest.WhoamiAnswer](t, response)
			if answer.Kind != "agent" || answer.Session == nil || *answer.Session != apitest.BrokerTestSession {
				t.Fatalf("whoami = %s, want the session the token names", response.Body.String())
			}
			if answer.Service == nil || *answer.Service != apitest.BrokerTestJob {
				t.Fatalf("whoami service = %v, want %q", answer.Service, apitest.BrokerTestJob)
			}
			if answer.Owner != nil {
				t.Fatalf("whoami owner = %q, want null: the token names no person", *answer.Owner)
			}
			if answer.Scopes == nil || len(answer.Scopes) != 0 {
				t.Fatalf("whoami scopes = %v, want an empty array: a job's token holds no OAuth scope", answer.Scopes)
			}
			switch {
			case row.project == nil && answer.Project != nil:
				t.Fatalf("whoami project = %q, want null", *answer.Project)
			case row.project != nil && (answer.Project == nil || *answer.Project != *row.project):
				t.Fatalf("whoami project = %v, want %q", answer.Project, *row.project)
			}
			if answer.ProjectScope == nil || *answer.ProjectScope != row.scope {
				t.Fatalf("whoami project_scope = %v, want %q: %s", answer.ProjectScope, row.scope, response.Body.String())
			}
			if answer.SignInRequired == nil || *answer.SignInRequired {
				t.Fatalf("whoami answered %s, want sign_in_required false: a job's token writes as its service", response.Body.String())
			}
			v2 := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/me", row.token, nil))
			if v2.Code != http.StatusOK {
				t.Fatalf("GET /api/v2/me: status=%d body=%s", v2.Code, v2.Body.String())
			}
			me := apitest.DecodeBody[apitest.MeAnswer](t, v2)
			if me.Kind != "agent" || me.Person != nil || me.Session == nil || *me.Session != apitest.BrokerTestSession ||
				me.Service == nil || *me.Service != apitest.BrokerTestJob || me.SignInRequired == nil || *me.SignInRequired {
				t.Fatalf("GET /api/v2/me = %s, want the token's session and the job as its service, no person and sign_in_required false", v2.Body.String())
			}
			if me.Scopes == nil || len(me.Scopes) != 0 {
				t.Fatalf("GET /api/v2/me scopes = %v, want an empty array: a job's token holds no OAuth scope", me.Scopes)
			}
			if (row.project == nil) != (me.Project == nil) || (row.project != nil && *me.Project != *row.project) {
				t.Fatalf("GET /api/v2/me project = %v, want %v", me.Project, row.project)
			}
			if me.ProjectScope == nil || *me.ProjectScope != row.scope {
				t.Fatalf("GET /api/v2/me project_scope = %v, want %q: %s", me.ProjectScope, row.scope, v2.Body.String())
			}
		})
	}
}

func TestAJobTokenWritesOnlyAsItsOwnSession(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	own := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker")
	for _, row := range []struct {
		name, token string
		answer      ciphertoken.Introspection
	}{
		{"a job's named token", "a-job-named-token-naming-another-session", apitest.LiveJobNamedToken(caller.Jkt)},
		{"a job's public token", "a-job-public-token-naming-another-session", apitest.LiveJobPublicToken(caller.Jkt)},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig.Broker.Says(row.token, row.answer)
			response := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/issues/"+own.Issue+"/comments", row.token, map[string]any{
				"body": "Written as another session.", "actor": map[string]string{"kind": "session", "id": "ses_someone_else"},
			}))
			if response.Code != http.StatusForbidden {
				t.Fatalf("status=%d body=%s, want 403", response.Code, response.Body.String())
			}
			refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
			if refusal.Code != "ACTOR_SESSION_MISMATCH" || !strings.Contains(refusal.Error, "/api/v1/whoami") || strings.Contains(refusal.Error, apitest.BrokerTestSession) {
				t.Fatalf("refusal = %+v, want ACTOR_SESSION_MISMATCH pointing at whoami and not naming %s", refusal, apitest.BrokerTestSession)
			}
		})
	}
}

// TestANarrowedTokenActsAsItsIdentityAndOnlyReads: a token narrowed to reading acts as the
// identity the same trade without read would have, and holds less. For each answer of the golden
// file the broker's own test holds its narrowed answers to, the actor is the session it names,
// with the person or the service it names; a token narrowed from a named one names its one
// project; a read-person token that names its person holds the person scope alone; every other
// holds no scope. Each is marked read-only with the cut its answer names, and none holds approve
// or carries the word read among its scopes. The control is the machine login's answer with the
// project scope person and no read: the same identity, holding both scopes and not read-only, so
// approve is withheld by the narrowing.
// If this test fails because it is brittle, delete it.
func TestANarrowedTokenActsAsItsIdentityAndOnlyReads(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const session = "ses_narrowed"
	answers := ciphertokentest.NarrowedAnswers(t, caller.Jkt, session, time.Now().Add(time.Hour).Unix())
	ada, fleet, reader, account, acme := "ada@example.com", apitest.BrokerTestService, apitest.BrokerTestReader, apitest.BrokerTestAccount, "ACME"
	cut, err := time.Parse(time.RFC3339Nano, answers["machine-login-with-a-cut"].AsOf)
	if err != nil {
		t.Fatalf("the golden machine login's cut: %v", err)
	}
	type identity struct {
		owner, service, project *string
		scopes                  []string
		readOnly                bool
		cut                     time.Time
	}
	personOnly := []string{model.ScopePerson}
	want := map[string]identity{
		"pod-entry":                     {owner: &ada, project: &acme, readOnly: true},
		"pod-entry-no-person":           {service: &account, readOnly: true},
		"read-entry":                    {service: &reader, readOnly: true},
		"workflow-entry":                {owner: &ada, project: &acme, readOnly: true},
		"google-identity-no-person":     {service: &fleet, readOnly: true},
		"google-identity-with-a-person": {owner: &ada, project: &acme, readOnly: true},
		"person-sign-in":                {owner: &ada, scopes: personOnly, readOnly: true},
		"machine-login":                 {owner: &ada, scopes: personOnly, readOnly: true},
		"machine-login-with-a-cut":      {owner: &ada, scopes: personOnly, readOnly: true, cut: cut},
	}
	if kinds := slices.Sorted(maps.Keys(answers)); !slices.Equal(kinds, slices.Sorted(maps.Keys(want))) {
		t.Fatalf("the golden file answers for %v, and this test names the actor of %v", kinds, slices.Sorted(maps.Keys(want)))
	}
	writer := answers["machine-login"]
	writer.ProjectScope, writer.Scope = cipheroauth.ProjectScopePerson, ""
	rows := map[string]ciphertoken.Introspection{"the machine login's token with no read": writer}
	want["the machine login's token with no read"] = identity{owner: &ada, scopes: personOnly}
	maps.Copy(rows, answers)

	same := func(got, want *string) bool { return (got == nil) == (want == nil) && (got == nil || *got == *want) }
	for _, name := range slices.Sorted(maps.Keys(rows)) {
		t.Run(name, func(t *testing.T) {
			token := "a-token-of-" + strings.ReplaceAll(name, " ", "-")
			rig.Broker.Says(token, rows[name])
			actor, human, err := api.ServerBrokerTokenActorForTest(rig.Served, caller.Presenting(t, http.MethodGet, "/api/v2/me", token, nil))
			if err != nil || human {
				t.Fatalf("brokerTokenActor = %+v, human %v, %v; want the session's actor", actor, human, err)
			}
			expected := want[name]
			if actor.Kind != "session" || actor.ID != session || !actor.Proven {
				t.Fatalf("actor = %s:%s (proven %v), want the proven session %s", actor.Kind, actor.ID, actor.Proven, session)
			}
			if !same(actor.Owner, expected.owner) || !same(actor.Service, expected.service) || !same(actor.Project, expected.project) {
				t.Fatalf("actor owner, service, project = %v, %v, %v; want %v, %v, %v",
					actor.Owner, actor.Service, actor.Project, expected.owner, expected.service, expected.project)
			}
			credential := actor.Credential
			if credential == nil || credential.Session != session {
				t.Fatalf("credential = %+v, want one naming the session %s", credential, session)
			}
			if !slices.Equal(credential.Scopes, expected.scopes) {
				t.Fatalf("credential scopes = %v, want %v", credential.Scopes, expected.scopes)
			}
			if credential.ReadOnly != expected.readOnly {
				t.Fatalf("credential read-only = %v, want %v", credential.ReadOnly, expected.readOnly)
			}
			if !credential.Cut.Equal(expected.cut) || credential.Cut.Location() != time.UTC {
				t.Fatalf("credential cut = %v, want %v in UTC", credential.Cut, expected.cut)
			}
		})
	}
}

// TestABrokerTokensReadsNameTheSessionItProves: a broker token's GET of an issue and of a list
// write caller_kind=session caller=<the token's session> credential=broker-token:<the writer>, as
// its writes already do (TestAJobBrokerTokenWritesAsItsSessionForItsService).
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestABrokerTokensReadsNameTheSessionItProves(t *testing.T) {
	rig := testserver.NewBrokerTokenRig(t)
	testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker")
	created := rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": apitest.BrokerTestProject, "title": "Read by a broker token", "spec": "# Spec",
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("seed issue: status=%d body=%s", created.Code, created.Body.String())
	}
	key := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, created).Key

	for _, row := range []struct {
		name           string
		token          string
		answer         func(jkt string) ciphertoken.Introspection
		wantCredential string
	}{
		{"a person-scoped broker token", "a-person-broker-token-for-reads", apitest.LiveNamedToken, "broker-token:" + apitest.BrokerTestPerson},
		{"a job broker token", "a-job-broker-token-for-reads", apitest.LiveJobNamedToken, "broker-token:service:" + apitest.BrokerTestJob},
	} {
		t.Run(row.name, func(t *testing.T) {
			caller := testserver.NewBrokerCaller(t)
			rig.Broker.Says(row.token, row.answer(caller.Jkt))
			logged := apitest.CaptureLog(t)

			gotIssue := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v1/issues/"+key, row.token, nil))
			if gotIssue.Code != http.StatusOK {
				t.Fatalf("GET /api/v1/issues/%s: status=%d body=%s, want 200", key, gotIssue.Code, gotIssue.Body.String())
			}
			gotList := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v1/issues?project="+apitest.BrokerTestProject, row.token, nil))
			if gotList.Code != http.StatusOK {
				t.Fatalf("GET /api/v1/issues: status=%d body=%s, want 200", gotList.Code, gotList.Body.String())
			}

			lines := apitest.AccessLines(t, logged)
			if len(lines) != 2 {
				t.Fatalf("two reads wrote %d access-log lines:\n%s", len(lines), strings.Join(lines, "\n"))
			}
			for _, line := range lines {
				apitest.Carries(t, line, "caller_kind=session", "caller="+apitest.BrokerTestSession, "credential="+row.wantCredential)
			}
		})
	}
}

// TestNoMintHoldsLegionStatus: no credential mints a personal token that holds legion-status,
// alone or beside person, and no edit gives it to one, and no such call changes a token. A
// credential that may mint (a browser sign-in, a personal token holding approve) is refused 400
// TOKEN_SCOPES_INPUT. A broker token a machine holds, scoped to a person, holds person alone and
// never approve (brokerTokenActor), so the mint route's own scope refuses it first, 403
// OAUTH_SCOPE_REQUIRED.
// The table's own check refuses a row that holds it, so a write that passes the API cannot store
// one either.
func TestNoMintHoldsLegionStatus(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	personal := testserver.PersonalTokenHolding(t, rig.Database, model.ScopePerson, model.ScopeApprove)
	signIn, personScoped := rig.Credential(t, apitest.LegionBrowserSignIn), rig.Credential(t, apitest.LegionPersonScopedToken)
	minters := []struct {
		name   string
		send   func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder
		status int
		code   string
	}{
		{signIn.Name, signIn.Send, http.StatusBadRequest, apicode.TokenScopesInput.Name()},
		{"a personal token holding person and approve", func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
			return rig.Serve(apitest.BrokerRequest(t, method, path, body, "Bearer "+personal, ""))
		}, http.StatusBadRequest, apicode.TokenScopesInput.Name()},
		{personScoped.Name, personScoped.Send, http.StatusForbidden, apicode.OAuthScopeRequired.Name()},
	}
	tokens := func(t *testing.T) int64 {
		t.Helper()
		return apitest.CountRows(t, rig.Database, `select count(*) from agent_tokens where owner = $1`, apitest.BrokerTestPerson)
	}
	minted := rig.AsPerson(t, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{"name": "held"})
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint a token as a person: status=%d body=%s", minted.Code, minted.Body.String())
	}
	held := apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).ID
	heldScopes := func(t *testing.T) []string {
		t.Helper()
		var scopes []string
		if err := rig.Database.Pool.QueryRow(context.Background(),
			`select scopes from agent_tokens where id = $1`, held).Scan(&scopes); err != nil {
			t.Fatalf("read the scopes of token %s: %v", held, err)
		}
		return scopes
	}
	for _, minter := range minters {
		t.Run(minter.name, func(t *testing.T) {
			for _, scopes := range [][]string{{model.ScopeLegionStatus}, {model.ScopePerson, model.ScopeLegionStatus}} {
				before := tokens(t)
				response := minter.send(t, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{"name": "probe", "scopes": scopes})
				apitest.RequireRefused(t, response, minter.status, minter.code)
				if after := tokens(t); after != before {
					t.Errorf("a mint of %q: the person holds %d tokens after it, want %d", scopes, after, before)
				}
			}
			before := heldScopes(t)
			edited := minter.send(t, http.MethodPatch, "/api/v2/me/agent-tokens/"+held, map[string]any{
				"scopes": []string{model.ScopePerson, model.ScopeLegionStatus},
			})
			apitest.RequireRefused(t, edited, minter.status, minter.code)
			if after := heldScopes(t); !slices.Equal(after, before) {
				t.Errorf("an edit to person and legion-status left the token holding %q, want %q", after, before)
			}
		})
	}
	t.Run("a row written straight into the table", func(t *testing.T) {
		for _, scopes := range [][]string{{model.ScopeLegionStatus}, {model.ScopePerson, model.ScopeLegionStatus}} {
			plaintext, hash := apiaccess.NewAgentTokenForTest()
			_, err := rig.Database.Pool.Exec(context.Background(), `
				insert into agent_tokens (owner, name, token_hash, prefix, scopes)
				values ($1, $2, $3, $4, $5)
			`, apitest.BrokerTestPerson, "straight", hash[:], plaintext[len("dsp_"):len("dsp_")+apiaccess.AgentTokenPrefixLengthForTest], scopes)
			state := store.ReadSQLState(err)
			if !state.Is(pgerrcode.CheckViolation) || state.PgError().ConstraintName != "agent_tokens_scopes_check" {
				t.Errorf("an insert of a token holding %q: %v, want SQLSTATE %s naming agent_tokens_scopes_check", scopes, err, pgerrcode.CheckViolation)
			}
		}
	})
}

// TestADaemonsWriteRecordsNoScopeAnActCannotCarry: a write from the Legion daemon's own broker
// token records the session its token proved, with an act that names that session, and the act
// records no scope: legion-status proves the daemon's own token for the records the daemon writes
// of an issue (isIssueDaemon), not a grant an act carries, and an act's scopes are those of
// model.Scopes alone, the Go side of DISPATCH_SCOPES, which @legion/contracts' ActorActSchema
// holds an act's scopes to. A person-scoped broker token's act still records person.
func TestADaemonsWriteRecordsNoScopeAnActCannotCarry(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	for _, c := range []struct {
		name   string
		scopes []string
	}{
		{name: apitest.LegionDaemonToken},
		{name: apitest.LegionPersonScopedToken, scopes: []string{model.ScopePerson}},
	} {
		t.Run(c.name, func(t *testing.T) {
			issue := rig.Issue(t, []string{"legion"}, "", "todo")
			if written := rig.Credential(t, c.name).Send(t, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "in_progress"}); written.Code != http.StatusOK {
				t.Fatalf("%s writes the status of %s: status=%d body=%s", c.name, issue, written.Code, written.Body.String())
			}
			actor := apitest.LatestEventActor(t, rig.Database, issue, "issue.updated")
			if actor.Act == nil || !actor.Act.SessionProven || actor.Act.Session == "" {
				t.Fatalf("the write's actor = %+v, want an act naming the session its token proved", actor)
			}
			if !slices.Equal(actor.Act.Scopes, c.scopes) {
				t.Errorf("the act records scopes %q, want %q", actor.Act.Scopes, c.scopes)
			}
		})
	}
}

// TestABrokerTokenTiesItsSessionToItsPerson: the first request a broker-issued token makes records
// its session's tie to the person it acts for (session_owners). A token that names a service and
// no person ties its session to nobody, and so does a results token, whose person is not the one
// whose code its run executes.
//
// Controls: take recordSessionToken out of brokerTokenActor, and session_owners holds no tie; drop
// the results token's skip from recordSessionToken, and it holds the workflow's session too.
func TestABrokerTokenTiesItsSessionToItsPerson(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const acting, machine, machineSession = "a-token-acting-for-its-person", "a-token-of-a-machine-nobody-signed-in-on", "ses_machine"
	rig.Broker.Says(acting, apitest.PersonScopedTokenAnswer(caller.Jkt))
	machineAnswer := apitest.ServiceOnlyToken(caller.Jkt)
	machineAnswer.Session = machineSession
	rig.Broker.Says(machine, machineAnswer)
	const results = "a-token-of-a-results-entry"
	resultsAnswer := apitest.ResultsOnlyToken(caller.Jkt, apitest.ResultsTokenProject)
	rig.Broker.Says(results, resultsAnswer)
	get := func(path, token string) {
		t.Helper()
		if response := rig.Serve(caller.Presenting(t, http.MethodGet, path, token, nil)); response.Code != http.StatusOK {
			t.Fatalf("GET %s under %s: status=%d body=%s", path, token, response.Code, response.Body.String())
		}
	}

	get("/api/v2/me", acting)
	get("/api/v2/me", machine)
	get("/api/v2/openapi", results)
	rows, err := rig.Database.Pool.Query(context.Background(), `select session_id || ' ' || login from session_owners order by 1`)
	if err != nil {
		t.Fatalf("read session_owners: %v", err)
	}
	ties, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read session_owners: %v", err)
	}
	if want := []string{apitest.BrokerTestSession + " " + apitest.BrokerTestPerson}; !slices.Equal(ties, want) {
		t.Fatalf("session_owners holds %v, want %v: the session tied to its person, and the machine's and the workflow's to nobody", ties, want)
	}
}

// TestABrokerTokenIsHeldToItsAnswersDeadlineAcrossTheSessionsTie: a session's first request ties
// it to its person (recordSessionToken), and that tie waits on the person's session-owner lock
// (access.TieSession), which the test holds. A tie held to the deadline of the answer the request
// was decided on has the broker asked once more before anything is admitted: a token revoked
// during the hold is refused, a GET /api/v2/me and a live socket's upgrade alike, and a token still live is
// admitted on the fresh answer, whose end the socket counts its first check from. The broker dates
// each answer on the verifier's clock (ciphertoken.Options.Now), a fake the row moves to the
// deadline while the lock is held; a proof's acceptance stays on the real clock.
//
// Control: take the re-check out of brokerTokenActor (ciphertoken.Verifier.Recheck), and every row
// costs one introspection, the revoked rows are admitted, and the live socket counts its first
// check from no answer at all.
func TestABrokerTokenIsHeldToItsAnswersDeadlineAcrossTheSessionsTie(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"default", "shadowed"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			for _, row := range []struct {
				name    string
				socket  bool
				revoked bool
			}{
				{name: "whoami, the token revoked during the tie", revoked: true},
				{name: "whoami, the token still live"},
				{name: "a live socket's upgrade, the token revoked during the tie", socket: true, revoked: true},
				{name: "a live socket's upgrade, the token still live", socket: true},
			} {
				t.Run(row.name, func(t *testing.T) {
					t.Parallel()
					fake := clocktest.New(time.Now())
					database := storetest.Open(t)
					if path == "shadowed" {
						if _, err := database.Pool.Exec(t.Context(), `create function public.hashtext(pg_catalog.text) returns pg_catalog.int4 language sql immutable as $$ select pg_catalog.hashtext($1) # (-1) $$`); err != nil {
							t.Fatal(err)
						}
						database = storetest.Reopened(t, database, func(config *pgxpool.Config) {
							config.ConnConfig.RuntimeParams["search_path"] = "public,pg_catalog"
						})
						var contrasts bool
						if err := database.Pool.QueryRow(t.Context(), `select hashtext('lock-key'::pg_catalog.text) <> pg_catalog.hashtext('lock-key'::pg_catalog.text)`).Scan(&contrasts); err != nil || !contrasts {
							t.Fatalf("the public hash contrasts with the catalog hash: %t, %v", contrasts, err)
						}
					}
					rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Store: database}, func(options *ciphertoken.Options) { options.Now = fake.Now })
					caller := testserver.NewBrokerCaller(t)
					const token = "a-token-whose-first-tie-waits"
					answer := apitest.LiveNamedTokenAt(caller.Jkt, fake.Now())
					sent := fake.Now()
					rig.Broker.Says(token, answer)

					hold, err := rig.Database.Pool.Begin(t.Context())
					if err != nil {
						t.Fatalf("begin the transaction that holds the lock: %v", err)
					}
					testcleanup.Add(t, func() { _ = hold.Rollback(context.Background()) })
					var holder uint32
					if err := hold.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&holder); err != nil {
						t.Fatalf("read the holding backend: %v", err)
					}
					if _, err := advisorystore.LockSessionOwners([]string{apitest.BrokerTestPerson}).Exec(t.Context(), hold); err != nil {
						t.Fatalf("take the person's session-owner lock: %v", err)
					}

					path, handler := "/api/v2/me", rig.Handler
					opened := make(chan time.Time, 1)
					if row.socket {
						path = core.LiveSocketPatternForTest
						handler = api.ServerLiveSocketHandlerForTest(rig.Served, func(_ http.ResponseWriter, r *http.Request) {
							kept, _ := r.Context().Value(core.BrokerSocketKeptKeyForTest{}).(*core.BrokerSocketKeptForTest)
							opened <- core.BrokerSocketKeptGetForTest(kept)
						})
					}
					request := caller.Presenting(t, http.MethodGet, path, token, nil)
					answered := make(chan *httptest.ResponseRecorder, 1)
					go func() {
						response := httptest.NewRecorder()
						handler.ServeHTTP(response, request)
						answered <- response
					}()
					testwait.UntilBeforeAnswer(t, "the request's tie waits on the person's session-owner lock", "the request", answered, func() (bool, bool) {
						var waits bool
						err := hold.QueryRow(t.Context(), `
					select exists (
						select 1 from pg_locks
						where locktype = 'advisory' and not granted and $1 = any(pg_blocking_pids(pid))
					)`, holder).Scan(&waits)
						return waits, err == nil && waits
					})

					fake.Set(sent.Add(time.Duration(*answer.ValidFor) * time.Second))
					released := fake.Now()
					if row.revoked {
						rig.Broker.Says(token, ciphertoken.Introspection{Active: false})
					} else {
						rig.Broker.Says(token, apitest.LiveNamedTokenAt(caller.Jkt, released))
					}
					if err := hold.Rollback(t.Context()); err != nil {
						t.Fatalf("release the person's session-owner lock: %v", err)
					}
					response := <-answered

					if asked := rig.Broker.Count(); asked != 2 {
						t.Errorf("the request cost %d introspections, want 2: the answer that ran out during the tie is asked for once more", asked)
					}
					switch {
					case row.revoked:
						if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response); response.Code != http.StatusUnauthorized || refusal.Code != "BROKER_TOKEN_NOT_ACTIVE" {
							t.Errorf("a token revoked while its tie waited: status=%d refusal=%+v, want 401 BROKER_TOKEN_NOT_ACTIVE", response.Code, refusal)
						}
						if len(opened) != 0 {
							t.Errorf("a token revoked while its tie waited opened a live socket")
						}
					case row.socket:
						if len(opened) != 1 {
							t.Fatalf("a token still live after its tie opened no live socket: status=%d body=%s", response.Code, response.Body.String())
						}
						if kept, want := <-opened, released.Add(time.Duration(*answer.ValidFor)*time.Second); !kept.Equal(want) {
							t.Errorf("the live socket counts its first check from %s, want %s: the end of the fresh answer that admitted it", kept, want)
						}
					default:
						if response.Code != http.StatusOK {
							t.Errorf("whoami of a token still live after its tie: status=%d body=%s, want 200", response.Code, response.Body.String())
						}
					}
				})
			}
		})
	}
}

// TestTheSessionMemoryKeepsTheSessionsSeenLast: recordSessionToken's memory holds at most
// sessionRecordsLimit sessions. A session seen again moves to the front, and a new one past the
// limit drops the session seen least recently, not the one just seen again.
//
// Control: drop the eviction from remember, and the memory holds one session past its limit.
func TestTheSessionMemoryKeepsTheSessionsSeenLast(t *testing.T) {
	t.Parallel()
	var records core.SessionRecordsForTest
	for i := range core.SessionRecordsLimitForTest {
		core.SessionRecordsRememberForTest(&records, fmt.Sprintf("ses_%d", i))
	}
	core.SessionRecordsRememberForTest(&records, "ses_0")
	core.SessionRecordsRememberForTest(&records, "ses_new")
	if len(core.SessionRecordsItemsForTest(&records)) != core.SessionRecordsLimitForTest || core.SessionRecordsOrderForTest(&records).Len() != core.SessionRecordsLimitForTest {
		t.Fatalf("the memory holds %d sessions in its map and %d in its order, want its limit %d in each",
			len(core.SessionRecordsItemsForTest(&records)), core.SessionRecordsOrderForTest(&records).Len(), core.SessionRecordsLimitForTest)
	}
	if _, held := core.SessionRecordsItemsForTest(&records)["ses_1"]; held {
		t.Errorf("the memory still holds ses_1, the session seen least recently, after one past its limit came")
	}
	for _, session := range []string{"ses_0", "ses_2", "ses_new"} {
		if _, held := core.SessionRecordsItemsForTest(&records)[session]; !held {
			t.Errorf("the memory dropped %s, which was seen more recently than ses_1", session)
		}
	}
}
