package api

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func ownUsesOf(t *testing.T, database *store.Store, session string) []oauthwire.OwnSessionUse {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select use from session_use_own_records where session_id=$1 order by number`, session)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	uses := []oauthwire.OwnSessionUse{}
	for rows.Next() {
		var use oauthwire.OwnSessionUse
		if err := rows.Scan(&use); err != nil {
			t.Fatal(err)
		}
		uses = append(uses, use)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return uses
}

func TestNamedSessionRequestsKeepImmutableOwnEvidence(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	seedSessionProjects(t, database, "OWN")
	issue := createProjectIssue(t, handler, "OWN", "Own evidence", "")
	personal := mintPersonalToken(t, handler, "alice", "own evidence", nil).Token
	seedExec(t, database, "hold the personal token to its project", `update agent_tokens set projects='{OWN}' where owner='alice'`)
	for _, row := range []struct {
		name, token string
		person      *string
		projects    []string
	}{
		{"personal", personal, new("alice"), []string{"OWN"}},
		{"shared", "agent-token", new(""), []string{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			session := "ses_immutable_" + row.name
			post := func() {
				t.Helper()
				response := agentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "Kept.", "actor": model.Actor{Kind: "session", ID: session}}, row.token)
				if response.Code != http.StatusCreated {
					t.Fatalf("request: %d %s", response.Code, response.Body.String())
				}
			}
			post()
			first := ownUsesOf(t, database, session)
			if len(first) != 1 || first[0].Number <= 0 || first[0].Kind != oauthwire.OwnUseRecord || !reflect.DeepEqual(first[0].Person, row.person) || first[0].Projects == nil || !reflect.DeepEqual(*first[0].Projects, row.projects) {
				t.Fatalf("own evidence %+v, want one exact person/projects use", first)
			}
			served.sessionRecords = sessionRecords{}
			post()
			if again := ownUsesOf(t, database, session); !reflect.DeepEqual(again, first) {
				t.Fatalf("duplicate changed immutable own evidence: %+v -> %+v", first, again)
			}
			if pending := countRows(t, database, `select count(*) from session_use_own_records where number=$1 and broker_required and not broker_retained`, first[0].Number); pending != 0 {
				t.Fatalf("no-broker own use has %d outstanding identities", pending)
			}
		})
	}
}

func TestListenerSessionUseKeepsOnlyAuthenticatedNonEdgeEvidence(t *testing.T) {
	t.Parallel()
	_, database, _ := newTestServer(t, testServerOptions{})
	seedSessionProjects(t, database, "LISTEN")
	projects := []string{"LISTEN"}
	use := oauthwire.SessionUse{Session: "ses_listener_immutable", Principal: new("principal-original"), Person: new("alice"), Service: new("service-original"), HeldFor: new("holder-original"), ProjectScope: new("named"), Projects: &projects}
	credential := envoybus.SessionCredential{Person: "alice", Projects: projects, Broker: true, HeldTo: "LISTEN", SessionUse: &use}
	authorize := func(context.Context, store.Queryer, model.Actor, contracts.Envelope) (bool, error) { return true, nil }
	request := envoybus.SessionAccessRequest{Session: use.Session, Credential: &credential, AtEdge: true}
	for _, edge := range []bool{true, false, false} {
		request.AtEdge = edge
		answer, err := listenerSessionAccess(t.Context(), database, authorize, request, nil)
		if err != nil || !answer.Allowed {
			t.Fatalf("edge=%t: %+v, %v", edge, answer, err)
		}
		uses := ownUsesOf(t, database, use.Session)
		if edge && len(uses) != 0 {
			t.Fatalf("edge report made own evidence: %+v", uses)
		}
		if !edge && (len(uses) != 1 || uses[0].Person == nil || *uses[0].Person != "alice" || uses[0].Projects == nil || !reflect.DeepEqual(*uses[0].Projects, projects)) {
			t.Fatalf("non-edge report evidence: %+v", uses)
		}
	}
	request.Item = &contracts.Envelope{Source: "dispatch"}
	if _, err := listenerSessionAccess(t.Context(), database, authorize, request, nil); err != nil {
		t.Fatal(err)
	}
	if uses := ownUsesOf(t, database, use.Session); len(uses) != 1 {
		t.Fatalf("authorization multiplied evidence: %+v", uses)
	}
}

func TestProvenRequestDoesNotDuplicateExactBrokerEvidence(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	seedSessionProjects(t, rig.database, brokerTestProject)
	caller := newBrokerCaller(t)
	answer := liveNamedToken(caller.jkt)
	projects := []string{brokerTestProject}
	use := oauthwire.NumberedUse{Number: 1, Kind: oauthwire.UseRecord, Session: answer.Session, Principal: new("original-principal"), TokenUse: oauthwire.TokenUse{Person: new("alice"), Service: new(""), HeldFor: new("original-held-for"), ProjectScope: new("named"), Projects: &projects}, Principals: []string{}, CoveredBy: []int64{}}
	answer.SessionUse = &oauthwire.SessionUse{Session: use.Session, Principal: use.Principal, Person: use.Person, Service: use.Service, HeldFor: use.HeldFor, ProjectScope: use.ProjectScope, Projects: use.Projects}
	seedExec(t, rig.database, "hold the broker's exact original evidence", `insert into session_use_broker_records(number,kind,session_id,payload) values(1,'use',$1,$2)`, use.Session, mustSessionUseJSON(t, use))
	rig.broker.Says("exact-evidence", answer)
	response := rig.serve(caller.presenting(t, http.MethodGet, "/api/v1/whoami", "exact-evidence", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("request: %d %s", response.Code, response.Body.String())
	}
	if uses := ownUsesOf(t, rig.database, use.Session); len(uses) != 0 {
		t.Fatalf("exact broker tuple allocated redundant own evidence: %+v", uses)
	}
}

func mustSessionUseJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestSessionUseFailureWaitsWhenRowRulesAreOnWhileAllProjectsArePublic(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{})
	seedSessionProjects(t, database, "ON")
	issue := createProjectIssue(t, handler, "ON", "Rules on", "")
	token := mintPersonalToken(t, handler, "alice", "on evidence", nil).Token
	seedExec(t, database, "switch row rules on", `update row_security_switch set turned_on_at=clock_timestamp()`)
	mend := breakSessionUse(t, database, useWriteRefused, "")
	defer mend()
	response := agentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "Not yet.", "actor": model.Actor{Kind: "session", ID: "ses_rules_on_unrecorded"}}, token)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("effective-ON unrecorded use: %d %s; want retryable 503", response.Code, response.Body.String())
	}
	if written := countRows(t, database, `select count(*) from comments where author->>'id'=$1`, "ses_rules_on_unrecorded"); written != 0 {
		t.Fatalf("unrecorded request wrote %d comments", written)
	}
}

func TestProvenSessionUseCacheKeepsRepeatedExactTuple(t *testing.T) {
	t.Parallel()
	trace := &poolStatements{}
	rig := newBrokerTokenRigOn(t, testServerOptions{tracer: trace})
	seedSessionProjects(t, rig.database, brokerTestProject)
	caller := newBrokerCaller(t)
	rig.broker.Says("same-exact-use", liveNamedToken(caller.jkt))
	request := func() {
		t.Helper()
		response := rig.serve(caller.presenting(t, http.MethodGet, "/api/v1/whoami", "same-exact-use", nil))
		if response.Code != http.StatusOK {
			t.Fatalf("request: %d %s", response.Code, response.Body.String())
		}
	}
	request()
	from := trace.count()
	request()
	for _, statement := range trace.since(from) {
		if strings.Contains(statement.sql, "session_use_state") || strings.Contains(statement.sql, "session_use_own_records") {
			t.Fatalf("a repeated exact credential reopened the evidence transaction: %s", statement.sql)
		}
	}
}

func TestProvenSessionUseCacheMissesChangedExactTuple(t *testing.T) {
	t.Parallel()
	for _, change := range []struct {
		name  string
		apply func(*oauthwire.SessionUse)
	}{
		{"principal", func(use *oauthwire.SessionUse) { use.Principal = new("another-original-principal") }},
		{"service", func(use *oauthwire.SessionUse) { use.Service = new("another-original-service") }},
		{"held-for", func(use *oauthwire.SessionUse) { use.HeldFor = new("another-original-holder") }},
		{"nil-held-for", func(use *oauthwire.SessionUse) { use.HeldFor = nil }},
		{"empty-held-for", func(use *oauthwire.SessionUse) { use.HeldFor = new("") }},
	} {
		t.Run(change.name, func(t *testing.T) {
			trace := &poolStatements{}
			rig := newBrokerTokenRigOn(t, testServerOptions{tracer: trace})
			caller := newBrokerCaller(t)
			answer := canonicalUseAnswer(liveNamedToken(caller.jkt))
			rig.broker.Says("original-exact-use", answer)
			response := rig.serve(caller.presenting(t, http.MethodGet, "/api/v1/whoami", "original-exact-use", nil))
			if response.Code != http.StatusOK {
				t.Fatalf("first request: %d %s", response.Code, response.Body.String())
			}
			changed := *answer.SessionUse
			change.apply(&changed)
			answer.SessionUse = &changed
			if changed.Service != nil {
				answer.Service = *changed.Service
			}
			rig.broker.Says("changed-exact-use", answer)
			from := trace.count()
			response = rig.serve(caller.presenting(t, http.MethodGet, "/api/v1/whoami", "changed-exact-use", nil))
			if response.Code != http.StatusOK {
				t.Fatalf("changed request: %d %s", response.Code, response.Body.String())
			}
			wrote := false
			for _, statement := range trace.since(from) {
				wrote = wrote || strings.Contains(statement.sql, "session_use_own_records")
			}
			if !wrote {
				t.Fatal("a different exact credential reused the preceding credential's evidence cache")
			}
		})
	}
}

func TestNamedReadsRecordAfterRouteValidationBeforeHandler(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	seedSessionProjects(t, database, "READ")
	issue := createProjectIssue(t, handler, "READ", "A read with its own use", "")
	token := mintPersonalToken(t, handler, "alice", "read use", nil).Token
	for _, row := range []struct {
		session, path, token string
		want                 int
	}{
		{"ses_read_unauthenticated", "/api/v2/issues/" + issue, "not-a-token", http.StatusUnauthorized},
		{"ses_read_invalid", "/api/v2/issues/" + issue + "?unknown=1", token, http.StatusBadRequest},
		{"ses_read_missing", "/api/v2/issues/READ-999999", token, http.StatusNotFound},
		{"ses_read_admitted", "/api/v2/issues/" + issue, token, http.StatusOK},
	} {
		separator := "?"
		if strings.Contains(row.path, "?") {
			separator = "&"
		}
		response := agentRequest(t, handler, http.MethodGet, row.path+separator+"session="+row.session, nil, row.token)
		if response.Code != row.want {
			t.Fatalf("%s: %d %s; want %d", row.session, response.Code, response.Body.String(), row.want)
		}
		want := 0
		if row.want == http.StatusOK || row.want == http.StatusNotFound {
			want = 1
		}
		if uses := ownUsesOf(t, database, row.session); len(uses) != want {
			t.Fatalf("%s recorded %d uses, want %d", row.session, len(uses), want)
		}
	}
	for _, mode := range []string{"unknown", "on"} {
		t.Run(mode, func(t *testing.T) {
			served.deps.PrivacyHubAbsent = mode != "unknown"
			if mode == "on" {
				seedExec(t, database, "switch on before refusing an unrecorded read", `update row_security_switch set turned_on_at=clock_timestamp()`)
			}
			served.sessionRecords = sessionRecords{}
			mend := breakSessionUse(t, database, useWriteRefused, "")
			defer mend()
			response := agentRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue+"?session=ses_read_write_refused_"+mode, nil, token)
			if response.Code != http.StatusServiceUnavailable {
				t.Fatalf("unrecorded read: %d %s", response.Code, response.Body.String())
			}
			if strings.Contains(response.Body.String(), "A read with its own use") {
				t.Fatal("the refused read sent its successful body")
			}
		})
	}
}

func TestMissingExactBrokerEvidenceCannotAuthorizeAnEffectiveOnUse(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"public", "public-mismatched", "on", "unknown", "mismatched"} {
		t.Run(mode, func(t *testing.T) {
			rig := newBrokerTokenRig(t)
			seedSessionProjects(t, rig.database, brokerTestProject)
			if mode == "on" || mode == "mismatched" {
				seedExec(t, rig.database, "turn row rules on", `update row_security_switch set turned_on_at=clock_timestamp()`)
			}
			if mode == "unknown" {
				rig.served.deps.PrivacyHubAbsent = false
			}
			caller := newBrokerCaller(t)
			answer := liveNamedToken(caller.jkt)
			if mode == "mismatched" || mode == "public-mismatched" {
				answer = canonicalUseAnswer(answer)
				answer.SessionUse.Session = "some-other-session"
				rig.broker.Says("missing-exact-use", answer)
			} else {
				rig.broker.SaysWithoutSessionUse("missing-exact-use", answer)
			}
			response := rig.serve(caller.presenting(t, http.MethodGet, "/api/v1/whoami", "missing-exact-use", nil))
			want := http.StatusServiceUnavailable
			if mode == "public" || mode == "public-mismatched" {
				want = http.StatusOK
			}
			if response.Code != want {
				t.Fatalf("%s: %d %s; want %d", mode, response.Code, response.Body.String(), want)
			}
			if uses := ownUsesOf(t, rig.database, answer.Session); len(uses) != 0 {
				t.Fatalf("missing or mismatched tuple invented evidence: %+v", uses)
			}
			if want == http.StatusOK {
				wantSessionUse(t, rig.database, answer.Session, brokerTestProject, "broker", brokerTestPerson, brokerTestProject)
				if len(rig.served.deps.SessionUses.pending) != 0 {
					t.Fatal("unavailable optional evidence queued an impossible retry")
				}
				seedExec(t, rig.database, "switch on after placement-only compatibility", `update row_security_switch set turned_on_at=clock_timestamp()`)
				next := rig.serve(caller.presenting(t, http.MethodGet, "/api/v1/whoami", "missing-exact-use", nil))
				if next.Code != http.StatusServiceUnavailable {
					t.Fatalf("placement-only cache authorized ON: %d %s", next.Code, next.Body.String())
				}
			}
		})
	}
}

func TestPublicSessionUseRetriesAndAlertsUntilItsRecordCommits(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	logs, logger := serverLog()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{clock: fake, logger: logger})
	seedSessionProjects(t, database, "RETRY")
	issue := createProjectIssue(t, handler, "RETRY", "A public request whose evidence must catch up", "")
	token := mintPersonalToken(t, handler, "alice", "retry a use", nil).Token
	const session = "ses_public_retry_until_commit"
	mend := breakSessionUse(t, database, useCommitRefused, "")
	defer mend()
	response := agentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "The public request proceeds.", "actor": model.Actor{Kind: "session", ID: session}}, token)
	if response.Code != http.StatusCreated {
		t.Fatalf("public request: %d %s", response.Code, response.Body.String())
	}
	if uses := ownUsesOf(t, database, session); len(uses) != 0 {
		t.Fatalf("failed commit retained evidence: %+v", uses)
	}
	service := served.deps.SessionUses
	fake.Advance(9*time.Minute + 59*time.Second)
	service.RetryPending(t.Context())
	if strings.Contains(logs.String(), "ten minutes") {
		t.Fatal("alert preceded ten minutes")
	}
	fake.Advance(time.Second)
	service.RetryPending(t.Context())
	service.RetryPending(t.Context())
	if text := logs.String(); strings.Count(text, "ten minutes") != 1 || !strings.Contains(text, session) {
		t.Fatalf("want one alert naming the unrecorded session: %s", text)
	}
	mend()
	service.RetryPending(t.Context())
	if uses := ownUsesOf(t, database, session); len(uses) != 1 {
		t.Fatalf("recovery retained %d exact uses, want one", len(uses))
	}
	if len(service.pending) != 0 {
		t.Fatal("committed evidence remained pending")
	}
	service.RetryPending(t.Context())
	if uses := ownUsesOf(t, database, session); len(uses) != 1 {
		t.Fatalf("a completed retry allocated %d uses", len(uses))
	}
}

func TestListenerMissingEvidenceKeepsOnlyPublicPlacement(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"public", "on", "unknown"} {
		t.Run(mode, func(t *testing.T) {
			_, database, _, served := newRegisteredTestServer(t, testServerOptions{})
			seedSessionProjects(t, database, "OLD")
			if mode == "on" {
				seedExec(t, database, "switch on before a missing-evidence report", `update row_security_switch set turned_on_at=clock_timestamp()`)
			}
			if mode == "unknown" {
				served.deps.SessionUses.PrivacyHubAbsent = false
			}
			const session = "ses_old_listener_optional_record"
			credential := envoybus.SessionCredential{Person: "alice", Projects: []string{"OLD"}, Broker: true, HeldTo: "OLD"}
			answer, err := listenerSessionAccess(t.Context(), database, nil,
				envoybus.SessionAccessRequest{Session: session, Credential: &credential}, served.deps.SessionUses)
			if mode == "public" {
				if err != nil || !answer.Allowed || !answer.Settled {
					t.Fatalf("public placement report: %+v, %v", answer, err)
				}
				wantSessionUse(t, database, session, "OLD", "broker", "alice", "OLD")
				if len(served.deps.SessionUses.pending) != 0 {
					t.Fatal("permanently optional listener evidence entered retry queue")
				}
			} else if err == nil || answer.Allowed {
				t.Fatalf("%s missing-evidence report: %+v, %v", mode, answer, err)
			}
			if uses := ownUsesOf(t, database, session); len(uses) != 0 {
				t.Fatalf("optional evidence was fabricated: %+v", uses)
			}
		})
	}
}

func TestNonBrokerListenerHeldProjectKeepsItsPlacement(t *testing.T) {
	t.Parallel()
	_, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	seedSessionProjects(t, database, "HELD")
	const session = "ses_listener_nonbroker_held"
	credential := envoybus.SessionCredential{Person: "alice", Projects: []string{"HELD"}, HeldTo: "HELD"}
	answer, err := listenerSessionAccess(t.Context(), database, nil,
		envoybus.SessionAccessRequest{Session: session, Credential: &credential}, served.deps.SessionUses)
	if err != nil || !answer.Allowed || !answer.Settled {
		t.Fatalf("non-broker placement: %+v, %v", answer, err)
	}
	wantSessionUse(t, database, session, "HELD", "personal", "alice", "HELD")
	if uses := ownUsesOf(t, database, session); len(uses) != 1 || uses[0].Person == nil || *uses[0].Person != "alice" {
		t.Fatalf("non-broker listener lost its own credential facts: %+v", uses)
	}
}

func TestOversizedNamedSessionPreservesIgnoredMetadataBehavior(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	seedSessionProjects(t, database, "LONG")
	issue := createProjectIssue(t, handler, "LONG", "An accepted name outside metadata storage", "")
	token := mintPersonalToken(t, handler, "alice", "a long named session", nil).Token
	session := strings.Repeat("s", store.MaxSessionIDBytes+1)
	seedExec(t, database, "switch on without adding a name restriction", `update row_security_switch set turned_on_at=clock_timestamp()`)
	response := agentRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue+"?session="+session, nil, token)
	if response.Code != http.StatusOK {
		t.Fatalf("previously accepted session name: %d %s", response.Code, response.Body.String())
	}
	if uses := ownUsesOf(t, database, session); len(uses) != 0 {
		t.Fatalf("ignored name stored evidence: %+v", uses)
	}
	if len(served.deps.SessionUses.pending) != 0 {
		t.Fatal("an ignored name entered the retry queue")
	}
}
